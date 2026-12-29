package opentelemetry

import (
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/influxdata/influxdb-observability/common"
	"github.com/influxdata/influxdb-observability/influx2otel"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/ptrace"
	semconv "go.opentelemetry.io/collector/semconv/v1.16.0"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/config"
	"github.com/influxdata/telegraf/internal"
	"github.com/influxdata/telegraf/metric"
	"github.com/influxdata/telegraf/models"
	"github.com/influxdata/telegraf/testutil"
)

type metricWithFields struct {
	telegraf.Metric
	fields map[string]any
}

func (m metricWithFields) Fields() map[string]any {
	return m.fields
}

func TestSpansToTracesRejectsInvalidFields(t *testing.T) {
	tests := []struct {
		name   string
		time   time.Time
		tags   map[string]string
		fields map[string]any
		want   string
	}{
		{
			name: "missing trace ID",
			tags: map[string]string{"span_id": "0011223344556677"},
			want: "without trace_id",
		},
		{
			name: "short trace ID",
			tags: map[string]string{"trace_id": "012345", "span_id": "0011223344556677"},
			want: "invalid trace_id",
		},
		{
			name: "non-hex span ID",
			tags: map[string]string{"trace_id": "0123456789abcdeffedcba9876543210", "span_id": "not-a-span"},
			want: "invalid span_id",
		},
		{
			name: "zero trace ID",
			tags: map[string]string{"trace_id": "00000000000000000000000000000000", "span_id": "0011223344556677"},
			want: "trace_id must not be zero",
		},
		{
			name: "zero span ID",
			tags: map[string]string{"trace_id": "0123456789abcdeffedcba9876543210", "span_id": "0000000000000000"},
			want: "span_id must not be zero",
		},
		{
			name: "missing span ID",
			tags: map[string]string{"trace_id": "0123456789abcdeffedcba9876543210"},
			want: "without span_id",
		},
		{
			name: "zero start timestamp",
			time: time.Time{},
			want: "no start timestamp",
		},
		{
			name:   "invalid parent ID",
			fields: map[string]any{"parent_span_id": "invalid"},
			want:   "invalid parent_span_id",
		},
		{
			name:   "invalid attributes JSON",
			fields: map[string]any{"attributes": "{not-json}"},
			want:   "decoding span attributes",
		},
		{
			name:   "attributes not an object",
			fields: map[string]any{"attributes": "[\"a\"]"},
			want:   "decoding span attributes",
		},
		{
			name:   "attributes wrong type",
			fields: map[string]any{"attributes": map[string]any{"key": "value"}},
			want:   "attributes has type",
		},
		{
			name:   "end timestamp float",
			fields: map[string]any{"end_time_unix_nano": 123.0},
			want:   "unsupported type float64",
		},
		{
			name:   "end timestamp wrong integer type",
			fields: map[string]any{"end_time_unix_nano": time.Duration(123)},
			want:   "unsupported type time.Duration",
		},
		{
			name:   "end timestamp overflow",
			fields: map[string]any{"end_time_unix_nano": uint64(^uint64(0))},
			want:   "overflows int64",
		},
		{
			name:   "negative drop count",
			fields: map[string]any{"dropped_attributes_count": int64(-1)},
			want:   "must not be negative",
		},
		{
			name:   "drop count overflow",
			fields: map[string]any{"dropped_events_count": uint64(1) << 32},
			want:   "overflows uint32",
		},
		{
			name:   "unknown span kind",
			fields: map[string]any{"span.kind": "SPAN_KIND_SERVER"},
			want:   "unknown span.kind",
		},
		{
			name:   "invalid status description type",
			fields: map[string]any{semconv.OtelStatusDescription: 42},
			want:   "expected string",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tags := maps.Clone(tt.tags)
			if tags == nil {
				tags = map[string]string{"trace_id": "0123456789abcdeffedcba9876543210", "span_id": "0011223344556677"}
			}
			fields := maps.Clone(tt.fields)
			if fields == nil {
				fields = map[string]any{"span.name": "checkout"}
			}
			ts := tt.time
			if ts.IsZero() && tt.name != "zero start timestamp" {
				ts = time.Unix(1710000000, 123)
			}
			var m telegraf.Metric = metric.New("spans", tags, fields, ts, telegraf.Untyped)
			m = metricWithFields{Metric: m, fields: fields}
			traces, err := spansToTraces([]telegraf.Metric{m})
			require.ErrorContains(t, err, tt.want)
			require.Equal(t, 0, traces.SpanCount())
		})
	}
}

func TestSpanEndTimestampIsOptional(t *testing.T) {
	m := metric.New(common.MeasurementSpans,
		map[string]string{"trace_id": "0123456789abcdeffedcba9876543210", "span_id": "0011223344556677"},
		map[string]any{}, time.Unix(1710000000, 123), telegraf.Untyped)
	traces, err := spansToTraces([]telegraf.Metric{m})
	require.NoError(t, err)
	require.Equal(t, 1, traces.SpanCount())
	span := traces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0)
	require.Zero(t, span.EndTimestamp())
	require.Equal(t, ptrace.SpanKindUnspecified, span.Kind())
	require.Equal(t, ptrace.StatusCodeUnset, span.Status().Code())
	require.True(t, span.ParentSpanID().IsEmpty())
	require.Zero(t, span.Attributes().Len())
}

func TestWriteReturnsMetricAndTraceErrors(t *testing.T) {
	converter, err := influx2otel.NewLineProtocolToOtelMetrics(common.NoopLogger{})
	require.NoError(t, err)
	metricError := errors.New("metric export failed")
	traceError := errors.New("trace export failed")
	client := &fakeClient{err: metricError, traceErr: traceError}
	o := &OpenTelemetry{metricsConverter: converter, otlpClient: client, Log: testutil.Logger{}}
	err = o.Write([]telegraf.Metric{
		metric.New("spans", map[string]string{"trace_id": "0123456789abcdeffedcba9876543210", "span_id": "0011223344556677"}, nil, time.Unix(1710000000, 0), telegraf.Untyped),
		metric.New("cpu", nil, map[string]any{"usage": 42.5}, time.Unix(1710000000, 0), telegraf.Gauge),
	})
	require.Equal(t, 1, client.calls)
	require.Equal(t, 1, client.traceCalls)
	require.ErrorIs(t, err, metricError)
	require.ErrorIs(t, err, traceError)
	require.NoError(t, o.Close())
}

func TestWriteTraceFailureAcknowledgesMetrics(t *testing.T) {
	converter, err := influx2otel.NewLineProtocolToOtelMetrics(common.NoopLogger{})
	require.NoError(t, err)
	client := &fakeClient{traceErr: errors.New("trace export failed")}
	o := &OpenTelemetry{metricsConverter: converter, otlpClient: client, Log: testutil.Logger{}}

	err = o.Write([]telegraf.Metric{
		metric.New("spans", map[string]string{"trace_id": "0123456789abcdeffedcba9876543210", "span_id": "0011223344556677"}, nil, time.Unix(1710000000, 0), telegraf.Untyped),
		metric.New("cpu", nil, map[string]any{"usage": 42.5}, time.Unix(1710000000, 0), telegraf.Gauge),
	})
	var writeErr *internal.PartialWriteError
	require.ErrorAs(t, err, &writeErr)
	require.Equal(t, []int{1}, writeErr.MetricsAccept, "delivered metrics must not be retried")
	require.Empty(t, writeErr.MetricsReject)
	require.Equal(t, 1, client.sent)
	require.Zero(t, client.traceSent)
}

func TestWriteMetricFailureAcknowledgesTraces(t *testing.T) {
	converter, err := influx2otel.NewLineProtocolToOtelMetrics(common.NoopLogger{})
	require.NoError(t, err)
	client := &fakeClient{err: errors.New("metric export failed")}
	o := &OpenTelemetry{metricsConverter: converter, otlpClient: client, Log: testutil.Logger{}}

	err = o.Write([]telegraf.Metric{
		metric.New("spans", map[string]string{"trace_id": "0123456789abcdeffedcba9876543210", "span_id": "0011223344556677"}, nil, time.Unix(1710000000, 0), telegraf.Untyped),
		metric.New("cpu", nil, map[string]any{"usage": 42.5}, time.Unix(1710000000, 0), telegraf.Gauge),
	})
	var writeErr *internal.PartialWriteError
	require.ErrorAs(t, err, &writeErr)
	require.Equal(t, []int{0}, writeErr.MetricsAccept, "delivered traces must not be retried")
	require.Empty(t, writeErr.MetricsReject)
	require.Zero(t, client.sent)
	require.Equal(t, 1, client.traceSent)
}

func TestWriteRejectsOnlyMalformedSpan(t *testing.T) {
	tests := []struct {
		name    string
		tags    map[string]string
		errText string
	}{
		{
			name:    "malformed trace ID",
			tags:    map[string]string{"trace_id": "bad", "span_id": "0011223344556677"},
			errText: "invalid trace_id",
		},
		{
			name:    "missing trace ID",
			tags:    map[string]string{"span_id": "0011223344556677"},
			errText: "without trace_id",
		},
		{
			name:    "missing span ID",
			tags:    map[string]string{"trace_id": "0123456789abcdeffedcba9876543210"},
			errText: "without span_id",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			converter, err := influx2otel.NewLineProtocolToOtelMetrics(common.NoopLogger{})
			require.NoError(t, err)
			client := &fakeClient{}
			o := &OpenTelemetry{metricsConverter: converter, otlpClient: client, Log: testutil.Logger{}}

			err = o.Write([]telegraf.Metric{
				metric.New("spans", map[string]string{"trace_id": "0123456789abcdeffedcba9876543210", "span_id": "0011223344556677"}, nil, time.Unix(1710000000, 0), telegraf.Untyped),
				metric.New("spans", tt.tags, nil, time.Unix(1710000000, 0), telegraf.Untyped),
				metric.New("cpu", nil, map[string]any{"usage": 42.5}, time.Unix(1710000000, 0), telegraf.Gauge),
			})
			var writeErr *internal.PartialWriteError
			require.ErrorAs(t, err, &writeErr)
			require.ErrorContains(t, err, tt.errText)
			require.Equal(t, []int{0, 2}, writeErr.MetricsAccept)
			require.Equal(t, []int{1}, writeErr.MetricsReject)
			require.Len(t, writeErr.MetricsRejectErrors, 1)
			require.Equal(t, 1, client.sent)
			require.Equal(t, 1, client.traceSent)
		})
	}
}

func TestWriteRejectsMetricConversionFailure(t *testing.T) {
	converter, err := influx2otel.NewLineProtocolToOtelMetrics(common.NoopLogger{})
	require.NoError(t, err)
	client := &fakeClient{traceErr: errors.New("trace export failed")}
	o := &OpenTelemetry{metricsConverter: converter, otlpClient: client, Log: testutil.Logger{}}

	err = o.Write([]telegraf.Metric{
		metric.New("latency", nil, map[string]any{"count": "invalid", "sum": 1.0}, time.Unix(1710000000, 0), telegraf.Histogram),
		metric.New("cpu", nil, map[string]any{"usage": 42.5}, time.Unix(1710000000, 0), telegraf.Gauge),
		metric.New("spans", map[string]string{"trace_id": "0123456789abcdeffedcba9876543210", "span_id": "0011223344556677"}, nil, time.Unix(1710000000, 0), telegraf.Untyped),
	})
	var writeErr *internal.PartialWriteError
	require.ErrorAs(t, err, &writeErr)
	require.Equal(t, []int{1}, writeErr.MetricsAccept, "only the exported CPU metric is acknowledged")
	require.Equal(t, []int{0}, writeErr.MetricsReject)
	require.Len(t, writeErr.MetricsRejectErrors, 1)
	require.Zero(t, client.traceSent)
}

func TestWriteTraceFailurePreservesOnlyTraceInBuffer(t *testing.T) {
	var metricCalls, traceCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/metrics":
			metricCalls.Add(1)
		case "/v1/traces":
			traceCalls.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)

	plugin := &OpenTelemetry{ServiceAddress: server.URL + "/v1/metrics", Log: testutil.Logger{}}
	model, err := models.NewRunningOutput(
		plugin,
		&models.OutputConfig{Name: "opentelemetry", ID: t.Name()},
		2,
		3,
	)
	require.NoError(t, err)
	require.NoError(t, model.Init())
	t.Cleanup(model.Close)

	model.AddMetric(metric.New("spans", map[string]string{"trace_id": "0123456789abcdeffedcba9876543210", "span_id": "0011223344556677"}, map[string]any{"span.name": "checkout"}, time.Unix(1710000000, 0), telegraf.Untyped))
	model.AddMetric(metric.New("cpu", nil, map[string]any{"usage": 42.5}, time.Unix(1710000000, 0), telegraf.Gauge))

	for range 2 {
		err := model.WriteBatch()
		require.ErrorContains(t, err, "Service Unavailable")
		require.Equal(t, 1, model.BufferLength())
		require.Equal(t, int32(1), metricCalls.Load(), "the already-exported metric must not be sent again")
	}
	require.Equal(t, int32(2), traceCalls.Load())
}

func TestWriteOrdinarySpansMeasurement(t *testing.T) {
	converter, err := influx2otel.NewLineProtocolToOtelMetrics(common.NoopLogger{})
	require.NoError(t, err)
	client := &fakeClient{}
	o := &OpenTelemetry{metricsConverter: converter, otlpClient: client, Log: testutil.Logger{}}
	m := metric.New("spans", nil, map[string]any{"value": 1.0}, time.Now(), telegraf.Gauge)
	require.NoError(t, o.Write([]telegraf.Metric{m}))
	require.Equal(t, 1, client.calls)
	require.Equal(t, 1, client.sent)
	require.Zero(t, client.traceCalls)
	require.NoError(t, o.Close())
}

func TestWriteSpanExpiry(t *testing.T) {
	converter, err := influx2otel.NewLineProtocolToOtelMetrics(common.NoopLogger{})
	require.NoError(t, err)
	client := &fakeClient{}
	o := &OpenTelemetry{
		metricsConverter: converter,
		otlpClient:       client,
		MetricsExpiry:    config.Duration(time.Hour),
		Log:              testutil.Logger{},
	}
	err = o.Write([]telegraf.Metric{metric.New("spans",
		map[string]string{"trace_id": "0123456789abcdeffedcba9876543210", "span_id": "0011223344556677"},
		nil, time.Now().Add(-2*time.Hour), telegraf.Untyped)})
	require.ErrorContains(t, err, "dropped 1 metrics")
	require.Zero(t, client.calls)
	require.Zero(t, client.traceCalls)
	require.NoError(t, o.Close())
}
