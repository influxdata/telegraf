package opentelemetry_test

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/influxdata/influxdb-observability/otel2influx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric/pmetricotlp"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/config"
	"github.com/influxdata/telegraf/metric"
	input "github.com/influxdata/telegraf/plugins/inputs/opentelemetry"
	output "github.com/influxdata/telegraf/plugins/outputs/opentelemetry"
	"github.com/influxdata/telegraf/testutil"
)

func TestSpanFieldRoundTrip(t *testing.T) {
	measurements := receiveFlattenedSpan(t)
	require.Len(t, measurements, 1)
	for _, field := range measurements[0].FieldList() {
		require.NotContains(t, field.Key, "_telegraf.opentelemetry")
	}
	ordinary := metric.New("cpu", nil, map[string]any{"usage": 42.5}, measurements[0].Time(), telegraf.Gauge)
	measurements = append(measurements, ordinary)

	transports := []struct {
		name   string
		http   bool
		suffix string
		query  string
	}{
		{name: "grpc"},
		{name: "http", http: true},
		{name: "http trailing slash", http: true, suffix: "/"},
		{name: "http query", http: true, suffix: "?tenant=a", query: "?tenant=a"},
	}
	for _, transport := range transports {
		t.Run(transport.name, func(t *testing.T) {
			var address string
			var collector *roundTripCollector
			if transport.http {
				collector, address = newHTTPRoundTripCollector(t)
				address += transport.suffix
			} else {
				collector, address = newGRPCRoundTripCollector(t)
			}

			plugin := &output.OpenTelemetry{
				ServiceAddress: address,
				EncodingType:   "protobuf",
				Compression:    "gzip",
				Headers:        map[string]string{"x-test-header": "forwarded"},
				Attributes:     map[string]string{"deployment.environment": "test"},
				Token:          config.NewSecret([]byte("test-token")),
				Log:            testutil.Logger{},
			}
			require.NoError(t, plugin.Connect())
			t.Cleanup(func() { require.NoError(t, plugin.Close()) })
			require.NoError(t, plugin.Write(measurements))

			metricRequests, traceRequests := collector.requests()
			require.Len(t, metricRequests, 1)
			assert.Equal(t, 1, metricRequests[0].Metrics().DataPointCount())
			rm := metricRequests[0].Metrics().ResourceMetrics().At(0)
			requireAttribute(t, rm.Resource().Attributes(), "deployment.environment", "test")
			assert.Equal(t, "cpu_usage", rm.ScopeMetrics().At(0).Metrics().At(0).Name())
			assert.InEpsilon(t, 42.5, rm.ScopeMetrics().At(0).Metrics().At(0).Gauge().DataPoints().At(0).DoubleValue(), 1e-9)

			require.Len(t, traceRequests, 1)
			assert.Equal(t, 1, traceRequests[0].Traces().SpanCount())
			tr := traceRequests[0].Traces().ResourceSpans().At(0)
			requireAttribute(t, tr.Resource().Attributes(), "service.name", "checkout")
			requireAttribute(t, tr.Resource().Attributes(), "deployment.environment", "test")
			span := tr.ScopeSpans().At(0).Spans().At(0)
			assert.Equal(t, "0123456789abcdeffedcba9876543210", span.TraceID().String())
			assert.Equal(t, "0011223344556677", span.SpanID().String())
			assert.Equal(t, "8899aabbccddeeff", span.ParentSpanID().String())
			assert.Equal(t, "checkout-order", span.Name())
			assert.Equal(t, ptrace.SpanKindServer, span.Kind())
			assert.Equal(t, int64(1710000000123456789), int64(span.StartTimestamp()))
			assert.Equal(t, int64(1710000001123456789), int64(span.EndTimestamp()))
			assert.Equal(t, "vendor=state", span.TraceState().AsRaw())
			assert.Equal(t, ptrace.StatusCodeError, span.Status().Code())
			assert.Equal(t, "order failed", span.Status().Message())
			assert.Equal(t, uint32(3), span.DroppedAttributesCount())
			assert.Equal(t, uint32(4), span.DroppedEventsCount())
			assert.Equal(t, uint32(5), span.DroppedLinksCount())
			assert.Equal(t, map[string]any{
				"http.method": "GET",
				"success":     true,
				"nested":      map[string]any{"latency": 12.5},
			}, span.Attributes().AsRaw())
			if transport.http {
				require.Equal(t, []string{
					"/v1/metrics" + transport.suffix,
					"/v1/traces" + transport.query,
				}, collector.requestURIs())
			}
		})
	}
}

func receiveFlattenedSpan(t *testing.T) []telegraf.Metric {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	address := listener.Addr().String()
	require.NoError(t, listener.Close())

	plugin := &input.OpenTelemetry{
		ServiceAddress: "grpc://" + address,
		SpanDimensions: otel2influx.DefaultOtelTracesToLineProtocolConfig().SpanDimensions,
		Log:            testutil.Logger{},
	}
	require.NoError(t, plugin.Init())
	var acc testutil.Accumulator
	require.NoError(t, plugin.Start(&acc))
	t.Cleanup(plugin.Stop)

	conn, err := grpc.NewClient(address, grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })
	traces := ptrace.NewTraces()
	resource := traces.ResourceSpans().AppendEmpty()
	resource.Resource().Attributes().PutStr("service.name", "checkout")
	span := resource.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	span.SetTraceID(pcommon.TraceID{0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef, 0xfe, 0xdc, 0xba, 0x98, 0x76, 0x54, 0x32, 0x10})
	span.SetSpanID(pcommon.SpanID{0x00, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77})
	span.SetParentSpanID(pcommon.SpanID{0x88, 0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff})
	span.SetName("checkout-order")
	span.SetKind(ptrace.SpanKindServer)
	span.SetStartTimestamp(pcommon.Timestamp(1710000000123456789))
	span.SetEndTimestamp(pcommon.Timestamp(1710000001123456789))
	span.TraceState().FromRaw("vendor=state")
	span.Status().SetCode(ptrace.StatusCodeError)
	span.Status().SetMessage("order failed")
	span.SetDroppedAttributesCount(3)
	span.SetDroppedEventsCount(4)
	span.SetDroppedLinksCount(5)
	span.Attributes().PutStr("http.method", "GET")
	span.Attributes().PutBool("success", true)
	span.Attributes().PutEmptyMap("nested").PutDouble("latency", 12.5)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	request := ptraceotlp.NewExportRequestFromTraces(traces)
	_, err = ptraceotlp.NewGRPCClient(conn).Export(ctx, request, grpc.WaitForReady(true))
	require.NoError(t, err)
	require.Empty(t, acc.Errors)
	require.EqualValues(t, 1, acc.NMetrics())
	return acc.GetTelegrafMetrics()
}

func requireAttribute(t *testing.T, attrs pcommon.Map, key, want string) {
	value, found := attrs.Get(key)
	require.True(t, found)
	require.Equal(t, want, value.Str())
}

type roundTripCollector struct {
	mu         sync.Mutex
	metricData []pmetricotlp.ExportRequest
	traceData  []ptraceotlp.ExportRequest
	httpPaths  []string
	httpServer *httptest.Server
}

type roundTripMetricService struct {
	pmetricotlp.UnimplementedGRPCServer
	*roundTripCollector
}

func (s *roundTripMetricService) Export(ctx context.Context, request pmetricotlp.ExportRequest) (pmetricotlp.ExportResponse, error) {
	if err := checkGRPCHeaders(ctx); err != nil {
		return pmetricotlp.NewExportResponse(), err
	}
	s.mu.Lock()
	s.metricData = append(s.metricData, request)
	s.mu.Unlock()
	return pmetricotlp.NewExportResponse(), nil
}

type roundTripTraceService struct {
	ptraceotlp.UnimplementedGRPCServer
	*roundTripCollector
}

func (s *roundTripTraceService) Export(ctx context.Context, request ptraceotlp.ExportRequest) (ptraceotlp.ExportResponse, error) {
	if err := checkGRPCHeaders(ctx); err != nil {
		return ptraceotlp.NewExportResponse(), err
	}
	s.mu.Lock()
	s.traceData = append(s.traceData, request)
	s.mu.Unlock()
	return ptraceotlp.NewExportResponse(), nil
}

func checkGRPCHeaders(ctx context.Context) error {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return errors.New("missing request metadata")
	}
	if got := md.Get("authorization"); len(got) != 1 || got[0] != "Bearer test-token" {
		return fmt.Errorf("unexpected authorization metadata: %v", got)
	}
	if got := md.Get("x-test-header"); len(got) != 1 || got[0] != "forwarded" {
		return fmt.Errorf("unexpected test metadata: %v", got)
	}
	return nil
}

func (c *roundTripCollector) requests() ([]pmetricotlp.ExportRequest, []ptraceotlp.ExportRequest) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]pmetricotlp.ExportRequest(nil), c.metricData...), append([]ptraceotlp.ExportRequest(nil), c.traceData...)
}

func (c *roundTripCollector) requestURIs() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.httpPaths...)
}

func newGRPCRoundTripCollector(t *testing.T) (*roundTripCollector, string) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	collector := &roundTripCollector{}
	server := grpc.NewServer()
	pmetricotlp.RegisterGRPCServer(server, &roundTripMetricService{roundTripCollector: collector})
	ptraceotlp.RegisterGRPCServer(server, &roundTripTraceService{roundTripCollector: collector})
	go func() {
		if err := server.Serve(listener); err != nil {
			t.Error(err)
		}
	}()
	t.Cleanup(server.Stop)
	return collector, listener.Addr().String()
}

func newHTTPRoundTripCollector(t *testing.T) (*roundTripCollector, string) {
	collector := &roundTripCollector{}
	collector.httpServer = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer test-token", r.Header.Get("Authorization"))
		assert.Equal(t, "forwarded", r.Header.Get("X-Test-Header"))
		assert.Equal(t, "application/x-protobuf", r.Header.Get("Content-Type"))
		collector.mu.Lock()
		collector.httpPaths = append(collector.httpPaths, r.URL.RequestURI())
		collector.mu.Unlock()
		body := io.Reader(r.Body)
		if r.Header.Get("Content-Encoding") == "gzip" {
			reader, err := gzip.NewReader(body)
			if err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			defer reader.Close()
			body = reader
		}
		data, err := io.ReadAll(body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var response []byte
		switch r.Method + " " + strings.TrimSuffix(r.URL.Path, "/") {
		case "POST /v1/metrics":
			request := pmetricotlp.NewExportRequest()
			if err := request.UnmarshalProto(data); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			collector.mu.Lock()
			collector.metricData = append(collector.metricData, request)
			collector.mu.Unlock()
			response, err = pmetricotlp.NewExportResponse().MarshalProto()
		case "POST /v1/traces":
			request := ptraceotlp.NewExportRequest()
			if err := request.UnmarshalProto(data); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			collector.mu.Lock()
			collector.traceData = append(collector.traceData, request)
			collector.mu.Unlock()
			response, err = ptraceotlp.NewExportResponse().MarshalProto()
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/x-protobuf")
		if _, err := w.Write(response); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(collector.httpServer.Close)
	return collector, collector.httpServer.URL + "/v1/metrics"
}

func TestIndependentMetricAndTraceTimeouts(t *testing.T) {
	var metricCalls, traceCalls, receivedSpans atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/metrics":
			metricCalls.Add(1)
			time.Sleep(70 * time.Millisecond)
			http.Error(w, "metrics delayed", http.StatusServiceUnavailable)
		case "/v1/traces":
			traceCalls.Add(1)
			data, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			request := ptraceotlp.NewExportRequest()
			if err := request.UnmarshalProto(data); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			receivedSpans.Add(int32(request.Traces().SpanCount()))
			w.Header().Set("Content-Type", "application/x-protobuf")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)

	plugin := &output.OpenTelemetry{
		ServiceAddress: server.URL + "/v1/metrics",
		EncodingType:   "protobuf",
		Compression:    "none",
		Timeout:        config.Duration(40 * time.Millisecond),
		Log:            testutil.Logger{},
	}
	require.NoError(t, plugin.Connect())
	t.Cleanup(func() { require.NoError(t, plugin.Close()) })

	measurements := receiveFlattenedSpan(t)
	measurements = append(measurements, metric.New(
		"cpu_usage",
		map[string]string{"host": "local"},
		map[string]any{"usage": 42.5},
		measurements[0].Time(),
		telegraf.Untyped,
	))
	start := time.Now()
	err := plugin.Write(measurements)
	require.ErrorContains(t, err, "context deadline exceeded")
	require.Contains(t, err.Error(), "/v1/metrics")
	require.NotContains(t, err.Error(), "/v1/traces")
	require.Equal(t, int32(1), metricCalls.Load())
	require.Equal(t, int32(1), traceCalls.Load())
	require.Equal(t, int32(1), receivedSpans.Load())
	require.Less(t, time.Since(start), 200*time.Millisecond)
}
