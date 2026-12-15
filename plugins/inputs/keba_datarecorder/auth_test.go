package keba_datarecorder

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/influxdata/telegraf/config"
	"github.com/influxdata/telegraf/plugins/inputs"
	"github.com/influxdata/telegraf/testutil"
)

func configuredInput(host string) *Datarecorder {
	input := inputs.Inputs["keba_datarecorder"]().(*Datarecorder)
	input.Host = host
	input.Username = config.NewSecret([]byte("test-user"))
	password := config.NewSecret([]byte("test-password"))
	input.Password = &password
	input.Profiles = []Profile{{Name: "Telemetry"}}
	input.Log = testutil.Logger{}
	input.ConnectTimeout = config.Duration(time.Second)
	input.RequestTimeout = config.Duration(time.Second)
	input.WriteTimeout = config.Duration(time.Second)
	return input
}

func TestLoginValidation(t *testing.T) {
	for _, test := range []struct {
		name    string
		status  int
		body    string
		wantErr string
	}{
		{"access_only", 200, `{"access_token":"opaque","token_type":"bearer","inactivity_timeout":-1}`, ""},
		{"missing_access", 200, `{"token_type":"bearer"}`, "access_token"},
		{"missing_type", 200, `{"access_token":"opaque"}`, "token_type"},
		{"password_expired", 200, `{"access_token":"opaque","token_type":"bearer","password_expired":true}`, "expired"},
		{"invalid_json", 200, `{"access_token":`, "JSON"},
		{"trailing_json", 200, `{"access_token":"opaque","token_type":"bearer"} {}`, "JSON"},
		{"oversized", 200, strings.Repeat("x", maxLoginResponseSize+1), "64KiB"},
		{"rejected", 400, `{"error":{"key":"invalid_credentials","msg":"test-password"}}`, "invalid_credentials"},
		{"non_json_rejection", 500, `upstream unavailable`, "status 500"},
		{"unsafe_error_key", 400, `{"error":{"key":"secret\ninjected"}}`, "status 400"},
		{"long_error_key", 400, `{"error":{"key":"` + strings.Repeat("x", 129) + `"}}`, "status 400"},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodPost, r.Method)
				assert.Equal(t, "/api/v4/access-service/login", r.URL.Path)
				assert.Empty(t, r.URL.RawQuery)
				assert.Empty(t, r.Header.Get("Authorization"))
				w.WriteHeader(test.status)
				_, err := w.Write([]byte(test.body))
				assert.NoError(t, err)
			}))
			defer server.Close()
			input := configuredInput(strings.TrimPrefix(server.URL, "http://"))
			enabled := false
			input.Enable = &enabled
			require.NoError(t, input.Init())
			token, err := input.login(context.Background())
			if test.wantErr != "" {
				require.ErrorContains(t, err, test.wantErr)
				require.NotContains(t, err.Error(), "test-password")
				return
			}
			require.NoError(t, err)
			defer token.Destroy()
			value, err := token.Get()
			require.NoError(t, err)
			defer value.Destroy()
			require.Equal(t, "opaque", value.String())
		})
	}
}

type failingResponseReader struct{ err error }

func (r failingResponseReader) Read([]byte) (int, error) { return 0, r.err }
func (failingResponseReader) Close() error               { return nil }

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func TestLoginSecretAndTransportFailures(t *testing.T) {
	sentinel := errors.New("test response read failed")
	for _, test := range []struct {
		name    string
		change  func(*Datarecorder)
		wantErr string
	}{
		{
			"unresolved_username",
			func(d *Datarecorder) { d.Username = config.NewSecret([]byte("@{absent:username}")) },
			"resolving username",
		},
		{"empty_username", func(d *Datarecorder) { d.Username.Destroy() }, "resolved username is empty"},
		{
			"unresolved_password",
			func(d *Datarecorder) { *d.Password = config.NewSecret([]byte("@{absent:password}")) },
			"resolving password",
		},
		{"invalid_request_url", func(d *Datarecorder) { d.loginURL = "http://bad\nhost/login" }, "creating login request"},
		{
			"broken_response_body",
			func(d *Datarecorder) {
				d.http.Transport = roundTripperFunc(func(*http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: 200, Body: failingResponseReader{err: sentinel}}, nil
				})
			},
			"reading login response",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			input := configuredInput("device")
			require.NoError(t, input.Init())
			test.change(input)
			_, err := input.login(t.Context())
			require.ErrorContains(t, err, test.wantErr)
			if test.name == "broken_response_body" {
				require.ErrorIs(t, err, sentinel)
			}
		})
	}
}

func TestConfigurationRejectsInvalidSelectionsAndLimits(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*Datarecorder)
	}{
		{"missing_username", func(d *Datarecorder) { d.Username.Destroy() }},
		{"no_profiles", func(d *Datarecorder) { d.Profiles = nil }},
		{"empty_profile", func(d *Datarecorder) { d.Profiles[0].Name = "" }},
		{"long_profile", func(d *Datarecorder) { d.Profiles[0].Name = strings.Repeat("x", 33) }},
		{"duplicate_profile", func(d *Datarecorder) { d.Profiles = append(d.Profiles, d.Profiles[0]) }},
		{"empty_variable", func(d *Datarecorder) { d.Profiles[0].Variables = []string{""} }},
		{"duplicate_variable", func(d *Datarecorder) { d.Profiles[0].Variables = []string{"x", "x"} }},
		{"unselected_alias", func(d *Datarecorder) {
			d.Profiles[0].Variables = []string{"x"}
			d.Profiles[0].FieldNames = map[string]string{"other": "alias"}
		}},
		{"duplicate_alias", func(d *Datarecorder) {
			d.Profiles[0].FieldNames = map[string]string{"x": "alias", "y": "alias"}
		}},
		{"bad_timeout", func(d *Datarecorder) { d.WriteTimeout = 0 }},
		{"bad_heartbeat", func(d *Datarecorder) { d.PongTimeout = d.PingInterval }},
		{"bad_backoff", func(d *Datarecorder) { d.MaxReconnectInterval = 0 }},
		{"bad_queue_count", func(d *Datarecorder) { d.MaxQueuedMessages = 0 }},
		{"bad_queue_bytes", func(d *Datarecorder) { d.MaxQueuedBytes = d.MaxMessageSize - 1 }},
		{"bad_ca", func(d *Datarecorder) { d.TLSCA = "nonexistent-test-certificate.pem" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			input := configuredInput("device")
			test.change(input)
			require.Error(t, input.Init())
		})
	}
	valid := configuredInput("[2001:db8::1]")
	valid.Enable = nil
	valid.Profiles[0].Variables = []string{"counter"}
	valid.Profiles[0].FieldNames = map[string]string{"counter": "value"}
	require.NoError(t, valid.Init())
	require.Equal(t, "https://[2001:db8::1]:443/api/v4/access-service/login", valid.loginURL)
	disabled := false
	valid.Enable = &disabled
	require.NoError(t, valid.Init())
	require.Equal(t, "http://[2001:db8::1]:80/api/v4/access-service/login", valid.loginURL)
}

func TestSampleConfigLoadsIntoRegisteredInput(t *testing.T) {
	c := config.NewConfig()
	require.NoError(t, c.LoadConfigData([]byte(inputs.Inputs["keba_datarecorder"]().SampleConfig()), "sample.conf"))
	require.Len(t, c.Inputs, 1)
	input, ok := c.Inputs[0].Input.(*Datarecorder)
	require.True(t, ok)
	require.NoError(t, input.Init())
	require.NotNil(t, input.Password)
	require.Equal(t, "Telemetry", input.Profiles[0].Name)
	require.True(t, input.Binary)
}

var _ io.ReadCloser = failingResponseReader{}

func TestLoginRedirectAndCancellation(t *testing.T) {
	destinationCalled := false
	destination := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		destinationCalled = true
	}))
	defer destination.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, destination.URL, http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	input := configuredInput(strings.TrimPrefix(server.URL, "http://"))
	disabled := false
	input.Enable = &disabled
	require.NoError(t, input.Init())
	_, err := input.login(context.Background())
	require.ErrorContains(t, err, "redirect")
	require.False(t, destinationCalled)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = input.login(ctx)
	require.ErrorIs(t, err, context.Canceled)
}

func TestConfigurationValidation(t *testing.T) {
	for _, host := range []string{
		"", "https://device", "device/path", "user@device", "device?auth_token=x",
		"device:0", "device:65536", "device:", "2001:db8::1", "[not-an-ip]", "[v1.future]",
	} {
		input := configuredInput(host)
		require.Error(t, input.Init())
	}

	input := configuredInput("[2001:db8::1]:8443")
	require.NoError(t, input.Init())
	require.Equal(t, "wss://[2001:db8::1]:8443/api/v4/datarecorder-service", input.socketURL)
	require.Equal(t, "https://[2001:db8::1]:8443/api/v4/access-service/login", input.loginURL)
	input.Password = nil
	require.Error(t, input.Init())
	input = configuredInput("device")
	input.SubscriptionInterval = config.Duration(10500 * time.Microsecond)
	require.Error(t, input.Init())
	input = configuredInput("device")
	input.Profiles[0].FieldNames = map[string]string{"value": "sample_rec_no"}
	require.Error(t, input.Init())
}

func TestStopCancelsLoginBeforeSocketCreation(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(entered)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer server.Close()
	defer close(release)
	input := configuredInput(strings.TrimPrefix(server.URL, "http://"))
	disabled := false
	input.Enable = &disabled
	require.NoError(t, input.Init())
	var acc testutil.Accumulator
	started := make(chan error, 1)
	go func() { started <- input.Start(&acc) }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("login was not attempted")
	}
	input.Stop()
	require.Error(t, <-started)
	require.Nil(t, input.run)
	require.Zero(t, acc.NMetrics())
}

type versionLogRecorder struct {
	testutil.Logger
	lines chan string
}

func (l *versionLogRecorder) Debugf(format string, arguments ...any) {
	l.lines <- fmt.Sprintf(format, arguments...)
}

func TestRemoteOperationAndVersionLogsAreQuotedAndBounded(t *testing.T) {
	operation := "connection\nforged:" + strings.Repeat("x", 512)
	text := (&remoteError{operation: operation, status: 503, key: "safe_error"}).Error()
	require.NotContains(t, text, "\n")
	require.Contains(t, text, `\n`)
	require.Contains(t, text, "...")
	require.Less(t, len(text), 350)
	mock, input := newMockRecorder(t, false)
	mock.onRequest = func(conn *websocket.Conn, request mockRequest) bool {
		if request.Cmd != "get_version" {
			return false
		}
		sendPublication(t, conn, false, map[string]any{
			"response": request.Request, "status": 200,
			"result": map[string]any{"version": operation},
		})
		return true
	}
	log := &versionLogRecorder{lines: make(chan string, 1)}
	input.Log = log
	require.NoError(t, input.Init())
	var acc testutil.Accumulator
	require.NoError(t, input.Start(&acc))
	input.Stop()
	recorded := <-log.lines
	require.NotContains(t, recorded, "\n")
	require.Contains(t, recorded, `\n`)
	require.Less(t, len(recorded), 350)
}
