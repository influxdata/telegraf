package warp10

import (
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/influxdata/telegraf/config"
	"github.com/influxdata/telegraf/internal"
	"github.com/influxdata/telegraf/models"
	"github.com/influxdata/telegraf/plugins/outputs"
	"github.com/influxdata/telegraf/testutil"
)

type ErrorTest struct {
	Message  string
	Expected string
}

func TestWriteWarp10(t *testing.T) {
	w := Warp10{
		Prefix:  "unit.test",
		WarpURL: "http://localhost:8090",
		Token:   config.NewSecret([]byte("WRITE")),
	}

	payload := w.GenWarp10Payload(testutil.MockMetrics())
	require.Exactly(t, "1257894000000000// unit.testtest1.value{source=telegraf,tag1=value1} 1.000000\n", payload)
}

func TestWriteWarp10ValueNaN(t *testing.T) {
	w := Warp10{
		Prefix:  "unit.test",
		WarpURL: "http://localhost:8090",
		Token:   config.NewSecret([]byte("WRITE")),
	}

	payload := w.GenWarp10Payload(testutil.MockMetricsWithValue(math.NaN()))
	require.Exactly(t, "1257894000000000// unit.testtest1.value{source=telegraf,tag1=value1} NaN\n", payload)
}

func TestWriteWarp10ValueInfinity(t *testing.T) {
	w := Warp10{
		Prefix:  "unit.test",
		WarpURL: "http://localhost:8090",
		Token:   config.NewSecret([]byte("WRITE")),
	}

	payload := w.GenWarp10Payload(testutil.MockMetricsWithValue(math.Inf(1)))
	require.Exactly(t, "1257894000000000// unit.testtest1.value{source=telegraf,tag1=value1} Infinity\n", payload)
}

func TestWriteWarp10ValueMinusInfinity(t *testing.T) {
	w := Warp10{
		Prefix:  "unit.test",
		WarpURL: "http://localhost:8090",
		Token:   config.NewSecret([]byte("WRITE")),
	}

	payload := w.GenWarp10Payload(testutil.MockMetricsWithValue(math.Inf(-1)))
	require.Exactly(t, "1257894000000000// unit.testtest1.value{source=telegraf,tag1=value1} -Infinity\n", payload)
}

func TestWriteWarp10EncodedTags(t *testing.T) {
	w := Warp10{
		Prefix:  "unit.test",
		WarpURL: "http://localhost:8090",
		Token:   config.NewSecret([]byte("WRITE")),
	}

	metrics := testutil.MockMetrics()
	for _, metric := range metrics {
		metric.AddTag("encoded{tag", "value1,value2")
	}

	payload := w.GenWarp10Payload(metrics)
	require.Exactly(t, "1257894000000000// unit.testtest1.value{encoded%7Btag=value1%2Cvalue2,source=telegraf,tag1=value1} 1.000000\n", payload)
}

func TestDefaultAuthFailureSameTokenBlocksWrites(t *testing.T) {
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("X-Warp10-Token") == "NEW_TOKEN" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
		writeWarpResponse(t, w, "Invalid token")
	}))
	defer server.Close()

	creator, ok := outputs.Outputs["warp10"]
	require.True(t, ok)
	plugin, ok := creator().(*Warp10)
	require.True(t, ok)
	require.Equal(t, uint(5), plugin.AuthErrorRetries)
	plugin.WarpURL = server.URL
	plugin.Token = config.NewSecret([]byte("BAD_TOKEN"))
	plugin.PrintErrorBody = true
	model, err := models.NewRunningOutput(
		plugin,
		&models.OutputConfig{Name: "warp10", ID: t.Name()},
		2,
		3,
	)
	require.NoError(t, err)
	require.NoError(t, model.Init())
	defer model.Close()
	for i := range 3 {
		model.AddMetric(testutil.TestMetric(float64(i)))
	}

	for attempt := 1; attempt <= defaultAuthErrorRetries+1; attempt++ {
		require.ErrorContains(t, model.WriteBatch(), "Invalid token")
		require.Equal(t, int64(attempt), requests.Load())
		require.Equal(t, 3, model.BufferLength())
	}
	for range 20 {
		err = model.WriteBatch()
		require.ErrorContains(t, err, "waiting for token change")
		var writeErr *internal.PartialWriteError
		require.NotErrorAs(t, err, &writeErr)
		require.Equal(t, int64(defaultAuthErrorRetries+1), requests.Load())
		require.Equal(t, 3, model.BufferLength())
	}

	require.NoError(t, plugin.Token.Set([]byte("NEW_TOKEN")))
	require.NoError(t, model.WriteBatch())
	require.Equal(t, 1, model.BufferLength())
	require.NoError(t, model.WriteBatch())
	require.Zero(t, model.BufferLength())
	require.Equal(t, int64(defaultAuthErrorRetries+3), requests.Load())
	require.False(t, plugin.hasFailedToken)
	require.Zero(t, plugin.authRetriesLeft)
}

func TestSuspendedApplicationRetriesWithoutTokenChange(t *testing.T) {
	var requests atomic.Int64
	var suspended atomic.Bool
	suspended.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		if suspended.Load() {
			w.WriteHeader(http.StatusForbidden)
			writeWarpResponse(t, w, "Application suspended or closed")
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	plugin := &Warp10{
		WarpURL:          server.URL,
		Token:            config.NewSecret([]byte("WRITE")),
		AuthErrorRetries: 1,
		PrintErrorBody:   true,
		Log:              testutil.Logger{Quiet: true},
	}
	require.NoError(t, plugin.Init())
	require.NoError(t, plugin.Connect())

	// Suspension is not a rejected token, so the retry budget must not latch
	// the plugin onto "waiting for token change".
	for attempt := 1; attempt <= 3; attempt++ {
		require.ErrorContains(t, plugin.Write(testutil.MockMetrics()), "Application suspended or closed")
		require.Equal(t, int64(attempt), requests.Load())
		require.False(t, plugin.hasFailedToken)
	}

	// Unsuspending the application with the token unchanged resumes writes.
	suspended.Store(false)
	require.NoError(t, plugin.Write(testutil.MockMetrics()))
	require.Equal(t, int64(4), requests.Load())
	require.Zero(t, plugin.authRetriesLeft)
}

func TestAuthFailureSameTokenBlocksWrites(t *testing.T) {
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
		writeWarpResponse(t, w, "Invalid token")
	}))
	defer server.Close()

	plugin := &Warp10{
		WarpURL:          server.URL,
		Token:            config.NewSecret([]byte("BAD_TOKEN")),
		AuthErrorRetries: 3,
		PrintErrorBody:   true,
		Log:              testutil.Logger{Quiet: true},
	}
	require.NoError(t, plugin.Init())
	require.NoError(t, plugin.Connect())

	input := testutil.MockMetrics()
	for attempt := 1; attempt <= 4; attempt++ {
		require.ErrorContains(t, plugin.Write(input), "Invalid token")
		require.Equal(t, int64(attempt), requests.Load())
	}
	for range 2 {
		require.ErrorContains(t, plugin.Write(input), "waiting for token change")
		require.Equal(t, int64(4), requests.Load())
	}
}

func TestAuthErrorRetriesZeroPreservesImmediateRetries(t *testing.T) {
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
		writeWarpResponse(t, w, "Invalid token")
	}))
	defer server.Close()

	plugin := &Warp10{
		WarpURL:        server.URL,
		Token:          config.NewSecret([]byte("BAD_TOKEN")),
		PrintErrorBody: true,
		Log:            testutil.Logger{Quiet: true},
	}
	require.NoError(t, plugin.Init())
	require.NoError(t, plugin.Connect())

	for range 2 {
		require.ErrorContains(t, plugin.Write(testutil.MockMetrics()), "Invalid token")
	}
	require.Equal(t, int64(2), requests.Load())
}

func TestWriteResponses(t *testing.T) {
	tests := []struct {
		name        string
		status      int
		body        string
		bodyMessage string
		authError   bool
	}{
		{name: "success", status: http.StatusOK},
		{name: "invalid token", status: http.StatusInternalServerError, body: "Invalid token", bodyMessage: "Invalid token", authError: true},
		{name: "expired token", status: http.StatusInternalServerError, body: "Token Expired", bodyMessage: "Token Expired", authError: true},
		{name: "revoked token", status: http.StatusInternalServerError, body: "Token revoked", bodyMessage: "Token revoked", authError: true},
		{name: "missing write token", status: http.StatusInternalServerError, body: "Write token missing", bodyMessage: "Write token missing", authError: true},
		{
			name: "application suspended", status: http.StatusInternalServerError,
			body: "Application suspended or closed", bodyMessage: "Application suspended or closed",
		},
		{
			name: "monthly active data streams", status: http.StatusInternalServerError,
			body: "exceed your Monthly Active Data Streams limit", bodyMessage: "Exceeded Monthly Active Data Streams limit",
		},
		{
			name: "monthly active data streams alternate wording", status: http.StatusInternalServerError,
			body: "exceed the Monthly Active Data Streams limit", bodyMessage: "Exceeded Monthly Active Data Streams limit",
		},
		{
			name: "daily data points", status: http.StatusInternalServerError,
			body: "Daily Data Points limit being already exceeded", bodyMessage: "Exceeded Daily Data Points limit",
		},
		{name: "broken pipe", status: http.StatusInternalServerError, body: "write: broken pipe", bodyMessage: "broken pipe"},
		{
			name: "service unavailable", status: http.StatusServiceUnavailable,
			body: "<title>Error 503: server unavailable</title>", bodyMessage: "<title>Error 503: server unavailable</title>",
		},
		{name: "unknown server error", status: http.StatusInternalServerError, body: "temporary upstream error", bodyMessage: "temporary upstream error"},
		{name: "empty error body", status: http.StatusInternalServerError, bodyMessage: "Empty return"},
		{
			name:        "authentication text beyond response body limit",
			status:      http.StatusInternalServerError,
			body:        strings.Repeat("x", maxErrorBodySize) + " Invalid token",
			bodyMessage: strings.Repeat("x", 511),
		},
	}

	for _, tt := range tests {
		for _, printErrorBody := range []bool{false, true} {
			t.Run(tt.name+"/print_error_body="+strconv.FormatBool(printErrorBody), func(t *testing.T) {
				var requests atomic.Int64
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					if r.URL.Path != "/api/v0/update" {
						t.Errorf("unexpected request path: %s", r.URL.Path)
					}
					if r.Header.Get("X-Warp10-Token") != "WRITE" {
						t.Errorf("unexpected write token header")
					}
					w.WriteHeader(tt.status)
					writeWarpResponse(t, w, tt.body)
				}))
				defer server.Close()

				plugin := &Warp10{
					WarpURL:          server.URL,
					Token:            config.NewSecret([]byte("WRITE")),
					AuthErrorRetries: 1,
					PrintErrorBody:   printErrorBody,
					Log:              testutil.Logger{Quiet: true},
				}
				require.NoError(t, plugin.Init())
				require.NoError(t, plugin.Connect())

				err := plugin.Write(testutil.MockMetrics())
				if tt.status == http.StatusOK {
					require.NoError(t, err)
					require.Equal(t, int64(1), requests.Load())
					return
				}

				message := strconv.Itoa(tt.status) + " " + http.StatusText(tt.status)
				if printErrorBody {
					message = tt.bodyMessage
				}
				require.EqualError(t, err, server.URL+": "+message)
				var writeErr *internal.PartialWriteError
				require.NotErrorAs(t, err, &writeErr)

				err = plugin.Write(testutil.MockMetrics())
				require.Error(t, err)
				require.NotErrorAs(t, err, &writeErr)
				require.EqualError(t, err, server.URL+": "+message)
				require.Equal(t, int64(2), requests.Load())
				if tt.authError {
					err = plugin.Write(testutil.MockMetrics())
					require.ErrorContains(t, err, "waiting for token change")
					require.NotErrorAs(t, err, &writeErr)
					require.Equal(t, int64(2), requests.Load())
				}
			})
		}
	}
}

func TestAuthFailureBufferSemantics(t *testing.T) {
	tests := []struct {
		name      string
		batchSize int
	}{
		{name: "partial buffer batch", batchSize: 2},
		{name: "whole buffer batch", batchSize: 3},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var requests atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.Header.Get("X-Warp10-Token") == "NEW_TOKEN" {
					w.WriteHeader(http.StatusOK)
					return
				}
				w.WriteHeader(http.StatusInternalServerError)
				writeWarpResponse(t, w, "Invalid token")
			}))
			defer server.Close()

			plugin := &Warp10{
				WarpURL:          server.URL,
				Token:            config.NewSecret([]byte("BAD_TOKEN")),
				AuthErrorRetries: 1,
				PrintErrorBody:   true,
			}
			model, err := models.NewRunningOutput(
				plugin,
				&models.OutputConfig{Name: "warp10", ID: t.Name()},
				tt.batchSize,
				3,
			)
			require.NoError(t, err)
			require.NoError(t, model.Init())
			defer model.Close()
			for i := range 3 {
				model.AddMetric(testutil.TestMetric(float64(i)))
			}

			require.ErrorContains(t, model.WriteBatch(), "Invalid token")
			require.Equal(t, 3, model.BufferLength())
			require.Equal(t, int64(1), requests.Load())

			require.ErrorContains(t, model.WriteBatch(), "Invalid token")
			require.Equal(t, 3, model.BufferLength())
			require.Equal(t, int64(2), requests.Load())

			// An exhausted retry budget must return an error and retain the whole buffer.
			require.ErrorContains(t, model.WriteBatch(), "waiting for token change")
			require.Equal(t, 3, model.BufferLength())
			require.Equal(t, int64(2), requests.Load())

			// A refreshed token bypasses the latch and allows buffered data to drain.
			require.NoError(t, plugin.Token.Set([]byte("NEW_TOKEN")))
			require.NoError(t, model.WriteBatch())
			require.Equal(t, 3-tt.batchSize, model.BufferLength())
			require.Equal(t, int64(3), requests.Load())
			if model.BufferLength() > 0 {
				require.NoError(t, model.WriteBatch())
			}
			require.Zero(t, model.BufferLength())
		})
	}
}

func TestTransientFailurePreservesBuffer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		writeWarpResponse(t, w, "Daily Data Points limit being already exceeded")
	}))
	defer server.Close()

	plugin := &Warp10{
		WarpURL:        server.URL,
		Token:          config.NewSecret([]byte("WRITE")),
		PrintErrorBody: true,
	}
	model, err := models.NewRunningOutput(
		plugin,
		&models.OutputConfig{Name: "warp10", ID: t.Name()},
		2,
		3,
	)
	require.NoError(t, err)
	require.NoError(t, model.Init())
	defer model.Close()
	for i := range 3 {
		model.AddMetric(testutil.TestMetric(float64(i)))
	}

	for range 2 {
		err = model.WriteBatch()
		require.ErrorContains(t, err, "Exceeded Daily Data Points limit")
		var writeErr *internal.PartialWriteError
		require.NotErrorAs(t, err, &writeErr)
		require.Equal(t, 3, model.BufferLength())
	}
}

func TestTransientFailureClearsAuthRetryState(t *testing.T) {
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		if requests.Add(1) == 1 {
			writeWarpResponse(t, w, "Invalid token")
			return
		}
		writeWarpResponse(t, w, "Daily Data Points limit being already exceeded")
	}))
	defer server.Close()

	plugin := &Warp10{
		WarpURL:          server.URL,
		Token:            config.NewSecret([]byte("WRITE")),
		AuthErrorRetries: 1,
		PrintErrorBody:   true,
	}
	require.NoError(t, plugin.Init())
	require.NoError(t, plugin.Connect())
	require.ErrorContains(t, plugin.Write(testutil.MockMetrics()), "Invalid token")
	for range 2 {
		require.ErrorContains(t, plugin.Write(testutil.MockMetrics()), "Exceeded Daily Data Points limit")
	}
	require.Equal(t, int64(3), requests.Load())
}

func TestTransportFailurePreservesAuthRetryState(t *testing.T) {
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		switch requests.Add(1) {
		case 1:
			w.WriteHeader(http.StatusInternalServerError)
			writeWarpResponse(t, w, "Invalid token")
		case 2:
			hijacker, ok := w.(http.Hijacker)
			if !ok {
				t.Error("HTTP test server does not support hijacking")
				return
			}
			conn, _, err := hijacker.Hijack()
			if err != nil {
				t.Errorf("hijacking connection failed: %v", err)
				return
			}
			if err := conn.Close(); err != nil {
				t.Errorf("closing connection failed: %v", err)
			}
		}
	}))
	defer server.Close()

	plugin := &Warp10{
		WarpURL:          server.URL,
		Token:            config.NewSecret([]byte("WRITE")),
		AuthErrorRetries: 1,
		PrintErrorBody:   true,
		Log:              testutil.Logger{Quiet: true},
	}
	require.NoError(t, plugin.Init())
	require.NoError(t, plugin.Connect())
	require.ErrorContains(t, plugin.Write(testutil.MockMetrics()), "Invalid token")
	require.Error(t, plugin.Write(testutil.MockMetrics()))
	require.Equal(t, int64(2), requests.Load())
	for range 2 {
		require.ErrorContains(t, plugin.Write(testutil.MockMetrics()), "waiting for token change")
		require.Equal(t, int64(2), requests.Load())
	}
}

func TestTransportFailurePreservesBuffer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := server.URL
	server.Close()

	plugin := &Warp10{
		WarpURL: url,
		Token:   config.NewSecret([]byte("WRITE")),
	}
	model, err := models.NewRunningOutput(
		plugin,
		&models.OutputConfig{Name: "warp10", ID: t.Name()},
		2,
		3,
	)
	require.NoError(t, err)
	require.NoError(t, model.Init())
	defer model.Close()
	for i := range 3 {
		model.AddMetric(testutil.TestMetric(float64(i)))
	}

	err = model.WriteBatch()
	require.Error(t, err)
	var writeErr *internal.PartialWriteError
	require.NotErrorAs(t, err, &writeErr)
	require.Equal(t, 3, model.BufferLength())
}

func TestTransportFailureRecoversOnNextWrite(t *testing.T) {
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) == 1 {
			hijacker, ok := w.(http.Hijacker)
			if !ok {
				t.Error("HTTP test server does not support hijacking")
				return
			}
			conn, _, err := hijacker.Hijack()
			if err != nil {
				t.Errorf("hijacking connection failed: %v", err)
				return
			}
			if err := conn.Close(); err != nil {
				t.Errorf("closing connection failed: %v", err)
			}
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	plugin := &Warp10{
		WarpURL:          server.URL,
		Token:            config.NewSecret([]byte("WRITE")),
		AuthErrorRetries: 5,
	}
	require.NoError(t, plugin.Init())
	require.NoError(t, plugin.Connect())

	require.Error(t, plugin.Write(testutil.MockMetrics()))
	require.NoError(t, plugin.Write(testutil.MockMetrics()))
	require.Equal(t, int64(2), requests.Load())
}

func TestHandleWarp10Error(t *testing.T) {
	tests := [...]*ErrorTest{
		{
			Message: `
			<html>
			<head>
			<meta http-equiv="Content-Type" content="text/html;charset=utf-8"/>
			<title>Error 500 io.warp10.script.WarpScriptException: Invalid token.</title>
			</head>
			<body><h2>HTTP ERROR 500</h2>
			<p>Problem accessing /api/v0/update. Reason:
			<pre>    io.warp10.script.WarpScriptException: Invalid token.</pre></p>
			</body>
			</html>
			`,
			Expected: "Invalid token",
		},
		{
			Message: `
			<html>
			<head>
			<meta http-equiv="Content-Type" content="text/html;charset=utf-8"/>
			<title>Error 500 io.warp10.script.WarpScriptException: Token Expired.</title>
			</head>
			<body><h2>HTTP ERROR 500</h2>
			<p>Problem accessing /api/v0/update. Reason:
			<pre>    io.warp10.script.WarpScriptException: Token Expired.</pre></p>
			</body>
			</html>
			`,
			Expected: "Token Expired",
		},
		{
			Message: `
			<html>
			<head>
			<meta http-equiv="Content-Type" content="text/html;charset=utf-8"/>
			<title>Error 500 io.warp10.script.WarpScriptException: Token revoked.</title>
			</head>
			<body><h2>HTTP ERROR 500</h2>
			<p>Problem accessing /api/v0/update. Reason:
			<pre>    io.warp10.script.WarpScriptException: Token revoked.</pre></p>
			</body>
			</html>
			`,
			Expected: "Token revoked",
		},
		{
			Message: `
			<html>
			<head>
			<meta http-equiv="Content-Type" content="text/html;charset=utf-8"/>
			<title>Error 500 io.warp10.script.WarpScriptException: Write token missing.</title>
			</head>
			<body><h2>HTTP ERROR 500</h2>
			<p>Problem accessing /api/v0/update. Reason:
			<pre>    io.warp10.script.WarpScriptException: Write token missing.</pre></p>
			</body>
			</html>
			`,
			Expected: "Write token missing",
		},
		{
			Message: `
			<html>
			<head>
			<title>Error 403 io.warp10.script.WarpScriptException: Application suspended or closed.</title>
			</head>
			</html>
			`,
			Expected: "Application suspended or closed",
		},
		{
			Message:  `<title>Error 503: server unavailable</title>`,
			Expected: "<title>Error 503: server unavailable</title>",
		},
	}

	for _, handledError := range tests {
		payload := HandleError(handledError.Message, 511)
		require.Exactly(t, handledError.Expected, payload)
	}
}

func writeWarpResponse(t *testing.T, w http.ResponseWriter, body string) {
	t.Helper()
	if _, err := w.Write([]byte(body)); err != nil {
		t.Errorf("writing test response failed: %v", err)
	}
}
