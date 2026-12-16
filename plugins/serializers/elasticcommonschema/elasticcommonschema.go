package elasticcommonschema

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/plugins/serializers"
)

// defaultECSVersion is the ECS schema version stamped into every document when
// the user does not override it.
const defaultECSVersion = "9.6.0"

// Serializer shapes Telegraf metrics into Elastic Common Schema (ECS) documents.
// Each metric becomes one JSON document; SerializeBatch emits a newline-delimited
// (NDJSON) stream of those documents. The serializer is concerned only with the
// document shape — transport and framing (HTTP, batching, gzip, and any
// Elasticsearch `_bulk` action lines) are the responsibility of the output.
type Serializer struct {
	FloatHandling    string  `toml:"ecs_float_handling"`
	FloatReplacement float64 `toml:"ecs_float_replacement_value"`
	ECSVersion       string  `toml:"ecs_version"`

	Log telegraf.Logger `toml:"-"`
}

func (s *Serializer) Init() error {
	switch s.FloatHandling {
	case "", "none":
		s.FloatHandling = "none"
	case "drop", "replace":
	default:
		return fmt.Errorf("invalid ecs_float_handling %q", s.FloatHandling)
	}

	if s.ECSVersion == "" {
		s.ECSVersion = defaultECSVersion
	}

	return nil
}

func (s *Serializer) Serialize(metric telegraf.Metric) ([]byte, error) {
	var buf bytes.Buffer
	if err := s.encodeMetric(&buf, metric); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// SerializeBatch emits one document per line. A metric that cannot be encoded
// (e.g. NaN with ecs_float_handling = "none") is logged and skipped so a single
// bad metric does not make the output retry the whole batch forever.
func (s *Serializer) SerializeBatch(metrics []telegraf.Metric) ([]byte, error) {
	if len(metrics) == 0 {
		return nil, nil
	}

	var buf bytes.Buffer
	for _, metric := range metrics {
		if err := s.encodeMetric(&buf, metric); err != nil {
			s.Log.Errorf("dropping metric %q: %v", metric.Name(), err)
		}
	}
	if buf.Len() == 0 {
		return nil, nil
	}

	return buf.Bytes(), nil
}

// encodeMetric appends the metric's document and a trailing newline to out.
// Nothing is written to out if encoding fails.
func (s *Serializer) encodeMetric(out *bytes.Buffer, metric telegraf.Metric) error {
	if metric.Name() == "" {
		return errors.New("metric has an empty name")
	}

	doc := s.buildECSDocument(metric, s.handleFloats(metric.Fields()))

	var scratch bytes.Buffer
	enc := json.NewEncoder(&scratch)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(doc); err != nil {
		return fmt.Errorf("failed to encode document: %w", err)
	}
	scratch.WriteTo(out) //nolint:errcheck // writing to a bytes.Buffer cannot fail
	return nil
}

// handleFloats applies the configured NaN/Inf handling to a metric's fields.
func (s *Serializer) handleFloats(input map[string]any) map[string]any {
	fields := make(map[string]any, len(input))
	for k, value := range input {
		v, ok := value.(float64)
		if !ok || s.FloatHandling == "none" || !(math.IsNaN(v) || math.IsInf(v, 0)) {
			fields[k] = value
			continue
		}
		if s.FloatHandling == "drop" {
			continue
		}

		switch {
		case s.FloatReplacement == 0:
			// Avoid emitting "-0" for -Inf.
			fields[k] = float64(0)
		case math.IsNaN(v) || math.IsInf(v, 1):
			fields[k] = s.FloatReplacement
		default:
			fields[k] = -s.FloatReplacement
		}
	}
	return fields
}

// buildECSDocument constructs an ECS document from a Telegraf metric.
// The document is built in layers, applied in order:
//  1. tags, in sorted key order, with dotted keys expanded into nested objects;
//  2. fields, nested under the measurement name, with dotted keys expanded;
//  3. the ECS envelope (@timestamp, ecs.version, event.dataset, event.kind),
//     which is forced and therefore always wins.
//
// Scalar/object conflicts are resolved by moving the scalar under "value",
// see mergeInto. The measurement name is used as a single path segment and is
// not split on dots.
func (s *Serializer) buildECSDocument(metric telegraf.Metric, fields map[string]any) map[string]any {
	doc := make(map[string]any)

	tags := metric.Tags()
	for _, k := range slices.Sorted(maps.Keys(tags)) {
		if path := splitKey(k); len(path) > 0 {
			mergeInto(doc, path, tags[k])
		}
	}

	name := metric.Name()
	for _, k := range slices.Sorted(maps.Keys(fields)) {
		if path := splitKey(k); len(path) > 0 {
			mergeInto(doc, append([]string{name}, path...), fields[k])
		}
	}

	forceInto(doc, []string{"@timestamp"}, metric.Time().UTC())
	forceInto(doc, []string{"ecs", "version"}, s.ECSVersion)
	forceInto(doc, []string{"event", "dataset"}, name)
	forceInto(doc, []string{"event", "kind"}, "metric")

	return doc
}

// splitKey splits a key on "." and drops empty segments, so "a..b" becomes
// ["a", "b"] and "." becomes no segments at all.
func splitKey(k string) []string {
	var path []string
	for part := range strings.SplitSeq(k, ".") {
		if part != "" {
			path = append(path, part)
		}
	}
	return path
}

// mergeInto inserts v at path in dst, creating intermediate objects as needed.
// When a scalar and an object meet on the same path, in either order, the
// scalar is moved into the object under the key "value", unless the object
// already has a "value" child, which then wins. Two objects deep-merge and
// a later scalar overwrites an earlier one. A map passed as v is stored, not
// copied, and may be modified by later merges.
func mergeInto(dst map[string]any, path []string, v any) {
	for i := 0; i < len(path)-1; i++ {
		key, nextKey := path[i], path[i+1]
		switch child := dst[key].(type) {
		case map[string]any:
			dst = child
		case nil:
			next := make(map[string]any)
			dst[key] = next
			dst = next
		default:
			// The scalar moves under "value", unless the path itself continues
			// with a real "value" child, which wins and drops the scalar.
			next := make(map[string]any)
			if nextKey != "value" {
				next["value"] = child
			}
			dst[key] = next
			dst = next
		}
	}

	leaf := path[len(path)-1]
	existing, found := dst[leaf]
	if !found {
		dst[leaf] = v
		return
	}

	existingMap, existingIsMap := existing.(map[string]any)
	vMap, vIsMap := v.(map[string]any)
	switch {
	case existingIsMap && vIsMap:
		for _, k := range slices.Sorted(maps.Keys(vMap)) {
			mergeInto(existingMap, []string{k}, vMap[k])
		}
	case existingIsMap:
		if _, ok := existingMap["value"]; !ok {
			existingMap["value"] = v
		}
	case vIsMap:
		if _, ok := vMap["value"]; !ok {
			vMap["value"] = existing
		}
		dst[leaf] = vMap
	default:
		dst[leaf] = v
	}
}

// forceInto sets v at path in dst, replacing anything in its way: a scalar on
// an intermediate segment is replaced by a new object, and whatever is at the
// leaf, including nested objects, is overwritten.
func forceInto(dst map[string]any, path []string, v any) {
	for _, key := range path[:len(path)-1] {
		next, ok := dst[key].(map[string]any)
		if !ok {
			next = make(map[string]any)
			dst[key] = next
		}
		dst = next
	}
	dst[path[len(path)-1]] = v
}

func init() {
	serializers.Add("elasticcommonschema", func() telegraf.Serializer {
		return &Serializer{}
	})
}
