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
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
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
		otlpClient: &gRPCClient{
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
		client   otlpClient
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
			require.IsType(t, tt.client, plugin.otlpClient)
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
				otlpClient:       client,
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
	traceErr   error
	failOnCall int
	calls      int
	traceCalls int
	sent       int
	traceSent  int
}

func (*fakeClient) Connect(*clientConfig) error {
	return nil
}

func (f *fakeClient) ExportMetrics(_ context.Context, request pmetricotlp.ExportRequest) (pmetricotlp.ExportResponse, error) {
	f.calls++
	if f.err != nil && (f.failOnCall == 0 || f.calls == f.failOnCall) {
		return pmetricotlp.NewExportResponse(), f.err
	}
	f.sent += request.Metrics().DataPointCount()
	return pmetricotlp.NewExportResponse(), nil
}

func (f *fakeClient) ExportTraces(_ context.Context, request ptraceotlp.ExportRequest) (ptraceotlp.ExportResponse, error) {
	f.traceCalls++
	if f.traceErr != nil {
		return ptraceotlp.NewExportResponse(), f.traceErr
	}
	f.traceSent += request.Traces().SpanCount()
	return ptraceotlp.NewExportResponse(), nil
}

func (*fakeClient) Close() error {
	return nil
}

func TestTraceServiceAddress(t *testing.T) {
	tests := []struct {
		name    string
		address string
		want    string
	}{
		{name: "default", address: "http://localhost/v1/metrics", want: "http://localhost/v1/traces"},
		{name: "trailing slash and query", address: "http://localhost/v1/metrics/?tenant=a", want: "http://localhost/v1/traces?tenant=a"},
		{name: "encoded path", address: "http://localhost/v1/metrics%2F?tenant=a", want: "http://localhost/v1/traces?tenant=a"},
		{name: "custom remains exact", address: "http://localhost/custom?tenant=a", want: "http://localhost/custom?tenant=a"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := traceServiceAddress(tt.address)
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
	_, err := traceServiceAddress("http://localhost/v1/metrics%invalid")
	require.Error(t, err)
}
