package opentelemetry

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"

	"github.com/influxdata/influxdb-observability/common"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"
	semconv "go.opentelemetry.io/collector/semconv/v1.16.0"

	"github.com/influxdata/telegraf"
)

// isFlattenedSpan identifies native traces without intercepting ordinary
// measurements that happen to use the same measurement name.
func isFlattenedSpan(m telegraf.Metric) bool {
	if m.Name() != common.MeasurementSpans {
		return false
	}
	_, hasTraceID := m.GetTag(common.AttributeTraceID)
	_, hasSpanID := m.GetTag(common.AttributeSpanID)
	return hasTraceID || hasSpanID
}

// spansToTraces converts the flattened schema produced by the OpenTelemetry
// input. Events/logs and links have their own measurements and are left to the
// existing metric converter because they cannot be reliably associated here.
func spansToTraces(metrics []telegraf.Metric) (ptrace.Traces, error) {
	traces := ptrace.NewTraces()
	for _, m := range metrics {
		if m.Name() != common.MeasurementSpans {
			continue
		}

		resource, span, err := spanFromMetric(m)
		if err != nil {
			return ptrace.NewTraces(), err
		}
		resourceSpans := traces.ResourceSpans().AppendEmpty()
		resource.CopyTo(resourceSpans.Resource())
		span.CopyTo(resourceSpans.ScopeSpans().AppendEmpty().Spans().AppendEmpty())
	}
	return traces, nil
}

func spanFromMetric(m telegraf.Metric) (pcommon.Resource, ptrace.Span, error) {
	resource := pcommon.NewResource()
	span := ptrace.NewSpan()

	traceIDString, found := m.GetTag(common.AttributeTraceID)
	if !found || traceIDString == "" {
		return resource, span, errors.New("converting spans metric without trace_id")
	}
	var traceID pcommon.TraceID
	if err := decodeSpanID(traceID[:], traceIDString); err != nil {
		return resource, span, fmt.Errorf("invalid trace_id %q: %w", traceIDString, err)
	}
	if traceID.IsEmpty() {
		return resource, span, errors.New("trace_id must not be zero")
	}

	spanIDString, found := m.GetTag(common.AttributeSpanID)
	if !found || spanIDString == "" {
		return resource, span, errors.New("converting spans metric without span_id")
	}
	var spanID pcommon.SpanID
	if err := decodeSpanID(spanID[:], spanIDString); err != nil {
		return resource, span, fmt.Errorf("invalid span_id %q: %w", spanIDString, err)
	}
	if spanID.IsEmpty() {
		return resource, span, errors.New("span_id must not be zero")
	}
	if m.Time().IsZero() {
		return resource, span, errors.New("spans metric has no start timestamp")
	}

	span.SetTraceID(traceID)
	span.SetSpanID(spanID)
	span.SetStartTimestamp(pcommon.Timestamp(m.Time().UnixNano()))
	for _, tag := range m.TagList() {
		switch tag.Key {
		case common.AttributeTraceID, common.AttributeSpanID:
		default:
			resource.Attributes().PutStr(tag.Key, tag.Value)
		}
	}

	fields := m.Fields()
	if value, found := fields[common.AttributeParentSpanID]; found {
		text, ok := value.(string)
		if !ok {
			return resource, span, fmt.Errorf("parent_span_id has type %T, expected string", value)
		}
		var parentID pcommon.SpanID
		if err := decodeSpanID(parentID[:], text); err != nil {
			return resource, span, fmt.Errorf("invalid parent_span_id %q: %w", text, err)
		}
		if parentID.IsEmpty() {
			return resource, span, errors.New("parent_span_id must not be zero")
		}
		span.SetParentSpanID(parentID)
	}

	for _, field := range []struct {
		name string
		set  func(string)
	}{
		{common.AttributeSpanName, span.SetName},
		{common.AttributeTraceState, span.TraceState().FromRaw},
		{semconv.OtelStatusDescription, span.Status().SetMessage},
	} {
		if value, err := spanStringField(fields, field.name); err != nil {
			return resource, span, err
		} else if value != "" {
			field.set(value)
		}
	}

	if value, err := spanStringField(fields, common.AttributeSpanKind); err != nil {
		return resource, span, err
	} else if value != "" {
		switch value {
		case ptrace.SpanKindUnspecified.String():
			span.SetKind(ptrace.SpanKindUnspecified)
		case ptrace.SpanKindInternal.String():
			span.SetKind(ptrace.SpanKindInternal)
		case ptrace.SpanKindServer.String():
			span.SetKind(ptrace.SpanKindServer)
		case ptrace.SpanKindClient.String():
			span.SetKind(ptrace.SpanKindClient)
		case ptrace.SpanKindProducer.String():
			span.SetKind(ptrace.SpanKindProducer)
		case ptrace.SpanKindConsumer.String():
			span.SetKind(ptrace.SpanKindConsumer)
		default:
			return resource, span, fmt.Errorf("unknown span.kind %q", value)
		}
	}

	if value, err := spanStringField(fields, semconv.OtelStatusCode); err != nil {
		return resource, span, err
	} else if value != "" {
		switch value {
		case ptrace.StatusCodeUnset.String():
			span.Status().SetCode(ptrace.StatusCodeUnset)
		case ptrace.StatusCodeOk.String():
			span.Status().SetCode(ptrace.StatusCodeOk)
		case ptrace.StatusCodeError.String():
			span.Status().SetCode(ptrace.StatusCodeError)
		default:
			return resource, span, fmt.Errorf("unknown %s %q", semconv.OtelStatusCode, value)
		}
	}

	if value, found := fields[common.AttributeAttributes]; found {
		text, ok := value.(string)
		if !ok {
			return resource, span, fmt.Errorf("attributes has type %T, expected a JSON string", value)
		}
		attributes := make(map[string]any)
		if err := json.Unmarshal([]byte(text), &attributes); err != nil {
			return resource, span, fmt.Errorf("decoding span attributes: %w", err)
		}
		if attributes == nil {
			return resource, span, errors.New("decoding span attributes: expected a JSON object")
		}
		if err := span.Attributes().FromRaw(attributes); err != nil {
			return resource, span, fmt.Errorf("converting span attributes: %w", err)
		}
	}

	if value, found := fields[common.AttributeEndTimeUnixNano]; found {
		timestamp, err := spanTimestamp(value)
		if err != nil {
			return resource, span, fmt.Errorf("invalid end_time_unix_nano: %w", err)
		}
		span.SetEndTimestamp(pcommon.Timestamp(timestamp))
	}
	for field, set := range map[string]func(uint32){
		common.AttributeDroppedAttributesCount: span.SetDroppedAttributesCount,
		common.AttributeDroppedEventsCount:     span.SetDroppedEventsCount,
		common.AttributeDroppedLinksCount:      span.SetDroppedLinksCount,
	} {
		value, err := spanCount(fields, field)
		if err != nil {
			return resource, span, err
		}
		set(value)
	}
	return resource, span, nil
}

func decodeSpanID(dst []byte, value string) error {
	if len(value) != len(dst)*2 {
		return fmt.Errorf("expected %d hexadecimal characters, got %d", len(dst)*2, len(value))
	}
	if _, err := hex.Decode(dst, []byte(value)); err != nil {
		return err
	}
	return nil
}

func spanStringField(fields map[string]any, name string) (string, error) {
	value, found := fields[name]
	if !found {
		return "", nil
	}
	text, ok := value.(string)
	if !ok {
		return "", fmt.Errorf("%s has type %T, expected string", name, value)
	}
	return text, nil
}

func spanTimestamp(value any) (int64, error) {
	switch value := value.(type) {
	case int64:
		return value, nil
	case uint64:
		if value > math.MaxInt64 {
			return 0, fmt.Errorf("value %d overflows int64", value)
		}
		return int64(value), nil
	default:
		return 0, fmt.Errorf("unsupported type %T, expected int64 or uint64", value)
	}
}

func spanCount(fields map[string]any, name string) (uint32, error) {
	value, found := fields[name]
	if !found {
		return 0, nil
	}
	var count uint64
	switch value := value.(type) {
	case int64:
		if value < 0 {
			return 0, fmt.Errorf("%s must not be negative", name)
		}
		count = uint64(value)
	case uint64:
		count = value
	default:
		return 0, fmt.Errorf("%s has type %T, expected int64 or uint64", name, value)
	}
	if count > math.MaxUint32 {
		return 0, fmt.Errorf("%s value %d overflows uint32", name, count)
	}
	return uint32(count), nil
}
