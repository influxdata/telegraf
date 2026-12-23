package opentelemetry

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/influxdata/influxdb-observability/common"
	"github.com/influxdata/influxdb-observability/influx2otel"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/pmetric/pmetricotlp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/config"
	"github.com/influxdata/telegraf/internal"
	"github.com/influxdata/telegraf/metric"
	"github.com/influxdata/telegraf/testutil"
)

func TestOpenTelemetry(t *testing.T) {
	expect := pmetric.NewMetrics()
	{
		rm := expect.ResourceMetrics().AppendEmpty()
		rm.Resource().Attributes().PutStr("host.name", "potato")
		rm.Resource().Attributes().PutStr("attr-key", "attr-val")
		ilm := rm.ScopeMetrics().AppendEmpty()
		ilm.Scope().SetName("My Library Name")
		m := ilm.Metrics().AppendEmpty()
		m.SetName("cpu_temp")
		m.SetEmptyGauge()
		dp := m.Gauge().DataPoints().AppendEmpty()
		dp.Attributes().PutStr("foo", "bar")
		dp.SetTimestamp(pcommon.Timestamp(1622848686000000000))
		dp.SetDoubleValue(87.332)
	}
	m := newMockOtelService(t)
	t.Cleanup(m.Cleanup)

	metricsConverter, err := influx2otel.NewLineProtocolToOtelMetrics(common.NoopLogger{})
	require.NoError(t, err)
	plugin := &OpenTelemetry{
		ServiceAddress:   m.Address(),
		Timeout:          config.Duration(time.Second),
		Headers:          map[string]string{"test": "header1"},
		Attributes:       map[string]string{"attr-key": "attr-val"},
		metricsConverter: metricsConverter,
		otlpMetricClient: &gRPCClient{
			grpcClientConn:       m.GrpcClient(),
			metricsServiceClient: pmetricotlp.NewGRPCClient(m.GrpcClient()),
		},
		Log: testutil.Logger{},
	}

	input := metric.New(
		"cpu_temp",
		map[string]string{
			"foo":               "bar",
			"otel.library.name": "My Library Name",
			"host.name":         "potato",
		},
		map[string]any{
			"gauge": 87.332,
		},
		time.Unix(0, 1622848686000000000),
	)

	require.NoError(t, plugin.Write([]telegraf.Metric{input}))

	got := m.GotMetrics()

	marshaller := pmetric.JSONMarshaler{}
	expectJSON, err := marshaller.MarshalMetrics(expect)
	require.NoError(t, err)

	gotJSON, err := marshaller.MarshalMetrics(got)
	require.NoError(t, err)

	require.JSONEq(t, string(expectJSON), string(gotJSON))
}

func TestMetricTypeOverrides(t *testing.T) {
	server := newMockOtelService(t)
	t.Cleanup(server.Cleanup)

	cfg := config.NewConfig()
	require.NoError(t, cfg.LoadConfigData([]byte(`
[[outputs.opentelemetry]]
  [outputs.opentelemetry.headers]
    test = "header1"
  [outputs.opentelemetry.metric_types]
    counter = ["requests_*", "traffic"]
    gauge = ["requests_active", "queue_depth", "connections"]
`), config.EmptySourcePath))
	require.Len(t, cfg.Outputs, 1)
	require.NoError(t, cfg.Outputs[0].Init())
	plugin := cfg.Outputs[0].Output.(*OpenTelemetry)
	plugin.ServiceAddress = server.Address()
	require.NoError(t, plugin.Connect())
	t.Cleanup(func() { require.NoError(t, plugin.Close()) })

	ts := time.Unix(123, 0)
	fields := map[string]any{"value": 42.0}
	input := []telegraf.Metric{
		metric.New("requests_total", nil, fields, ts),
		metric.New("requests_active", nil, fields, ts, telegraf.Counter),
		metric.New("queue_depth", nil, fields, ts, telegraf.Counter),
		metric.New("cache_hits", nil, fields, ts, telegraf.Counter),
		metric.New("temperature", nil, fields, ts),
		metric.New("traffic", nil, map[string]any{"rx": 7.0, "tx": 8.0}, ts, telegraf.Gauge),
		metric.New("requests_completed", nil, map[string]any{"gauge": 7.0, "start_time": "1970-01-01T00:01:00Z"}, ts),
		metric.New("connections", nil, map[string]any{"counter": 8.0}, ts, telegraf.Counter),
		metric.New("requests_size", nil, map[string]any{"count": 1.0, "sum": 2.0, "0.5": 2.0}, ts, telegraf.Summary),
		metric.New("requests_duration", nil, map[string]any{"count": 1.0, "sum": 2.0, "+Inf": 1.0}, ts, telegraf.Histogram),
	}
	require.NoError(t, plugin.Write(input))
	require.Equal(t, telegraf.Untyped, input[0].Type())
	require.Equal(t, telegraf.Counter, input[1].Type())

	received := server.GotMetrics()
	require.Equal(t, len(input)+1, received.MetricCount()) // traffic has two fields
	metrics := received.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics()
	types := make(map[string]pmetric.MetricType)
	for i := 0; i < metrics.Len(); i++ {
		m := metrics.At(i)
		types[m.Name()] = m.Type()
		switch m.Name() {
		case "requests_completed":
			require.Equal(t, pmetric.MetricTypeSum, m.Type())
			require.Equal(t, pcommon.NewTimestampFromTime(time.Unix(60, 0)), m.Sum().DataPoints().At(0).StartTimestamp())
		case "requests_total_value":
			require.Equal(t, pmetric.MetricTypeSum, m.Type())
			require.True(t, m.Sum().IsMonotonic())
			require.InDelta(t, 42.0, m.Sum().DataPoints().At(0).DoubleValue(), 1e-9)
		}
	}
	require.Equal(t, map[string]pmetric.MetricType{
		"requests_total_value":  pmetric.MetricTypeSum,
		"requests_active_value": pmetric.MetricTypeGauge,
		"queue_depth_value":     pmetric.MetricTypeGauge,
		"cache_hits_value":      pmetric.MetricTypeSum,
		"temperature_value":     pmetric.MetricTypeGauge,
		"traffic_rx":            pmetric.MetricTypeSum,
		"traffic_tx":            pmetric.MetricTypeSum,
		"requests_completed":    pmetric.MetricTypeSum,
		"connections":           pmetric.MetricTypeGauge,
		"requests_size":         pmetric.MetricTypeSummary,
		"requests_duration":     pmetric.MetricTypeHistogram,
	}, types)
}

func TestInvalidMetricTypePattern(t *testing.T) {
	cfg := config.NewConfig()
	require.NoError(t, cfg.LoadConfigData([]byte(`
[[outputs.opentelemetry]]
  [outputs.opentelemetry.metric_types]
    counter = ["["]
`), config.EmptySourcePath))
	require.Len(t, cfg.Outputs, 1)
	require.ErrorContains(t, cfg.Outputs[0].Init(), "counter")
}

func TestOpenTelemetryHTTPProtobuf(t *testing.T) {
	expect := pmetric.NewMetrics()
	{
		rm := expect.ResourceMetrics().AppendEmpty()
		rm.Resource().Attributes().PutStr("host.name", "potato")
		rm.Resource().Attributes().PutStr("attr-key", "attr-val")
		ilm := rm.ScopeMetrics().AppendEmpty()
		ilm.Scope().SetName("My Library Name")
		m := ilm.Metrics().AppendEmpty()
		m.SetName("cpu_temp")
		m.SetEmptyGauge()
		dp := m.Gauge().DataPoints().AppendEmpty()
		dp.Attributes().PutStr("foo", "bar")
		dp.SetTimestamp(pcommon.Timestamp(1622848686000000000))
		dp.SetDoubleValue(87.332)
	}

	var receivedMetrics pmetric.Metrics
	var receivedContentType string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedContentType = r.Header.Get("Content-Type")
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}

		req := pmetricotlp.NewExportRequest()
		err = req.UnmarshalProto(body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}

		receivedMetrics = pmetric.NewMetrics()
		req.Metrics().CopyTo(receivedMetrics)

		resp := pmetricotlp.NewExportResponse()
		respBytes, err := resp.MarshalProto()
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/x-protobuf")
		w.WriteHeader(http.StatusOK)
		_, err = w.Write(respBytes)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
	}))
	defer server.Close()

	metricsConverter, err := influx2otel.NewLineProtocolToOtelMetrics(common.NoopLogger{})
	require.NoError(t, err)

	plugin := &OpenTelemetry{
		ServiceAddress:   server.URL,
		EncodingType:     "protobuf",
		Timeout:          config.Duration(time.Second),
		Attributes:       map[string]string{"attr-key": "attr-val"},
		Compression:      "none",
		metricsConverter: metricsConverter,
		Log:              testutil.Logger{},
	}
	require.NoError(t, plugin.Connect())

	input := metric.New(
		"cpu_temp",
		map[string]string{
			"foo":               "bar",
			"otel.library.name": "My Library Name",
			"host.name":         "potato",
		},
		map[string]any{
			"gauge": 87.332,
		},
		time.Unix(0, 1622848686000000000),
	)

	require.NoError(t, plugin.Write([]telegraf.Metric{input}))

	require.Equal(t, "application/x-protobuf", receivedContentType)

	marshaller := pmetric.JSONMarshaler{}
	expectJSON, err := marshaller.MarshalMetrics(expect)
	require.NoError(t, err)

	gotJSON, err := marshaller.MarshalMetrics(receivedMetrics)
	require.NoError(t, err)

	require.JSONEq(t, string(expectJSON), string(gotJSON))
}

func TestOpenTelemetryHTTPJSON(t *testing.T) {
	expect := pmetric.NewMetrics()
	{
		rm := expect.ResourceMetrics().AppendEmpty()
		rm.Resource().Attributes().PutStr("host.name", "potato")
		rm.Resource().Attributes().PutStr("attr-key", "attr-val")
		ilm := rm.ScopeMetrics().AppendEmpty()
		ilm.Scope().SetName("My Library Name")
		m := ilm.Metrics().AppendEmpty()
		m.SetName("cpu_temp")
		m.SetEmptyGauge()
		dp := m.Gauge().DataPoints().AppendEmpty()
		dp.Attributes().PutStr("foo", "bar")
		dp.SetTimestamp(pcommon.Timestamp(1622848686000000000))
		dp.SetDoubleValue(87.332)
	}

	var receivedMetrics pmetric.Metrics
	var receivedContentType string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedContentType = r.Header.Get("Content-Type")
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}

		req := pmetricotlp.NewExportRequest()
		err = req.UnmarshalJSON(body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}

		receivedMetrics = pmetric.NewMetrics()
		req.Metrics().CopyTo(receivedMetrics)

		resp := pmetricotlp.NewExportResponse()
		respBytes, err := resp.MarshalJSON()
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, err = w.Write(respBytes)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
	}))
	defer server.Close()

	metricsConverter, err := influx2otel.NewLineProtocolToOtelMetrics(common.NoopLogger{})
	require.NoError(t, err)

	plugin := &OpenTelemetry{
		ServiceAddress:   server.URL,
		EncodingType:     "json",
		Timeout:          config.Duration(time.Second),
		Attributes:       map[string]string{"attr-key": "attr-val"},
		Compression:      "none",
		metricsConverter: metricsConverter,
		Log:              testutil.Logger{},
	}
	require.NoError(t, plugin.Connect())

	input := metric.New(
		"cpu_temp",
		map[string]string{
			"foo":               "bar",
			"otel.library.name": "My Library Name",
			"host.name":         "potato",
		},
		map[string]any{
			"gauge": 87.332,
		},
		time.Unix(0, 1622848686000000000),
	)

	require.NoError(t, plugin.Write([]telegraf.Metric{input}))

	require.Equal(t, "application/json", receivedContentType)

	marshaller := pmetric.JSONMarshaler{}
	expectJSON, err := marshaller.MarshalMetrics(expect)
	require.NoError(t, err)

	gotJSON, err := marshaller.MarshalMetrics(receivedMetrics)
	require.NoError(t, err)

	require.JSONEq(t, string(expectJSON), string(gotJSON))
}

func TestConnectInvalidProxy(t *testing.T) {
	tests := []struct {
		name   string
		plugin *OpenTelemetry
	}{
		{
			name: "grpc",
			plugin: &OpenTelemetry{
				ServiceAddress: "localhost:4317",
				UseProxy:       true, ProxyURL: "://invalid",
				Log: testutil.Logger{},
			},
		},
		{
			name: "http",
			plugin: &OpenTelemetry{
				ServiceAddress: "http://localhost:4318",
				HTTPProxyURL:   "://invalid",
				Log:            testutil.Logger{},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.ErrorContains(t, tt.plugin.Connect(), "creating proxy failed:")
		})
	}
}

func TestConnectServiceAddress(t *testing.T) {
	tests := []struct {
		name     string
		address  string
		client   otlpMetricClient
		expected string
	}{
		{name: "grpc host and port", address: "localhost:4317", client: &gRPCClient{}},
		{name: "grpc dns target", address: "dns:///localhost:4317", client: &gRPCClient{}},
		{name: "http uppercase scheme", address: "HTTPS://localhost:4318/v1/metrics", client: &httpClient{}},
		{name: "grpc scheme", address: "GRPC://localhost:4317", client: &gRPCClient{}},
		{name: "unknown scheme", address: "otlp://localhost:4317", expected: `invalid scheme "otlp"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plugin := &OpenTelemetry{ServiceAddress: tt.address, Log: testutil.Logger{}}
			err := plugin.Connect()
			if tt.expected != "" {
				require.ErrorContains(t, err, tt.expected)
				return
			}
			require.NoError(t, err)
			require.IsType(t, tt.client, plugin.otlpMetricClient)
			require.NoError(t, plugin.Close())
		})
	}
}

var _ pmetricotlp.GRPCServer = (*mockOtelService)(nil)

type mockOtelService struct {
	pmetricotlp.UnimplementedGRPCServer
	t          *testing.T
	listener   net.Listener
	grpcServer *grpc.Server
	grpcClient *grpc.ClientConn

	metrics pmetric.Metrics
}

func newMockOtelService(t *testing.T) *mockOtelService {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	grpcServer := grpc.NewServer()

	mockOtelService := &mockOtelService{
		t:          t,
		listener:   listener,
		grpcServer: grpcServer,
	}

	pmetricotlp.RegisterGRPCServer(grpcServer, mockOtelService)
	go func() {
		if err := grpcServer.Serve(listener); err != nil {
			t.Error(err)
		}
	}()

	grpcClient, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	require.True(t, grpcClient.WaitForStateChange(t.Context(), connectivity.Connecting))
	mockOtelService.grpcClient = grpcClient

	return mockOtelService
}

func (m *mockOtelService) Cleanup() {
	require.NoError(m.t, m.grpcClient.Close())
	m.grpcServer.Stop()
}

func (m *mockOtelService) GrpcClient() *grpc.ClientConn {
	return m.grpcClient
}

func (m *mockOtelService) GotMetrics() pmetric.Metrics {
	return m.metrics
}

func (m *mockOtelService) Address() string {
	return m.listener.Addr().String()
}

func (m *mockOtelService) Export(ctx context.Context, request pmetricotlp.ExportRequest) (pmetricotlp.ExportResponse, error) {
	m.metrics = pmetric.NewMetrics()
	request.Metrics().CopyTo(m.metrics)
	ctxMetadata, ok := metadata.FromIncomingContext(ctx)
	require.Equal(m.t, []string{"header1"}, ctxMetadata.Get("test"))
	require.True(m.t, ok)
	return pmetricotlp.NewExportResponse(), nil
}

func TestWriteMetricsExpiry(t *testing.T) {
	now := time.Now()
	newMetric := func(ts time.Time) telegraf.Metric {
		return metric.New("cpu", map[string]string{}, map[string]any{"value": 42.0}, ts)
	}
	old := newMetric(now.Add(-2 * time.Hour))
	fresh := newMetric(now.Add(-time.Minute))
	fresher := newMetric(now.Add(-30 * time.Second))

	tests := []struct {
		name       string
		metrics    []telegraf.Metric
		expiry     time.Duration
		sendErr    error
		failOnCall int
		expectErr  bool
		accept     []int
		reject     []int
		sent       int
	}{
		{
			name:      "old only",
			metrics:   []telegraf.Metric{old},
			expiry:    time.Hour,
			expectErr: true,
			reject:    []int{0},
		},
		{
			name:    "fresh only",
			metrics: []telegraf.Metric{fresh},
			expiry:  time.Hour,
			sent:    1,
		},
		{
			name:      "old, fresh, old",
			metrics:   []telegraf.Metric{old, fresh, old},
			expiry:    time.Hour,
			expectErr: true,
			accept:    []int{1},
			reject:    []int{0, 2},
			sent:      1,
		},
		{
			name:      "old, fresh + sendError",
			metrics:   []telegraf.Metric{old, fresh},
			expiry:    time.Hour,
			sendErr:   errors.New("send failed"),
			expectErr: true,
			reject:    []int{0},
		},
		{
			name:       "fresh, fresher + second send fails",
			metrics:    []telegraf.Metric{fresh, fresher},
			expiry:     time.Hour,
			sendErr:    errors.New("send failed"),
			failOnCall: 2,
			expectErr:  true,
			accept:     []int{0},
			sent:       1,
		},
		{
			name:    "old, fresh + unset expiry",
			metrics: []telegraf.Metric{old, fresh},
			sent:    2,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			converter, err := influx2otel.NewLineProtocolToOtelMetrics(common.NoopLogger{})
			require.NoError(t, err)

			client := &fakeClient{err: tt.sendErr, failOnCall: tt.failOnCall}
			plugin := &OpenTelemetry{
				MetricsExpiry:    config.Duration(tt.expiry),
				metricsConverter: converter,
				otlpMetricClient: client,
				Log:              testutil.Logger{},
			}

			err = plugin.Write(tt.metrics)
			require.Equal(t, tt.sent, client.sent)
			if !tt.expectErr {
				require.NoError(t, err)
				return
			}

			var writeErr *internal.PartialWriteError
			require.ErrorAs(t, err, &writeErr)
			// ElementsMatch treats an empty slice and nil as equal
			require.ElementsMatch(t, tt.accept, writeErr.MetricsAccept)
			require.ElementsMatch(t, tt.reject, writeErr.MetricsReject)
		})
	}
}

type fakeClient struct {
	err        error
	failOnCall int
	calls      int
	sent       int
}

func (*fakeClient) Connect(*clientConfig) error {
	return nil
}

func (f *fakeClient) Export(_ context.Context, request pmetricotlp.ExportRequest) (pmetricotlp.ExportResponse, error) {
	f.calls++
	if f.err != nil && (f.failOnCall == 0 || f.calls == f.failOnCall) {
		return pmetricotlp.NewExportResponse(), f.err
	}
	f.sent += request.Metrics().DataPointCount()
	return pmetricotlp.NewExportResponse(), nil
}

func (*fakeClient) Close() error {
	return nil
}
