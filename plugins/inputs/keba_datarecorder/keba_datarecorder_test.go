package keba_datarecorder

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/config"
	"github.com/influxdata/telegraf/internal"
	"github.com/influxdata/telegraf/testutil"
)

type blockedAccumulator struct {
	testutil.Accumulator
	release <-chan struct{}
}

func (a *blockedAccumulator) AddFields(name string, fields map[string]any, tags map[string]string, times ...time.Time) {
	if name == "keba_datarecorder" {
		<-a.release
	}
	a.Accumulator.AddFields(name, fields, tags, times...)
}

func (a *blockedAccumulator) AddMetric(metric telegraf.Metric) {
	if metric.Name() == "keba_datarecorder" {
		<-a.release
	}
	a.Accumulator.AddMetric(metric)
}

var _ telegraf.Accumulator = (*blockedAccumulator)(nil)

type mockRequest struct {
	Request uint64         `json:"request"`
	Cmd     string         `json:"cmd"`
	Args    map[string]any `json:"args"`
}

type mockRecorder struct {
	server          *httptest.Server
	logins          atomic.Int64
	connections     atomic.Int64
	onProfile       func(*websocket.Conn, int64, bool)
	quiet           bool
	omitColumns     bool
	catalog         []string
	variableCount   map[string]int
	activated       chan string
	onLogin         func(http.ResponseWriter, int64)
	onRequest       func(*websocket.Conn, mockRequest) bool
	handshakeStatus int
	omitPong        bool
}

func mockProfile(columns, rows []any, state string) map[string]any {
	return map[string]any{
		"topic": "profiles/Telemetry",
		"data": map[string]any{
			"profile": map[string]any{"state": map[string]any{"state": state}},
			"columns": columns, "samples": rows,
		},
	}
}

func mockColumns(name, typ string) []any {
	return []any{
		map[string]any{"name": "sample_rec_no", "type": "uint32"},
		map[string]any{"name": "timestamp_us", "type": "uint64"},
		map[string]any{"name": name, "type": typ},
	}
}

func sendPublication(t *testing.T, conn *websocket.Conn, binary bool, packet any) {
	t.Helper()
	if !binary {
		require.NoError(t, conn.WriteJSON(packet))
		return
	}
	payload, err := bson.Marshal(packet)
	require.NoError(t, err)
	require.NoError(t, conn.WriteMessage(websocket.BinaryMessage, payload))
}

func newMockRecorder(t *testing.T, useTLS bool) (*mockRecorder, *Datarecorder) {
	t.Helper()
	mock := &mockRecorder{catalog: []string{"Telemetry"}}
	upgrader := websocket.Upgrader{}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v4/access-service/login" {
			assert.Equal(t, http.MethodPost, r.Method)
			assert.Empty(t, r.URL.RawQuery)
			var credentials map[string]string
			if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&credentials)) {
				return
			}
			assert.Equal(t, map[string]string{"username": "test-user", "password": "test-password"}, credentials)
			count := mock.logins.Add(1)
			if mock.onLogin != nil {
				mock.onLogin(w, count)
				return
			}
			_, err := fmt.Fprintf(w, `{"access_token":"opaque-%d","token_type":"bearer","inactivity_timeout":0.01}`, count)
			assert.NoError(t, err)
			return
		}
		assert.Equal(t, "/api/v4/datarecorder-service", r.URL.Path)
		assert.Empty(t, r.URL.RawQuery)
		assert.Equal(t, "Bearer opaque-"+strconv.FormatInt(mock.logins.Load(), 10), r.Header.Get("Authorization"))
		if mock.handshakeStatus != 0 {
			w.WriteHeader(mock.handshakeStatus)
			return
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		if mock.omitPong {
			conn.SetPingHandler(func(string) error { return nil })
		}
		generation := mock.connections.Add(1)
		for {
			var request mockRequest
			if err := conn.ReadJSON(&request); err != nil {
				return
			}
			if mock.onRequest != nil && mock.onRequest(conn, request) {
				continue
			}
			reply := map[string]any{"response": request.Request, "status": 200}
			switch request.Cmd {
			case "get_version":
				reply["result"] = map[string]any{"version": "6.9.0-alpha.170"}
				if err := conn.WriteJSON(reply); err != nil {
					return
				}
			case "subscribe_topic":
				if err := conn.WriteJSON(reply); err != nil {
					return
				}
				if request.Args["name"] == "profiles" {
					profiles := make([]map[string]string, 0, len(mock.catalog))
					for _, name := range mock.catalog {
						profiles = append(profiles, map[string]string{"name": name})
					}
					if err := conn.WriteJSON(map[string]any{"topic": "profiles", "data": profiles}); err != nil {
						return
					}
				} else {
					topic, ok := request.Args["name"].(string)
					if !assert.True(t, ok) {
						return
					}
					name := strings.TrimPrefix(topic, "profiles/")
					assert.Contains(t, mock.catalog, name)
					binary, _ := request.Args["binary"].(bool)
					samples, _ := request.Args["samples"].(bool)
					if !samples {
						count := mock.variableCount[name]
						if count == 0 {
							count = 1
						}
						variables := make([]any, 0, count)
						variables = append(variables, map[string]any{"name": "counter", "type": "sint64"})
						for index := 1; index < count; index++ {
							variables = append(variables, map[string]any{"name": fmt.Sprintf("extra%d", index), "type": "sint64"})
						}
						sendPublication(t, conn, binary, map[string]any{
							"topic": topic, "data": map[string]any{
								"profile":   map[string]any{"state": map[string]any{"state": "stopped"}},
								"variables": variables,
							},
						})
						continue
					}
					if mock.activated != nil {
						mock.activated <- name
					}
					if mock.onProfile != nil {
						mock.onProfile(conn, generation, binary)
					} else {
						var rows []any
						state := "stopped"
						if !mock.quiet {
							rows = []any{[]any{int32(42), int64(1700000000123456), int64(9007199254740993)}}
							state = "recording"
						} else {
							rows = make([]any, 0)
						}
						packet := mockProfile(mockColumns("counter", "sint64"), rows, state)
						if mock.omitColumns {
							delete(packet["data"].(map[string]any), "columns")
						}
						packet["topic"] = topic
						sendPublication(t, conn, binary, packet)
					}
				}
			case "unsubscribe_topic":
				if err := conn.WriteJSON(reply); err != nil {
					return
				}
			default:
				t.Errorf("non-read-only command sent: %s", request.Cmd)
				return
			}
		}
	})
	if useTLS {
		mock.server = httptest.NewTLSServer(handler)
	} else {
		mock.server = httptest.NewServer(handler)
	}
	t.Cleanup(mock.server.Close)
	input := configuredInput(strings.TrimPrefix(strings.TrimPrefix(mock.server.URL, "https://"), "http://"))
	input.Enable = &useTLS
	if useTLS {
		cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: mock.server.Certificate().Raw})
		certPath := filepath.Join(t.TempDir(), "root.pem")
		require.NoError(t, os.WriteFile(certPath, cert, 0600))
		input.TLSCA = certPath
	}
	return mock, input
}

func TestLifecycleJSONBSONAndTLS(t *testing.T) {
	for _, binary := range []bool{false, true} {
		for _, encrypted := range []bool{false, true} {
			t.Run(fmt.Sprintf("binary=%t/tls=%t", binary, encrypted), func(t *testing.T) {
				mock, input := newMockRecorder(t, encrypted)
				input.Binary = binary
				require.NoError(t, input.Init())
				var acc testutil.Accumulator
				startCollecting(t, input, &acc)
				require.Eventually(t, func() bool { return acc.NMetrics() == 1 }, time.Second, time.Millisecond)
				input.Stop()
				input.Stop()
				metrics := acc.GetTelegrafMetrics()
				require.Len(t, metrics, 1)
				require.Equal(t, map[string]any{
					"counter": int64(9007199254740993), "sample_rec_no": int64(42),
				}, metrics[0].Fields())
				require.Equal(t, int64(1700000000123456000), metrics[0].Time().UnixNano())
				require.Equal(t, int64(1), mock.logins.Load())
				before := acc.NMetrics()
				time.Sleep(20 * time.Millisecond)
				require.Equal(t, before, acc.NMetrics())
				require.NoError(t, input.Gather(&acc))
				require.Equal(t, before+2, acc.NMetrics())
			})
		}
	}
}

func TestQuietProfileDoesNotRenewToken(t *testing.T) {
	mock, input := newMockRecorder(t, false)
	mock.quiet = true
	input.PingInterval = config.Duration(20 * time.Millisecond)
	input.PongTimeout = config.Duration(100 * time.Millisecond)
	require.NoError(t, input.Init())
	var acc testutil.Accumulator
	startCollecting(t, input, &acc)
	time.Sleep(250 * time.Millisecond)
	require.Equal(t, int64(1), mock.logins.Load())
	require.Equal(t, int64(1), mock.connections.Load())
	require.Zero(t, acc.NMetrics())
	input.Stop()
}

func TestStoppedProfileCanWaitForFirstColumns(t *testing.T) {
	mock, input := newMockRecorder(t, false)
	mock.quiet = true
	mock.omitColumns = true
	input.RequestTimeout = config.Duration(200 * time.Millisecond)
	require.NoError(t, input.Init())
	var acc testutil.Accumulator
	startCollecting(t, input, &acc)
	time.Sleep(400 * time.Millisecond)
	input.mu.Lock()
	connected := input.status.connected
	input.mu.Unlock()
	require.True(t, connected)
	require.Zero(t, acc.NMetrics())
	require.Equal(t, int64(1), mock.logins.Load())
	input.Stop()
}

func TestStartupDoesNotBlockOnMetricConsumer(t *testing.T) {
	_, input := newMockRecorder(t, false)
	require.NoError(t, input.Init())
	release := make(chan struct{})
	acc := &blockedAccumulator{release: release}
	started := make(chan error, 1)
	go func() { started <- input.Start(acc) }()
	select {
	case err := <-started:
		close(release)
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		close(release)
		input.Stop()
		t.Fatal("Start blocked on sample delivery before the agent starts consumers")
	}
	require.Zero(t, acc.NMetrics())
	require.NoError(t, input.Gather(&testutil.Accumulator{Discard: true}))
	require.Eventually(t, func() bool { return acc.NMetrics() == 1 }, time.Second, time.Millisecond)
	input.Stop()
}

func TestLargeProfilesActivateAfterSmallerProfiles(t *testing.T) {
	mock, input := newMockRecorder(t, false)
	mock.catalog = []string{"Large", "Small"}
	mock.variableCount = map[string]int{"Large": 3, "Small": 1}
	mock.activated = make(chan string, 2)
	input.Profiles = []Profile{{Name: "Large"}, {Name: "Small"}}
	require.NoError(t, input.Init())
	var acc testutil.Accumulator
	startCollecting(t, input, &acc)
	require.Eventually(t, func() bool { return len(mock.activated) == 2 }, time.Second, time.Millisecond)
	input.Stop()
	require.Equal(t, "Small", <-mock.activated)
	require.Equal(t, "Large", <-mock.activated)
}

func TestMissingProfileAndPartialStartupCleanup(t *testing.T) {
	mock, input := newMockRecorder(t, false)
	mock.catalog = make([]string, 0)
	require.NoError(t, input.Init())
	var acc testutil.Accumulator
	err := input.Start(&acc)
	var startup *internal.StartupError
	require.ErrorAs(t, err, &startup)
	require.True(t, startup.Retry)
	require.Nil(t, input.run)
	input.Stop()
	mock.catalog = []string{"Telemetry"}
	startCollecting(t, input, &acc)
	input.Stop()
	require.Equal(t, int64(2), mock.logins.Load())
}

func TestReconnectClearsOldColumnsAndLogsInAgain(t *testing.T) {
	mock, input := newMockRecorder(t, false)
	closeFirst := make(chan struct{})
	mock.onProfile = func(conn *websocket.Conn, generation int64, binary bool) {
		name := "first"
		if generation > 1 {
			name = "second"
		}
		sendPublication(t, conn, binary, mockProfile(mockColumns(name, "sint32"),
			[]any{[]any{int32(1), int64(1700000000123456), int32(7)}}, "recording"))
		if generation == 1 {
			<-closeFirst
			_ = conn.Close()
		}
	}
	require.NoError(t, input.Init())
	var acc testutil.Accumulator
	startCollecting(t, input, &acc)
	require.Eventually(t, func() bool { return acc.NMetrics() == 1 }, time.Second, time.Millisecond)
	close(closeFirst)
	require.Eventually(t, func() bool { return acc.NMetrics() >= 2 }, 4*time.Second, 10*time.Millisecond)
	input.Stop()
	metrics := acc.GetTelegrafMetrics()
	require.Contains(t, metrics[0].Fields(), "first")
	require.Contains(t, metrics[1].Fields(), "second")
	require.NotContains(t, metrics[1].Fields(), "first")
	require.Equal(t, metrics[0].Time(), metrics[1].Time())
	require.Equal(t, int64(2), mock.logins.Load())
}

func TestReconnectKeepsHealthyProfilesWhenOneIsMissing(t *testing.T) {
	for _, missing := range []string{"catalog", "subscribe"} {
		t.Run(missing, func(t *testing.T) {
			mock, input := newMockRecorder(t, false)
			mock.catalog = []string{"Telemetry", "Healthy"}
			input.Profiles = append(input.Profiles, Profile{Name: "Healthy"})
			input.CollectStatus = false
			mock.onRequest = func(conn *websocket.Conn, request mockRequest) bool {
				if mock.connections.Load() < 2 || request.Cmd != "subscribe_topic" {
					return false
				}
				switch {
				case missing == "catalog" && request.Args["name"] == "profiles":
					sendPublication(t, conn, false, map[string]any{"response": request.Request, "status": 200})
					sendPublication(t, conn, false, map[string]any{
						"topic": "profiles", "data": []any{map[string]any{"name": "Healthy"}},
					})
				case missing == "subscribe" && request.Args["name"] == "profiles/Telemetry":
					sendPublication(t, conn, false, map[string]any{"response": request.Request, "status": 404})
				default:
					return false
				}
				return true
			}
			require.NoError(t, input.Init())
			t.Cleanup(input.Stop)
			var acc testutil.Accumulator
			startCollecting(t, input, &acc)
			require.Eventually(t, func() bool { return acc.NMetrics() == 2 }, time.Second, time.Millisecond)
			input.mu.Lock()
			active := input.run.session
			input.mu.Unlock()
			active.fail(io.EOF)
			require.Eventually(t, func() bool {
				input.mu.Lock()
				defer input.mu.Unlock()
				return input.status.connected && input.profileStats["Healthy"].metricsEmitted >= 2
			}, 4*time.Second, 10*time.Millisecond)
			input.mu.Lock()
			telemetryAvailable := input.profileStats["Telemetry"].available
			input.mu.Unlock()
			require.False(t, telemetryAvailable)
			require.Equal(t, int64(2), mock.connections.Load())
			input.Stop()
			var reports int
			for _, err := range acc.Errors {
				var unavailable *unavailableProfileError
				if errors.As(err, &unavailable) && unavailable.name == "Telemetry" {
					reports++
				}
			}
			require.Equal(t, 1, reports, "missing profiles must be reported without status metrics")
		})
	}
}

func TestReconnectSchemaErrorsRemainProfileLocalAndRecover(t *testing.T) {
	for _, test := range []struct {
		name     string
		variable string
		typ      string
	}{
		{"missing_variable", "other", "sint64"},
		{"unsupported_type", "counter", "future_type"},
	} {
		t.Run(test.name, func(t *testing.T) {
			mock, input := newMockRecorder(t, false)
			mock.catalog = []string{"Telemetry", "Healthy"}
			input.Profiles[0].Variables = []string{"counter"}
			input.Profiles = append(input.Profiles, Profile{Name: "Healthy"})
			restore := make(chan struct{}, 1)
			t.Cleanup(func() { close(restore) })
			mock.onRequest = func(conn *websocket.Conn, request mockRequest) bool {
				if mock.connections.Load() < 2 || request.Cmd != "subscribe_topic" {
					return false
				}
				topic, _ := request.Args["name"].(string)
				samples, _ := request.Args["samples"].(bool)
				if topic != "profiles/Telemetry" && (topic != "profiles/Healthy" || !samples) {
					return false
				}
				sendPublication(t, conn, false, map[string]any{"response": request.Request, "status": 200})
				if !samples {
					sendPublication(t, conn, false, map[string]any{
						"topic": topic, "data": map[string]any{
							"variables": []any{map[string]any{"name": test.variable, "type": test.typ}},
						},
					})
					return true
				}
				name, typ := "counter", "sint64"
				if topic == "profiles/Telemetry" {
					name, typ = test.variable, test.typ
				}
				packet := mockProfile(mockColumns(name, typ),
					[]any{[]any{int32(1), int64(1700000000123456), int64(7)}}, "recording")
				packet["topic"] = topic
				sendPublication(t, conn, false, packet)
				if topic == "profiles/Healthy" {
					<-restore
					sendPublication(t, conn, false, mockProfile(mockColumns("counter", "sint64"),
						[]any{[]any{int32(2), int64(1700000000123457), int64(9)}}, "recording"))
				}
				return true
			}
			require.NoError(t, input.Init())
			t.Cleanup(input.Stop)
			var acc testutil.Accumulator
			startCollecting(t, input, &acc)
			require.Eventually(t, func() bool { return acc.NMetrics() == 2 }, time.Second, time.Millisecond)
			input.mu.Lock()
			active := input.run.session
			input.mu.Unlock()
			active.fail(io.EOF)
			require.Eventually(t, func() bool {
				input.mu.Lock()
				defer input.mu.Unlock()
				return input.fatal != nil || (input.profileStats["Telemetry"].rowsRejected == 1 &&
					input.profileStats["Healthy"].metricsEmitted == 2)
			}, 4*time.Second, time.Millisecond)
			input.mu.Lock()
			fatal, connected := input.fatal, input.status.connected
			schemaValid := input.profileStats["Telemetry"].schemaValid
			emitted := input.profileStats["Telemetry"].metricsEmitted
			input.mu.Unlock()
			require.NoError(t, fatal)
			require.True(t, connected)
			require.False(t, schemaValid)
			require.Equal(t, uint64(1), emitted)
			restore <- struct{}{}
			require.Eventually(t, func() bool {
				input.mu.Lock()
				defer input.mu.Unlock()
				status := input.profileStats["Telemetry"]
				return status.schemaValid && status.metricsEmitted == 2
			}, time.Second, time.Millisecond)
			input.Stop()
			require.Equal(t, int64(2), mock.connections.Load())
			metrics := acc.GetTelegrafMetrics()
			require.Len(t, metrics, 4)
			require.Equal(t, "Telemetry", metrics[3].Tags()["profile"])
			require.Equal(t, int64(9), metrics[3].Fields()["counter"])
		})
	}
}

func TestActiveFieldTypeChangeIsReportedAndRejected(t *testing.T) {
	mock, input := newMockRecorder(t, false)
	mock.onProfile = func(conn *websocket.Conn, _ int64, binary bool) {
		sendPublication(t, conn, binary, mockProfile(mockColumns("counter", "uint32"),
			[]any{[]any{int32(1), int64(1700000000123456), int32(7)}}, "recording"))
		sendPublication(t, conn, binary, mockProfile(mockColumns("counter", "bool"),
			[]any{[]any{int32(2), int64(1700000000123457), true}}, "recording"))
		sendPublication(t, conn, binary, mockProfile(mockColumns("counter", "uint32"),
			[]any{[]any{int32(3), int64(1700000000123458), int32(8)}}, "recording"))
	}
	require.NoError(t, input.Init())
	var acc testutil.Accumulator
	startCollecting(t, input, &acc)
	require.Eventually(t, func() bool {
		input.mu.Lock()
		defer input.mu.Unlock()
		status := input.profileStats["Telemetry"]
		return status.metricsEmitted == 2 && status.rowsRejected == 1
	}, time.Second, time.Millisecond)
	input.Stop()
	metrics := acc.GetTelegrafMetrics()
	require.Len(t, metrics, 2)
	require.Equal(t, uint64(7), metrics[0].Fields()["counter"])
	require.Equal(t, uint64(8), metrics[1].Fields()["counter"])
	require.ErrorContains(t, acc.FirstError(), "type changed")
}

func TestIncrementalColumnsReuseAndReplaceSampleLayout(t *testing.T) {
	mock, input := newMockRecorder(t, false)
	mock.onProfile = func(conn *websocket.Conn, _ int64, binary bool) {
		sendPublication(t, conn, binary, mockProfile(mockColumns("counter", "sint32"),
			[]any{[]any{int32(1), int64(1700000000123456), int32(7)}}, "recording"))
		sendPublication(t, conn, binary, map[string]any{
			"topic": "profiles/Telemetry", "data": map[string]any{
				"samples": []any{[]any{int32(2), int64(1700000000123457), int32(8)}},
			},
		})
		sendPublication(t, conn, binary, map[string]any{
			"topic": "profiles/Telemetry", "data": map[string]any{
				"columns": []any{
					map[string]any{"name": "counter", "type": "sint32"},
					map[string]any{"name": "sample_rec_no", "type": "uint32"},
					map[string]any{"name": "timestamp_us", "type": "uint64"},
				},
				"samples": []any{[]any{int32(9), int32(3), int64(1700000000123458)}},
			},
		})
	}
	require.NoError(t, input.Init())
	var acc testutil.Accumulator
	startCollecting(t, input, &acc)
	require.Eventually(t, func() bool { return acc.NMetrics() == 3 }, time.Second, time.Millisecond)
	input.Stop()
	metrics := acc.GetTelegrafMetrics()
	for index, metric := range metrics {
		require.Equal(t, int64(index+7), metric.Fields()["counter"])
		require.Equal(t, int64(index+1), metric.Fields()["sample_rec_no"])
		require.Equal(t, int64(1700000000123456)+int64(index), metric.Time().UnixMicro())
	}
}

func TestDeletedProfileResubscribesAfterCatalogReappearance(t *testing.T) {
	mock, input := newMockRecorder(t, false)
	recreate := make(chan struct{})
	var publications atomic.Int64
	mock.onProfile = func(conn *websocket.Conn, _ int64, binary bool) {
		count := publications.Add(1)
		sendPublication(t, conn, binary, mockProfile(mockColumns("counter", "sint32"),
			[]any{[]any{int32(count), int64(1700000000123456), int32(count)}}, "recording"))
		if count != 1 {
			return
		}
		sendPublication(t, conn, false, map[string]any{
			"topic": "profiles/Telemetry", "status": 404,
			"error": map[string]any{"key": "profile_not_exists"},
		})
		sendPublication(t, conn, false, map[string]any{"topic": "profiles", "data": make([]any, 0)})
		<-recreate
		sendPublication(t, conn, false, map[string]any{
			"topic": "profiles", "data": []any{map[string]any{"name": "Telemetry"}},
		})
	}
	require.NoError(t, input.Init())
	var acc testutil.Accumulator
	startCollecting(t, input, &acc)
	require.Eventually(t, func() bool {
		input.mu.Lock()
		defer input.mu.Unlock()
		profile := input.profileStats["Telemetry"]
		return profile.rowsReceived == 1 && !profile.available && !profile.subscribed
	}, time.Second, time.Millisecond)
	close(recreate)
	require.Eventually(t, func() bool { return acc.NMetrics() == 2 }, 3*time.Second, time.Millisecond)
	input.Stop()
	require.Equal(t, int64(1), mock.logins.Load())
	require.Equal(t, int64(1), mock.connections.Load())
	require.ErrorContains(t, acc.FirstError(), "profile_not_exists")
}

func TestQueueBounds(t *testing.T) {
	queue := frameQueue{frames: make(chan frame, 2), maxBytes: 5}
	first := frame{data: []byte("123")}
	require.True(t, queue.offer(first))
	require.False(t, queue.offer(frame{data: []byte("123")}))
	require.True(t, queue.offer(frame{data: []byte("4")}))
	require.False(t, queue.offer(frame{data: []byte("5")}))
	require.Len(t, queue.frames, 2)
	queued := <-queue.frames
	queue.release(queued)
	require.True(t, queue.offer(frame{data: []byte("5678")}))
	count, size := queue.snapshot()
	require.Equal(t, 2, count)
	require.Equal(t, int64(5), size)
}

func TestReadLimitClosesOversizedPublication(t *testing.T) {
	mock, input := newMockRecorder(t, false)
	release := make(chan struct{})
	mock.onProfile = func(conn *websocket.Conn, _ int64, binary bool) {
		sendPublication(t, conn, binary, mockProfile(mockColumns("counter", "sint64"), make([]any, 0), "recording"))
		<-release
		assert.NoError(t, conn.WriteJSON(map[string]any{
			"topic": "profiles/Telemetry",
			"data": map[string]any{"samples": []any{[]any{
				int32(1), int64(1700000000123456), strings.Repeat("x", 4096),
			}}},
		}))
	}
	input.MaxMessageSize = config.Size(1024)
	require.NoError(t, input.Init())
	var acc testutil.Accumulator
	startCollecting(t, input, &acc)
	close(release)
	require.Eventually(t, func() bool {
		input.mu.Lock()
		defer input.mu.Unlock()
		return input.status.receiveErrors > 0
	}, time.Second, time.Millisecond)
	input.Stop()
	found := false
	for _, err := range acc.Errors {
		if errors.Is(err, websocket.ErrReadLimit) {
			found = true
		}
	}
	require.True(t, found, "oversized publication must fail the WebSocket read limit")
	require.Zero(t, acc.NMetrics())
}

func newSessionState(t *testing.T) *session {
	t.Helper()
	input := configuredInput("device")
	require.NoError(t, input.Init())
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	run := &runState{
		ctx: ctx, cancel: cancel, done: make(chan struct{}), acc: &testutil.Accumulator{},
		ready: make(chan struct{}),
	}
	active := &session{
		input: input, run: run, ctx: ctx, cancel: cancel,
		queue:   frameQueue{frames: make(chan frame, 4), maxBytes: 1024},
		catalog: map[string]bool{"Telemetry": true},
		profiles: map[string]*subscribedProfile{
			"Telemetry": {config: input.Profiles[0], subscribed: true, samples: true},
		},
		started: time.Now(),
	}
	input.run = run
	run.session = active
	return active
}

type faultConnection struct {
	net.Conn
	failDeadline atomic.Bool
	failWrite    atomic.Bool
}

func (c *faultConnection) SetReadDeadline(deadline time.Time) error {
	if c.failDeadline.Load() {
		return errors.New("test read deadline failed")
	}
	return c.Conn.SetReadDeadline(deadline)
}

func (c *faultConnection) Write(data []byte) (int, error) {
	if c.failWrite.Load() {
		return 0, errors.New("test socket write failed")
	}
	return c.Conn.Write(data)
}

func newWireSession(t *testing.T, responder func(*websocket.Conn)) (*session, *faultConnection) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upgrader := websocket.Upgrader{}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		responder(conn)
	}))
	t.Cleanup(server.Close)
	var transport *faultConnection
	dialer := websocket.Dialer{
		NetDialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			var dial net.Dialer
			conn, err := dial.DialContext(ctx, network, address)
			if err != nil {
				return nil, err
			}
			transport = &faultConnection{Conn: conn}
			return transport, nil
		},
	}
	conn, response, err := dialer.DialContext(t.Context(), "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	active := newSessionState(t)
	active.conn = conn
	t.Cleanup(active.close)
	return active, transport
}

func TestTerminalFailureRemainsVisibleWithDiagnosticsDisabled(t *testing.T) {
	for _, diagnostics := range []bool{false, true} {
		t.Run(strconv.FormatBool(diagnostics), func(t *testing.T) {
			mock, input := newMockRecorder(t, false)
			input.CollectStatus = diagnostics
			mock.onProfile = func(conn *websocket.Conn, _ int64, _ bool) {
				sendPublication(t, conn, false, map[string]any{
					"topic": "connection", "status": 403, "error": map[string]any{"key": "no_permission"},
				})
			}
			require.NoError(t, input.Init())
			var acc testutil.Accumulator
			startCollecting(t, input, &acc)
			require.Eventually(t, func() bool {
				input.mu.Lock()
				defer input.mu.Unlock()
				return input.fatal != nil
			}, time.Second, time.Millisecond)
			var fatal *internal.FatalError
			require.ErrorAs(t, input.Gather(&acc), &fatal)
			require.ErrorContains(t, fatal, "no_permission")
			if !diagnostics {
				require.Zero(t, acc.NMetrics())
			}
			input.Stop()
		})
	}
	_, input := newMockRecorder(t, false)
	input.CollectStatus = false
	require.NoError(t, input.Init())
	var acc testutil.Accumulator
	startCollecting(t, input, &acc)
	require.ErrorContains(t, input.Start(&acc), "already running")
	require.NoError(t, input.Gather(&acc))
	input.Stop()
}

func TestGatherExposesLiveQueueAndProfileState(t *testing.T) {
	active := newSessionState(t)
	profile := active.input.profileStats["Telemetry"]
	profile.state = "recording"
	profile.lastArrival = time.Now().Add(-time.Second)
	require.True(t, active.queue.offer(frame{data: []byte("sample")}))
	var acc testutil.Accumulator
	require.NoError(t, active.input.Gather(&acc))
	metrics := acc.GetTelegrafMetrics()
	require.Len(t, metrics, 2)
	for _, metric := range metrics {
		if metric.Name() == "keba_datarecorder_connection" {
			require.Equal(t, int64(1), metric.Fields()["queue_messages"])
			require.Equal(t, int64(6), metric.Fields()["queue_bytes"])
		} else {
			require.Equal(t, "recording", metric.Fields()["state"])
			require.GreaterOrEqual(t, metric.Fields()["last_sample_age_seconds"].(float64), float64(1))
		}
	}
}

func TestStartupRejectsHandshakeAndInvalidServiceMetadata(t *testing.T) {
	for _, status := range []int{401, 503} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			mock, input := newMockRecorder(t, false)
			mock.handshakeStatus = status
			require.NoError(t, input.Init())
			var acc testutil.Accumulator
			var startup *internal.StartupError
			require.ErrorAs(t, input.Start(&acc), &startup)
			require.Equal(t, status >= 500, startup.Retry)
			require.ErrorContains(t, startup, "WebSocket handshake")
		})
	}
	for _, test := range []struct {
		name   string
		result any
	}{
		{"not_an_object", "invalid"},
		{"missing_version", map[string]any{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			mock, input := newMockRecorder(t, false)
			mock.onRequest = func(conn *websocket.Conn, request mockRequest) bool {
				if request.Cmd != "get_version" {
					return false
				}
				sendPublication(t, conn, false, map[string]any{
					"response": request.Request, "status": 200, "result": test.result,
				})
				return true
			}
			require.NoError(t, input.Init())
			var acc testutil.Accumulator
			require.ErrorContains(t, input.Start(&acc), "get_version")
			require.Nil(t, input.run)
		})
	}
	input := configuredInput("device")
	require.NoError(t, input.Init())
	input.transport.Proxy = func(*http.Request) (*url.URL, error) {
		return nil, errors.New("test proxy unavailable")
	}
	input.http.Transport = roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(
			`{"access_token":"opaque","token_type":"bearer"}`))}, nil
	})
	var acc testutil.Accumulator
	require.ErrorContains(t, input.Start(&acc), "test proxy unavailable")
}

func TestCommandFailuresAndInterleavedPublications(t *testing.T) {
	for _, test := range []struct {
		name    string
		packet  string
		wantErr string
	}{
		{"wrong_id", `{"response":99,"status":200}`, "response ID"},
		{"partial_success", `{"response":1,"status":207}`, "status 207"},
		{"invalid_json", `[`, "JSON"},
		{"publication_error", `{"topic":"connection","status":503}`, "status 503"},
		{"invalid_catalog", `{"topic":"profiles","data":false}`, "catalog"},
	} {
		t.Run(test.name, func(t *testing.T) {
			active, _ := newWireSession(t, func(conn *websocket.Conn) {
				var request mockRequest
				if err := conn.ReadJSON(&request); err != nil {
					return
				}
				require.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte(test.packet)))
				for {
					if _, _, err := conn.ReadMessage(); err != nil {
						return
					}
				}
			})
			active.startReader()
			_, err := active.command("get_version", nil)
			require.ErrorContains(t, err, test.wantErr)
		})
	}
	active, transport := newWireSession(t, func(conn *websocket.Conn) {
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	})
	active.startReader()
	_, err := active.command("get_version", make(chan struct{}))
	require.ErrorContains(t, err, "unsupported type")
	transport.failWrite.Store(true)
	_, err = active.command("get_version", nil)
	require.ErrorContains(t, err, "socket write")
}

func TestReconcileHandlesCatalogOnlyDeletionAndSubscriptionFailures(t *testing.T) {
	for _, test := range []struct {
		name       string
		present    bool
		subscribed bool
		status     int
		wantErr    bool
	}{
		{"delete_unsubscribe", false, true, 200, false},
		{"delete_already_unsubscribed", false, true, 404, false},
		{"delete_permission_failure", false, true, 403, true},
		{"reappear_subscribe", true, false, 200, false},
		{"reappear_not_yet_available", true, false, 404, false},
		{"reappear_permission_failure", true, false, 403, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			requests := make(chan mockRequest, 1)
			active, _ := newWireSession(t, func(conn *websocket.Conn) {
				for {
					var request mockRequest
					if err := conn.ReadJSON(&request); err != nil {
						return
					}
					requests <- request
					assert.NoError(t, conn.WriteJSON(map[string]any{
						"response": request.Request, "status": test.status,
					}))
				}
			})
			active.startReader()
			profile := active.profiles["Telemetry"]
			profile.subscribed = test.subscribed
			profile.layout = &layout{}
			active.input.profileStats["Telemetry"].fieldTypes["counter"] = "sint64"
			active.catalog["Telemetry"] = test.present
			err := active.reconcile()
			if test.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			request := <-requests
			if test.present {
				require.Equal(t, "subscribe_topic", request.Cmd)
				require.Equal(t, test.status == 200, profile.subscribed)
			} else {
				require.Equal(t, "unsubscribe_topic", request.Cmd)
				if !test.wantErr {
					require.False(t, profile.subscribed)
					require.Nil(t, profile.layout)
					require.Equal(t, "sint64", active.input.profileStats["Telemetry"].fieldTypes["counter"])
					acc := active.run.acc.(*testutil.Accumulator)
					require.ErrorContains(t, acc.FirstError(), "is not available")
				}
			}
		})
	}
}

func TestPublicationRejectsMalformedMetadataAndSamples(t *testing.T) {
	for _, test := range []struct {
		name   string
		packet string
	}{
		{"response_not_expected", `{"response":1,"status":200}`},
		{"wrong_topic", `{"topic":"other","data":{}}`},
		{"invalid_profile_data", `{"topic":"profiles/Telemetry","data":false}`},
		{"invalid_variables", `{"topic":"profiles/Telemetry","data":{"variables":false}}`},
		{"invalid_profile", `{"topic":"profiles/Telemetry","data":{"profile":false}}`},
		{"invalid_state", `{"topic":"profiles/Telemetry","data":{"profile":{"state":false}}}`},
		{"unknown_state", `{"topic":"profiles/Telemetry","data":{"profile":{"state":{"state":"unknown"}}}}`},
		{"invalid_samples", `{"topic":"profiles/Telemetry","data":{"samples":false}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			active := newSessionState(t)
			if test.name == "invalid_variables" {
				active.profiles["Telemetry"].samples = false
			}
			packet, err := decodeMessage(websocket.TextMessage, []byte(test.packet))
			require.NoError(t, err)
			require.Error(t, active.publication(packet))
		})
	}
	active := newSessionState(t)
	profile := active.profiles["Telemetry"]
	profile.samples = false
	require.NoError(t, active.publication(&message{
		topic: "profiles/Telemetry", data: map[string]any{"samples": make([]any, 0)},
	}))
	require.Error(t, active.publication(&message{
		topic: "profiles/Telemetry", data: map[string]any{"samples": []any{make([]any, 0)}},
	}))
	profile.config.Variables = []string{"missing"}
	require.NoError(t, active.publication(&message{
		topic: "profiles/Telemetry",
		data:  map[string]any{"variables": []any{map[string]any{"name": "counter", "type": "sint64"}}},
	}))
	require.False(t, active.input.profileStats["Telemetry"].schemaValid)
	require.Error(t, profile.variableErr)
	profile.samples = true
	profile.config.Variables = nil
	require.NoError(t, active.publication(&message{
		topic: "profiles/Telemetry", data: map[string]any{
			"columns": mockColumns("counter", "sint64"),
			"samples": []any{"bad-row", []any{int32(1), int64(1700000000123456), nil}},
		},
	}))
	status := active.input.profileStats["Telemetry"]
	require.Equal(t, uint64(1), status.rowsRejected)
	require.Equal(t, uint64(1), status.emptyRows)
	require.Zero(t, active.run.acc.(*testutil.Accumulator).NMetrics())
	active.cancel()
	require.ErrorIs(t, active.publication(&message{
		topic: "profiles/Telemetry", data: map[string]any{
			"samples": []any{[]any{int32(1), int64(1700000000123456), int32(7)}},
		},
	}), context.Canceled)
}

func TestReaderReportsHeartbeatAndQueueFailures(t *testing.T) {
	for _, fault := range []string{"deadline", "heartbeat_write", "overflow"} {
		t.Run(fault, func(t *testing.T) {
			send := make(chan struct{})
			active, transport := newWireSession(t, func(conn *websocket.Conn) {
				<-send
				if fault == "overflow" {
					for range 8 {
						if err := conn.WriteJSON(map[string]any{"topic": "profiles", "data": make([]any, 0)}); err != nil {
							return
						}
					}
				}
				for {
					if _, _, err := conn.ReadMessage(); err != nil {
						return
					}
				}
			})
			if fault == "deadline" {
				transport.failDeadline.Store(true)
			} else if fault == "heartbeat_write" {
				transport.failWrite.Store(true)
				active.input.PingInterval = config.Duration(time.Millisecond)
			}
			active.startReader()
			close(send)
			select {
			case <-active.ctx.Done():
			case <-time.After(time.Second):
				t.Fatal("reader did not report its failure")
			}
			require.Error(t, active.failure())
			if fault == "overflow" {
				require.ErrorIs(t, active.failure(), errQueueOverflow)
				require.Equal(t, uint64(1), active.input.status.queueOverflows)
			}
		})
	}
}

func TestReadCancellationAndQueuedFrameRace(t *testing.T) {
	active := newSessionState(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := active.read(ctx)
	require.ErrorIs(t, err, context.Canceled)
	require.True(t, active.queue.offer(frame{kind: websocket.TextMessage, data: []byte("[")}))
	_, err = active.read(t.Context())
	require.ErrorContains(t, err, "JSON")
	active.queue.mu.Lock()
	active.queue.frames <- frame{kind: websocket.TextMessage, data: []byte("{}")}
	active.queue.bytes += 2
	result := make(chan error, 1)
	go func() {
		_, err := active.read(t.Context())
		result <- err
	}()
	consumed := false
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if len(active.queue.frames) == 0 {
			consumed = true
			break
		}
		time.Sleep(time.Millisecond)
	}
	active.cancel()
	active.queue.mu.Unlock()
	require.True(t, consumed)
	require.ErrorIs(t, <-result, context.Canceled)
}

func TestRetryableSetupClassifiesCertificateAndServerErrors(t *testing.T) {
	for _, err := range []error{
		x509.UnknownAuthorityError{}, x509.CertificateInvalidError{}, x509.HostnameError{},
		&remoteError{status: 403},
	} {
		require.False(t, retryableSetup(err))
	}
	require.True(t, retryableSetup(&remoteError{status: 503}))
	require.True(t, retryableSetup(&remoteError{status: 429}))
}

func TestStartupCatalogAndVariableFailures(t *testing.T) {
	for _, failure := range []string{
		"version_failed", "catalog_failed", "catalog_timeout", "catalog_malformed",
		"variables_failed", "variables_timeout", "variables_malformed",
		"earlier_profile_removed", "earlier_profile_invalid",
	} {
		t.Run(failure, func(t *testing.T) {
			mock, input := newMockRecorder(t, false)
			input.RequestTimeout = config.Duration(200 * time.Millisecond)
			if strings.HasPrefix(failure, "earlier_profile") {
				mock.catalog = append(mock.catalog, "Other")
				input.Profiles = append(input.Profiles, Profile{Name: "Other"})
			}
			mock.onRequest = func(conn *websocket.Conn, request mockRequest) bool {
				topic, _ := request.Args["name"].(string)
				version := failure == "version_failed" && request.Cmd == "get_version"
				catalog := strings.HasPrefix(failure, "catalog_") && topic == "profiles"
				variables := strings.HasPrefix(failure, "variables_") && topic == "profiles/Telemetry"
				earlier := strings.HasPrefix(failure, "earlier_profile") && topic == "profiles/Other"
				if !version && !catalog && !variables && !earlier {
					return false
				}
				status := 200
				if strings.HasSuffix(failure, "_failed") {
					status = 503
				}
				sendPublication(t, conn, false, map[string]any{"response": request.Request, "status": status})
				switch failure {
				case "catalog_malformed":
					sendPublication(t, conn, false, map[string]any{"topic": "profiles", "data": false})
				case "variables_malformed":
					sendPublication(t, conn, false, map[string]any{"topic": topic, "data": false})
				case "earlier_profile_removed", "earlier_profile_invalid":
					if failure == "earlier_profile_removed" {
						sendPublication(t, conn, false, map[string]any{
							"topic": "profiles", "data": []any{map[string]any{"name": "Other"}},
						})
					} else {
						sendPublication(t, conn, false, map[string]any{
							"topic": "profiles/Telemetry", "data": map[string]any{
								"variables": []any{map[string]any{"name": "counter", "type": "unsupported"}},
							},
						})
					}
					sendPublication(t, conn, false, map[string]any{
						"topic": topic, "data": map[string]any{
							"variables": []any{map[string]any{"name": "counter", "type": "sint64"}},
						},
					})
				}
				return true
			}
			require.NoError(t, input.Init())
			var acc testutil.Accumulator
			err := input.Start(&acc)
			require.Error(t, err)
			require.Nil(t, input.run)
			if strings.HasSuffix(failure, "_timeout") {
				require.ErrorIs(t, err, context.DeadlineExceeded)
			}
		})
	}
}

func TestReconnectRetriesTransientLoginAndSurfacesPermanentFailure(t *testing.T) {
	mock, input := newMockRecorder(t, false)
	input.MaxReconnectInterval = config.Duration(time.Second)
	mock.onLogin = func(w http.ResponseWriter, count int64) {
		switch count {
		case 1:
			_, err := io.WriteString(w, `{"access_token":"opaque-1","token_type":"bearer"}`)
			if err != nil {
				t.Error(err)
			}
		case 2:
			w.WriteHeader(503)
		default:
			w.WriteHeader(400)
		}
	}
	require.NoError(t, input.Init())
	var acc testutil.Accumulator
	startCollecting(t, input, &acc)
	require.Eventually(t, func() bool { return acc.NMetrics() == 1 }, time.Second, time.Millisecond)
	input.mu.Lock()
	active := input.run.session
	input.mu.Unlock()
	// Model an established session that has been healthy beyond the reset window.
	active.started = time.Now().Add(-31 * time.Second)
	active.fail(io.EOF)
	require.Eventually(t, func() bool {
		input.mu.Lock()
		defer input.mu.Unlock()
		return input.fatal != nil
	}, 4*time.Second, time.Millisecond)
	var fatal *internal.FatalError
	require.ErrorAs(t, input.Gather(&acc), &fatal)
	require.ErrorContains(t, fatal, "status 400")
	input.Stop()
	require.Equal(t, int64(3), mock.logins.Load())
}

func TestStopCancelsInProgressReconnect(t *testing.T) {
	mock, input := newMockRecorder(t, false)
	reconnecting := make(chan struct{})
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	mock.onLogin = func(w http.ResponseWriter, count int64) {
		if count == 1 {
			_, err := io.WriteString(w, `{"access_token":"opaque-1","token_type":"bearer"}`)
			assert.NoError(t, err)
			return
		}
		close(reconnecting)
		<-release
	}
	require.NoError(t, input.Init())
	var acc testutil.Accumulator
	startCollecting(t, input, &acc)
	require.Eventually(t, func() bool { return acc.NMetrics() == 1 }, time.Second, time.Millisecond)
	input.mu.Lock()
	active := input.run.session
	input.mu.Unlock()
	active.fail(io.EOF)
	select {
	case <-reconnecting:
	case <-time.After(2 * time.Second):
		t.Fatal("reconnect login was not attempted")
	}
	input.Stop()
	require.Nil(t, input.run)
	require.Equal(t, int64(2), mock.logins.Load())
}

func TestReadAndConsumeCancellationAfterQueueDequeue(t *testing.T) {
	for _, consume := range []bool{false, true} {
		t.Run(strconv.FormatBool(consume), func(t *testing.T) {
			active := newSessionState(t)
			active.catalog["Telemetry"] = false
			active.profiles["Telemetry"].subscribed = false
			active.queue.mu.Lock()
			active.queue.frames <- frame{kind: websocket.TextMessage, data: []byte("{}")}
			active.queue.bytes = 2
			result := make(chan error, 1)
			go func() {
				if consume {
					result <- active.consume()
				} else {
					_, err := active.read(t.Context())
					result <- err
				}
			}()
			deadline := time.Now().Add(time.Second)
			for len(active.queue.frames) > 0 && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			active.cancel()
			active.queue.mu.Unlock()
			require.ErrorIs(t, <-result, context.Canceled)
			_, err := active.read(t.Context())
			require.ErrorIs(t, err, context.Canceled)
		})
	}
	active := newSessionState(t)
	waiting := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		close(waiting)
		_, err := active.read(t.Context())
		result <- err
	}()
	<-waiting
	time.Sleep(10 * time.Millisecond)
	active.cancel()
	require.ErrorIs(t, <-result, context.Canceled)
}

func TestConsumeReportsActivationAndRuntimeFailures(t *testing.T) {
	for _, failure := range []string{
		"unsubscribe", "subscribe", "malformed_message", "publication_error", "catalog_tick",
	} {
		t.Run(failure, func(t *testing.T) {
			active, _ := newWireSession(t, func(conn *websocket.Conn) {
				if failure == "malformed_message" || failure == "publication_error" || failure == "catalog_tick" {
					packet := `[`
					if failure == "publication_error" {
						packet = `{"topic":"connection","status":503}`
					} else if failure == "catalog_tick" {
						packet = `{"topic":"profiles","data":[{"name":"Telemetry"}]}`
					}
					require.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte(packet)))
				}
				for {
					var request mockRequest
					if err := conn.ReadJSON(&request); err != nil {
						return
					}
					status := 403
					if failure == "subscribe" && request.Cmd == "unsubscribe_topic" {
						status = 200
					}
					assert.NoError(t, conn.WriteJSON(map[string]any{
						"response": request.Request, "status": status,
					}))
				}
			})
			if failure != "unsubscribe" && failure != "subscribe" {
				active.catalog["Telemetry"] = false
				active.profiles["Telemetry"].subscribed = false
			}
			active.startReader()
			err := active.consume()
			require.Error(t, err)
			if failure == "malformed_message" {
				require.ErrorContains(t, err, "JSON")
			} else {
				require.ErrorContains(t, err, "status")
			}
		})
	}
}

func TestHandshakeTokenResolutionFailureIsReported(t *testing.T) {
	mock, input := newMockRecorder(t, false)
	mock.onLogin = func(w http.ResponseWriter, _ int64) {
		_, err := io.WriteString(w, `{"access_token":"@{absent:token}","token_type":"bearer"}`)
		assert.NoError(t, err)
	}
	require.NoError(t, input.Init())
	var acc testutil.Accumulator
	require.ErrorContains(t, input.Start(&acc), "getting handshake token")
	require.Zero(t, mock.connections.Load())
	require.Nil(t, input.run)
}

type cancelOnSchemaErrorAccumulator struct {
	testutil.Accumulator
	cancel func()
}

func (a *cancelOnSchemaErrorAccumulator) AddError(err error) {
	a.Accumulator.AddError(err)
	if strings.Contains(err.Error(), "unsupported type") {
		a.cancel()
	}
}

func TestCanceledReconnectClosesSocketAfterMetadataValidation(t *testing.T) {
	mock, input := newMockRecorder(t, false)
	mock.onRequest = func(conn *websocket.Conn, request mockRequest) bool {
		if mock.connections.Load() != 2 || request.Args["name"] != "profiles/Telemetry" {
			return false
		}
		sendPublication(t, conn, false, map[string]any{"response": request.Request, "status": 200})
		sendPublication(t, conn, false, map[string]any{
			"topic": "profiles/Telemetry", "data": map[string]any{
				"variables": []any{map[string]any{"name": "counter", "type": "sint64"}},
				"columns":   mockColumns("opaque", "unsupported"),
			},
		})
		return true
	}
	require.NoError(t, input.Init())
	acc := &cancelOnSchemaErrorAccumulator{
		cancel: func() {
			input.mu.Lock()
			run := input.run
			input.mu.Unlock()
			run.cancel()
		},
	}
	startCollecting(t, input, acc)
	require.Eventually(t, func() bool { return acc.NMetrics() == 1 }, time.Second, time.Millisecond)
	input.mu.Lock()
	run := input.run
	active := run.session
	input.mu.Unlock()
	active.fail(io.EOF)
	select {
	case <-run.done:
	case <-time.After(3 * time.Second):
		input.Stop()
		t.Fatal("canceled reconnect did not close its connection and stop")
	}
	input.Stop()
	require.Equal(t, int64(2), mock.connections.Load())
	require.Equal(t, uint64(1), acc.NMetrics())
	input.mu.Lock()
	require.Nil(t, run.session)
	require.Nil(t, input.run)
	require.False(t, input.status.connected)
	input.mu.Unlock()
}

func startCollecting(t *testing.T, input *Datarecorder, acc telegraf.Accumulator) {
	t.Helper()
	err := input.Start(acc)
	require.NoError(t, err)
	require.NoError(t, input.Gather(&testutil.Accumulator{Discard: true}))
}

func TestStopBeforeFirstGatherDoesNotBlockOnStartupBurst(t *testing.T) {
	mock, input := newMockRecorder(t, false)
	var activated atomic.Int64
	mock.onProfile = func(conn *websocket.Conn, _ int64, binary bool) {
		activated.Add(1)
		rows := make([]any, 500)
		for index := range rows {
			rows[index] = []any{int32(index), int64(1700000000123456), int64(index)}
		}
		sendPublication(t, conn, binary, mockProfile(mockColumns("counter", "sint64"), rows, "recording"))
	}
	require.NoError(t, input.Init())
	release := make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	acc := &blockedAccumulator{release: release}
	require.NoError(t, input.Start(acc))
	time.Sleep(30 * time.Millisecond)
	stopped := make(chan struct{})
	go func() {
		input.Stop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(time.Second):
		close(release)
		<-stopped
		t.Fatal("startup cleanup blocked before the agent began gathering")
	}
	require.Zero(t, activated.Load())
	require.Zero(t, acc.NMetrics())
}

func TestProfileDisappearingDuringStartupIsRetryable(t *testing.T) {
	for _, command := range []string{"subscribe_topic", "get_version", "connection"} {
		t.Run(command, func(t *testing.T) {
			mock, input := newMockRecorder(t, false)
			mock.onRequest = func(conn *websocket.Conn, request mockRequest) bool {
				if command == "connection" && request.Args["name"] == "profiles/Telemetry" {
					sendPublication(t, conn, false, map[string]any{"topic": "connection", "status": 404})
					return true
				}
				if request.Cmd != command ||
					(command == "subscribe_topic" && request.Args["name"] != "profiles/Telemetry") {
					return false
				}
				sendPublication(t, conn, false, map[string]any{"response": request.Request, "status": 404})
				return true
			}
			require.NoError(t, input.Init())
			var acc testutil.Accumulator
			var startup *internal.StartupError
			require.ErrorAs(t, input.Start(&acc), &startup)
			require.Equal(t, command == "subscribe_topic", startup.Retry)
			if startup.Retry {
				var missing *unavailableProfileError
				require.ErrorAs(t, startup, &missing)
				require.Equal(t, "Telemetry", missing.name)
			}
		})
	}
}

func TestFieldTypeHistorySurvivesRemovalAndDeletion(t *testing.T) {
	for _, transition := range []string{"remove", "delete"} {
		t.Run(transition, func(t *testing.T) {
			active := newSessionState(t)
			require.NoError(t, active.publication(&message{
				topic: "profiles/Telemetry", data: mockProfile(mockColumns("counter", "sint32"),
					[]any{[]any{int32(1), int64(1700000000123456), int32(7)}}, "recording")["data"],
			}))
			if transition == "remove" {
				require.NoError(t, active.publication(&message{
					topic: "profiles/Telemetry", data: map[string]any{
						"columns": mockColumns("temporary", "bool"),
					},
				}))
			} else {
				code := 404
				require.NoError(t, active.publication(&message{topic: "profiles/Telemetry", status: &code}))
			}
			require.NoError(t, active.publication(&message{
				topic: "profiles/Telemetry", data: mockProfile(mockColumns("counter", "bool"),
					[]any{[]any{int32(2), int64(1700000000123457), true}}, "recording")["data"],
			}))
			status := active.input.profileStats["Telemetry"]
			require.Equal(t, "sint32", status.fieldTypes["counter"])
			require.Equal(t, uint64(1), status.metricsEmitted)
			require.Equal(t, uint64(1), status.rowsRejected)
			require.False(t, status.schemaValid)
		})
	}
}

func TestNoneColumnDoesNotEstablishOrReplaceFieldType(t *testing.T) {
	t.Run("later concrete type is accepted", func(t *testing.T) {
		active := newSessionState(t)
		require.NoError(t, active.publication(&message{
			topic: "profiles/Telemetry",
			data: mockProfile(mockColumns("counter", "none"),
				[]any{[]any{int32(1), int64(1700000000123456), nil}}, "recording")["data"],
		}))
		require.Empty(t, active.input.profileStats["Telemetry"].fieldTypes)
		require.Zero(t, active.input.profileStats["Telemetry"].metricsEmitted)
		require.NoError(t, active.publication(&message{
			topic: "profiles/Telemetry",
			data: mockProfile(mockColumns("counter", "sint32"),
				[]any{[]any{int32(2), int64(1700000000123457), int32(7)}}, "recording")["data"],
		}))
		require.Equal(t, "sint32", active.input.profileStats["Telemetry"].fieldTypes["counter"])
		require.Equal(t, uint64(1), active.input.profileStats["Telemetry"].metricsEmitted)
	})

	t.Run("previous concrete type remains enforced", func(t *testing.T) {
		active := newSessionState(t)
		for _, data := range []any{
			mockProfile(mockColumns("counter", "sint32"),
				[]any{[]any{int32(1), int64(1700000000123456), int32(7)}}, "recording")["data"],
			mockProfile(mockColumns("counter", "none"),
				[]any{[]any{int32(2), int64(1700000000123457), nil}}, "recording")["data"],
			mockProfile(mockColumns("counter", "bool"),
				[]any{[]any{int32(3), int64(1700000000123458), true}}, "recording")["data"],
		} {
			require.NoError(t, active.publication(&message{topic: "profiles/Telemetry", data: data}))
		}
		status := active.input.profileStats["Telemetry"]
		require.Equal(t, "sint32", status.fieldTypes["counter"])
		require.Equal(t, uint64(1), status.metricsEmitted)
		require.Equal(t, uint64(1), status.rowsRejected)
		require.False(t, status.schemaValid)
	})
}

func TestFieldTypeHistorySurvivesReconnect(t *testing.T) {
	mock, input := newMockRecorder(t, false)
	mock.onProfile = func(conn *websocket.Conn, generation int64, binary bool) {
		typ := "sint32"
		var value any = int32(7)
		if generation > 1 {
			typ = "bool"
			value = true
		}
		sendPublication(t, conn, binary, mockProfile(mockColumns("counter", typ),
			[]any{[]any{int32(1), int64(1700000000123456), value}}, "recording"))
	}
	require.NoError(t, input.Init())
	var acc testutil.Accumulator
	startCollecting(t, input, &acc)
	require.Eventually(t, func() bool { return acc.NMetrics() == 1 }, time.Second, time.Millisecond)
	input.mu.Lock()
	active := input.run.session
	input.mu.Unlock()
	active.fail(io.EOF)
	require.Eventually(t, func() bool {
		input.mu.Lock()
		defer input.mu.Unlock()
		return input.profileStats["Telemetry"].rowsRejected == 1
	}, 3*time.Second, time.Millisecond)
	input.Stop()
	require.Equal(t, uint64(1), acc.NMetrics())
	require.Equal(t, int64(2), mock.logins.Load())
	require.Equal(t, "sint32", input.profileStats["Telemetry"].fieldTypes["counter"])
}

func TestInvalidProfileLayoutDoesNotInterruptOtherProfiles(t *testing.T) {
	for _, badColumns := range []any{
		false,
		make([]any, 0),
		[]any{map[string]any{"name": "timestamp_us", "type": "sint64"}},
		[]any{
			map[string]any{"name": "timestamp_us", "type": "uint64"},
			map[string]any{"name": "timestamp_us", "type": "uint64"},
		},
	} {
		t.Run(fmt.Sprint(badColumns), func(t *testing.T) {
			active := newSessionState(t)
			active.input.profileStats["Healthy"] = &profileStatus{fieldTypes: make(map[string]string)}
			active.profiles["Healthy"] = &subscribedProfile{config: Profile{Name: "Healthy"}, samples: true}
			valid := mockProfile(mockColumns("counter", "sint32"),
				[]any{[]any{int32(1), int64(1700000000123456), int32(7)}}, "recording")["data"]
			require.NoError(t, active.publication(&message{topic: "profiles/Telemetry", data: valid}))
			require.NoError(t, active.publication(&message{
				topic: "profiles/Telemetry", data: map[string]any{
					"columns": badColumns,
					"samples": []any{[]any{int32(2), int64(1700000000123457), int32(8)}},
				},
			}))
			require.NoError(t, active.publication(&message{topic: "profiles/Healthy", data: valid}))
			require.NoError(t, active.ctx.Err())
			status := active.input.profileStats["Telemetry"]
			require.False(t, status.schemaValid)
			require.Equal(t, uint64(1), status.rowsRejected)
			require.Equal(t, uint64(1), active.input.profileStats["Healthy"].metricsEmitted)
			require.NoError(t, active.publication(&message{topic: "profiles/Telemetry", data: valid}))
			require.True(t, status.schemaValid)
			require.Equal(t, uint64(2), status.metricsEmitted)
		})
	}
	active := newSessionState(t)
	require.NoError(t, active.publication(&message{
		topic: "profiles/Telemetry", data: map[string]any{
			"samples": []any{[]any{int32(1), int64(1700000000123456), int32(7)}},
		},
	}))
	require.Equal(t, uint64(1), active.input.profileStats["Telemetry"].rowsRejected)
	require.Zero(t, active.run.acc.(*testutil.Accumulator).NMetrics())
}

func TestFieldTypeHistoryHasBoundedCapacity(t *testing.T) {
	active := newSessionState(t)
	history := active.input.profileStats["Telemetry"].fieldTypes
	for index := range 65536 {
		history[strconv.Itoa(index)] = "sint32"
	}
	require.NoError(t, active.publication(&message{
		topic: "profiles/Telemetry", data: map[string]any{"columns": mockColumns("new", "sint32")},
	}))
	require.False(t, active.input.profileStats["Telemetry"].schemaValid)
	require.Len(t, history, 65536)
	require.ErrorContains(t, active.run.acc.(*testutil.Accumulator).FirstError(), "history exceeds")
}
