package elasticcommonschema

import (
	"bytes"
	"encoding/json"
	"maps"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/config"
	"github.com/influxdata/telegraf/metric"
	"github.com/influxdata/telegraf/models"
	"github.com/influxdata/telegraf/plugins/outputs"
	"github.com/influxdata/telegraf/plugins/parsers/influx"
	"github.com/influxdata/telegraf/testutil"
)

var testTime = time.Date(2026, 6, 17, 12, 38, 0, 0, time.UTC)

func newMetric(name string, tags map[string]string, fields map[string]any) telegraf.Metric {
	return metric.New(name, tags, fields, testTime)
}

// splitLines returns the non-empty NDJSON lines of a serialized buffer.
func splitLines(t *testing.T, buf []byte) []string {
	t.Helper()
	require.NotEmpty(t, buf)
	require.Equal(t, byte('\n'), buf[len(buf)-1], "buffer must end with a newline")
	lines := strings.Split(strings.TrimRight(string(buf), "\n"), "\n")
	return lines
}

func decodeLine(t *testing.T, line string) map[string]any {
	t.Helper()
	var m map[string]any
	require.NoError(t, json.Unmarshal([]byte(line), &m))
	return m
}

func TestSerializeEmitsSingleECSDocument(t *testing.T) {
	s := &Serializer{}
	require.NoError(t, s.Init())

	m := newMetric("cpu", map[string]string{"host": "a"}, map[string]any{"value": int64(42)})

	buf, err := s.Serialize(m)
	require.NoError(t, err)

	expected := `{"@timestamp":"2026-06-17T12:38:00Z","cpu":{"value":42},"ecs":{"version":"9.6.0"},"event":{"dataset":"cpu","kind":"metric"},"host":"a"}` + "\n"
	require.Equal(t, expected, string(buf))
}

func TestSerializeBatchEmitsNDJSONofDocuments(t *testing.T) {
	s := &Serializer{}
	require.NoError(t, s.Init())

	metrics := []telegraf.Metric{
		newMetric("cpu", map[string]string{"host": "a"}, map[string]any{"value": int64(1)}),
		newMetric("mem", map[string]string{"host": "b"}, map[string]any{"value": int64(2)}),
	}

	buf, err := s.SerializeBatch(metrics)
	require.NoError(t, err)

	lines := splitLines(t, buf)
	require.Len(t, lines, 2)
	require.Equal(t, "cpu", decodeLine(t, lines[0])["event"].(map[string]any)["dataset"])
	require.Equal(t, "mem", decodeLine(t, lines[1])["event"].(map[string]any)["dataset"])
}

func TestSerializeEmptyBatch(t *testing.T) {
	s := &Serializer{}
	require.NoError(t, s.Init())

	buf, err := s.SerializeBatch(nil)
	require.NoError(t, err)
	require.Empty(t, buf)
}

func TestTimestampIsUTC(t *testing.T) {
	s := &Serializer{}
	require.NoError(t, s.Init())

	ts := time.Date(2026, 6, 17, 14, 38, 0, 0, time.FixedZone("CEST", 7200))
	buf, err := s.Serialize(metric.New("cpu", nil, map[string]any{"v": int64(1)}, ts))
	require.NoError(t, err)
	require.Equal(t, "2026-06-17T12:38:00Z", decodeLine(t, splitLines(t, buf)[0])["@timestamp"])
}

func TestEmptyMeasurementNameIsRejected(t *testing.T) {
	log := &testutil.CaptureLogger{}
	s := &Serializer{Log: log}
	require.NoError(t, s.Init())

	bad := newMetric("", nil, map[string]any{"v": int64(1)})
	_, err := s.Serialize(bad)
	require.ErrorContains(t, err, "metric has an empty name")

	buf, err := s.SerializeBatch([]telegraf.Metric{
		bad,
		newMetric("cpu", nil, map[string]any{"v": int64(2)}),
	})
	require.NoError(t, err)
	lines := splitLines(t, buf)
	require.Len(t, lines, 1)
	require.Equal(t, "cpu", decodeLine(t, lines[0])["event"].(map[string]any)["dataset"])
	require.Len(t, log.Errors(), 1)
	require.Contains(t, log.Errors()[0], "metric has an empty name")
}

func TestFloatReplaceZeroHasNoNegativeZero(t *testing.T) {
	s := &Serializer{FloatHandling: "replace", FloatReplacement: 0}
	require.NoError(t, s.Init())

	buf, err := s.Serialize(newMetric("cpu", nil, map[string]any{"neg": math.Inf(-1)}))
	require.NoError(t, err)
	require.Contains(t, string(buf), `"neg":0`)
	require.NotContains(t, string(buf), `"neg":-0`)
}

func TestDotKeyExpansionIntoNestedObjects(t *testing.T) {
	s := &Serializer{}
	require.NoError(t, s.Init())

	m := newMetric("up",
		map[string]string{
			"orchestrator.cluster.name": "prod-eu",
			"orchestrator.namespace":    "monitoring",
			"job":                       "monitoring/alertmanager",
		},
		map[string]any{"gauge": int64(1)},
	)

	buf, err := s.Serialize(m)
	require.NoError(t, err)
	doc := decodeLine(t, splitLines(t, buf)[0])

	require.Equal(t, map[string]any{"version": "9.6.0"}, doc["ecs"])
	require.Equal(t, map[string]any{"dataset": "up", "kind": "metric"}, doc["event"])
	require.Equal(t, map[string]any{"gauge": float64(1)}, doc["up"])

	orchestrator := doc["orchestrator"].(map[string]any)
	require.Equal(t, map[string]any{"name": "prod-eu"}, orchestrator["cluster"])
	require.Equal(t, "monitoring", orchestrator["namespace"])
	require.Equal(t, "monitoring/alertmanager", doc["job"])
}

func TestSerializeSingleNaNReturnsError(t *testing.T) {
	s := &Serializer{FloatHandling: "none"}
	require.NoError(t, s.Init())

	m := newMetric("cpu", nil, map[string]any{"value": math.NaN()})
	_, err := s.Serialize(m)
	// "none" keeps the value; NaN is not valid JSON, so encoding fails.
	require.Error(t, err)
}

func TestBatchSkipsUnserializableMetric(t *testing.T) {
	s := &Serializer{Log: testutil.Logger{}}
	require.NoError(t, s.Init())

	buf, err := s.SerializeBatch([]telegraf.Metric{
		newMetric("cpu", nil, map[string]any{"v": float64(1)}),
		newMetric("cpu", nil, map[string]any{"v": math.NaN()}),
		newMetric("mem", nil, map[string]any{"v": float64(2)}),
	})
	require.NoError(t, err)

	lines := splitLines(t, buf)
	require.Len(t, lines, 2)
	datasets := make([]string, 0, len(lines))
	for _, line := range lines {
		var doc map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &doc))
		datasets = append(datasets, doc["event"].(map[string]any)["dataset"].(string))
	}
	require.Equal(t, []string{"cpu", "mem"}, datasets)
}

func TestBatchAllMetricsFailReturnsEmpty(t *testing.T) {
	log := &testutil.CaptureLogger{}
	s := &Serializer{FloatHandling: "none", Log: log}
	require.NoError(t, s.Init())

	buf, err := s.SerializeBatch([]telegraf.Metric{
		newMetric("cpu", nil, map[string]any{"v": math.NaN()}),
		newMetric("mem", nil, map[string]any{"v": math.Inf(1)}),
	})
	require.NoError(t, err)
	require.Empty(t, buf)

	errs := log.Errors()
	require.Len(t, errs, 2)
	require.Contains(t, errs[0], `"cpu"`)
	require.Contains(t, errs[1], `"mem"`)
}

func TestFloatHandlingDrop(t *testing.T) {
	s := &Serializer{FloatHandling: "drop"}
	require.NoError(t, s.Init())

	m := newMetric("cpu", nil, map[string]any{"good": float64(1.5), "bad": math.Inf(1)})
	buf, err := s.Serialize(m)
	require.NoError(t, err)

	doc := decodeLine(t, splitLines(t, buf)[0])
	fields := doc["cpu"].(map[string]any)
	require.InDelta(t, float64(1.5), fields["good"], 1e-9)
	require.NotContains(t, fields, "bad")
}

func TestFloatHandlingReplace(t *testing.T) {
	s := &Serializer{FloatHandling: "replace", FloatReplacement: 99}
	require.NoError(t, s.Init())

	m := newMetric("cpu", nil, map[string]any{
		"pos": math.Inf(1),
		"neg": math.Inf(-1),
		"nan": math.NaN(),
	})
	buf, err := s.Serialize(m)
	require.NoError(t, err)

	fields := decodeLine(t, splitLines(t, buf)[0])["cpu"].(map[string]any)
	require.InDelta(t, float64(99), fields["pos"], 1e-9)
	require.InDelta(t, float64(-99), fields["neg"], 1e-9)
	require.InDelta(t, float64(99), fields["nan"], 1e-9)
}

func TestInitRejectsInvalidFloatHandling(t *testing.T) {
	s := &Serializer{FloatHandling: "bogus"}
	require.Error(t, s.Init())
}

func TestCustomECSVersion(t *testing.T) {
	s := &Serializer{ECSVersion: "8.11.0"}
	require.NoError(t, s.Init())

	m := newMetric("cpu", nil, map[string]any{"value": int64(1)})
	buf, err := s.Serialize(m)
	require.NoError(t, err)

	doc := decodeLine(t, splitLines(t, buf)[0])
	require.Equal(t, map[string]any{"version": "8.11.0"}, doc["ecs"])
}

// serializeDoc serializes a single metric and returns the decoded document.
func serializeDoc(t *testing.T, name string, tags map[string]string, fields map[string]any) map[string]any {
	t.Helper()
	s := &Serializer{}
	require.NoError(t, s.Init())

	buf, err := s.Serialize(newMetric(name, tags, fields))
	require.NoError(t, err)
	lines := splitLines(t, buf)
	require.Len(t, lines, 1)
	return decodeLine(t, lines[0])
}

func TestEnvelopeWinsOverTagsAndFields(t *testing.T) {
	tests := []struct {
		name   string
		tags   map[string]string
		fields map[string]any
	}{
		{
			name: "envelope keys as tags",
			tags: map[string]string{
				"@timestamp":    "bogus",
				"ecs.version":   "1",
				"event.dataset": "x",
				"event.kind":    "y",
				"event.module":  "mod",
			},
			fields: map[string]any{"usage": int64(1)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc := serializeDoc(t, "cpu", tt.tags, tt.fields)
			expected := map[string]any{
				"@timestamp": "2026-06-17T12:38:00Z",
				"cpu":        map[string]any{"usage": float64(1)},
				"ecs":        map[string]any{"version": "9.6.0"},
				"event":      map[string]any{"dataset": "cpu", "kind": "metric", "module": "mod"},
			}
			require.Equal(t, expected, doc)
		})
	}
}

func TestMeasurementNamedEventKeepsEnvelope(t *testing.T) {
	doc := serializeDoc(t, "event", nil, map[string]any{"v": int64(1)})
	expected := map[string]any{
		"@timestamp": "2026-06-17T12:38:00Z",
		"ecs":        map[string]any{"version": "9.6.0"},
		"event":      map[string]any{"dataset": "event", "kind": "metric", "v": float64(1)},
	}
	require.Equal(t, expected, doc)
}

func TestTagNamedLikeMeasurementMergesWithFields(t *testing.T) {
	doc := serializeDoc(t, "cpu", map[string]string{"cpu": "cpu0"}, map[string]any{"usage": 1.5})
	expected := map[string]any{
		"@timestamp": "2026-06-17T12:38:00Z",
		"cpu":        map[string]any{"value": "cpu0", "usage": 1.5},
		"ecs":        map[string]any{"version": "9.6.0"},
		"event":      map[string]any{"dataset": "cpu", "kind": "metric"},
	}
	require.Equal(t, expected, doc)
}

func TestScalarObjectConflictRenamesToValue(t *testing.T) {
	tests := []struct {
		name     string
		tags     map[string]string
		expected map[string]any
	}{
		{
			name: "nested scalar and object",
			tags: map[string]string{"a.b": "x", "a.b.c": "y"},
			expected: map[string]any{
				"a": map[string]any{"b": map[string]any{"value": "x", "c": "y"}},
			},
		},
		{
			name: "top-level scalar and object",
			tags: map[string]string{"host": "a", "host.name": "b"},
			expected: map[string]any{
				"host": map[string]any{"value": "a", "name": "b"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &Serializer{}
			require.NoError(t, s.Init())
			m := newMetric("cpu", tt.tags, map[string]any{"usage": int64(1)})

			first, err := s.Serialize(m)
			require.NoError(t, err)
			for range 50 {
				buf, err := s.Serialize(m)
				require.NoError(t, err)
				require.Equal(t, string(first), string(buf))
			}

			doc := decodeLine(t, splitLines(t, first)[0])
			expected := map[string]any{
				"@timestamp": "2026-06-17T12:38:00Z",
				"cpu":        map[string]any{"usage": float64(1)},
				"ecs":        map[string]any{"version": "9.6.0"},
				"event":      map[string]any{"dataset": "cpu", "kind": "metric"},
			}
			maps.Copy(expected, tt.expected)
			require.Equal(t, expected, doc)
		})
	}
}

func TestRealValueChildWins(t *testing.T) {
	tests := []struct {
		name     string
		tags     map[string]string
		fields   map[string]any
		key      string
		expected any
	}{
		{
			name:     "tag value child",
			tags:     map[string]string{"a.b": "x", "a.b.value": "z"},
			fields:   map[string]any{"usage": int64(1)},
			key:      "a",
			expected: map[string]any{"b": map[string]any{"value": "z"}},
		},
		{
			name:     "field named value",
			tags:     map[string]string{"cpu": "cpu0"},
			fields:   map[string]any{"value": int64(1)},
			key:      "cpu",
			expected: map[string]any{"value": float64(1)},
		},
		{
			name:     "field below value object",
			tags:     map[string]string{"cpu": "cpu0"},
			fields:   map[string]any{"value.c": int64(1)},
			key:      "cpu",
			expected: map[string]any{"value": map[string]any{"c": float64(1)}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc := serializeDoc(t, "cpu", tt.tags, tt.fields)
			require.Equal(t, tt.expected, doc[tt.key])
		})
	}
}

func TestEnvelopeForcedOverScalarTag(t *testing.T) {
	tests := []struct {
		name     string
		tags     map[string]string
		key      string
		expected any
	}{
		{
			name:     "scalar event tag",
			tags:     map[string]string{"event": "x"},
			key:      "event",
			expected: map[string]any{"dataset": "cpu", "kind": "metric"},
		},
		{
			name:     "object below ecs.version",
			tags:     map[string]string{"ecs.version.major": "9"},
			key:      "ecs",
			expected: map[string]any{"version": "9.6.0"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc := serializeDoc(t, "cpu", tt.tags, map[string]any{"usage": int64(1)})
			require.Equal(t, tt.expected, doc[tt.key])
		})
	}
}

func TestMergeInto(t *testing.T) {
	tests := []struct {
		name     string
		first    []string
		firstV   any
		second   []string
		secondV  any
		expected map[string]any
	}{
		{
			name:     "scalar then object",
			first:    []string{"a", "b"},
			firstV:   "x",
			second:   []string{"a", "b", "c"},
			secondV:  "y",
			expected: map[string]any{"a": map[string]any{"b": map[string]any{"value": "x", "c": "y"}}},
		},
		{
			name:     "object then scalar",
			first:    []string{"a", "b", "c"},
			firstV:   "y",
			second:   []string{"a", "b"},
			secondV:  "x",
			expected: map[string]any{"a": map[string]any{"b": map[string]any{"value": "x", "c": "y"}}},
		},
		{
			name:     "scalar then map value",
			first:    []string{"a"},
			firstV:   "x",
			second:   []string{"a"},
			secondV:  map[string]any{"c": "y"},
			expected: map[string]any{"a": map[string]any{"value": "x", "c": "y"}},
		},
		{
			name:     "map value then scalar",
			first:    []string{"a"},
			firstV:   map[string]any{"c": "y"},
			second:   []string{"a"},
			secondV:  "x",
			expected: map[string]any{"a": map[string]any{"value": "x", "c": "y"}},
		},
		{
			name:     "scalar then real value child",
			first:    []string{"a"},
			firstV:   "x",
			second:   []string{"a", "value"},
			secondV:  "z",
			expected: map[string]any{"a": map[string]any{"value": "z"}},
		},
		{
			name:     "real value child then scalar",
			first:    []string{"a", "value"},
			firstV:   "z",
			second:   []string{"a"},
			secondV:  "x",
			expected: map[string]any{"a": map[string]any{"value": "z"}},
		},
		{
			name:     "scalar then map with real value child",
			first:    []string{"a"},
			firstV:   "x",
			second:   []string{"a"},
			secondV:  map[string]any{"value": "z"},
			expected: map[string]any{"a": map[string]any{"value": "z"}},
		},
		{
			name:     "map then map deep-merges",
			first:    []string{"a"},
			firstV:   map[string]any{"b": map[string]any{"c": "1"}},
			second:   []string{"a"},
			secondV:  map[string]any{"b": map[string]any{"d": "2"}},
			expected: map[string]any{"a": map[string]any{"b": map[string]any{"c": "1", "d": "2"}}},
		},
		{
			name:     "scalar then scalar overwrites",
			first:    []string{"a"},
			firstV:   "x",
			second:   []string{"a"},
			secondV:  "y",
			expected: map[string]any{"a": "y"},
		},
		{
			name:     "scalar then real value object below",
			first:    []string{"a"},
			firstV:   "x",
			second:   []string{"a", "value", "c"},
			secondV:  "y",
			expected: map[string]any{"a": map[string]any{"value": map[string]any{"c": "y"}}},
		},
		{
			name:     "real value object below then scalar",
			first:    []string{"a", "value", "c"},
			firstV:   "y",
			second:   []string{"a"},
			secondV:  "x",
			expected: map[string]any{"a": map[string]any{"value": map[string]any{"c": "y"}}},
		},
		{
			name:     "scalar then map at value child",
			first:    []string{"a"},
			firstV:   "x",
			second:   []string{"a", "value"},
			secondV:  map[string]any{"c": "y"},
			expected: map[string]any{"a": map[string]any{"value": map[string]any{"c": "y"}}},
		},
		{
			name:     "map at value child then scalar",
			first:    []string{"a", "value"},
			firstV:   map[string]any{"c": "y"},
			second:   []string{"a"},
			secondV:  "x",
			expected: map[string]any{"a": map[string]any{"value": map[string]any{"c": "y"}}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dst := make(map[string]any)
			mergeInto(dst, tt.first, tt.firstV)
			mergeInto(dst, tt.second, tt.secondV)
			require.Equal(t, tt.expected, dst)
		})
	}
}

func TestSplitKey(t *testing.T) {
	tests := []struct {
		key      string
		expected []string
	}{
		{key: "a", expected: []string{"a"}},
		{key: "a.b.c", expected: []string{"a", "b", "c"}},
		{key: "a..b", expected: []string{"a", "b"}},
		{key: ".lead", expected: []string{"lead"}},
		{key: "trail.", expected: []string{"trail"}},
		{key: ".", expected: nil},
		{key: "", expected: nil},
	}
	for _, tt := range tests {
		t.Run(tt.key, func(t *testing.T) {
			require.Equal(t, tt.expected, splitKey(tt.key))
		})
	}
}

// requireNoEmptyKeys fails if any object in the document has an empty key.
func requireNoEmptyKeys(t *testing.T, v any) {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		return
	}
	for k, child := range m {
		require.NotEmpty(t, k, "document contains an empty key")
		requireNoEmptyKeys(t, child)
	}
}

func TestEmptyKeySegmentsAreDropped(t *testing.T) {
	doc := serializeDoc(t, "cpu",
		map[string]string{"a..b": "x", ".lead": "y", "trail.": "z", ".": "w"},
		map[string]any{"usage": int64(1), ".": int64(2), "u..v": int64(3)},
	)
	expected := map[string]any{
		"@timestamp": "2026-06-17T12:38:00Z",
		"a":          map[string]any{"b": "x"},
		"cpu":        map[string]any{"usage": float64(1), "u": map[string]any{"v": float64(3)}},
		"ecs":        map[string]any{"version": "9.6.0"},
		"event":      map[string]any{"dataset": "cpu", "kind": "metric"},
		"lead":       "y",
		"trail":      "z",
	}
	require.Equal(t, expected, doc)
	requireNoEmptyKeys(t, doc)
}

func TestFieldKeysAreExpanded(t *testing.T) {
	doc := serializeDoc(t, "cpu", nil, map[string]any{"x.y": int64(1)})
	require.Equal(t, map[string]any{"x": map[string]any{"y": float64(1)}}, doc["cpu"])
}

func TestNoHTMLEscaping(t *testing.T) {
	s := &Serializer{}
	require.NoError(t, s.Init())

	buf, err := s.Serialize(newMetric("cpu", map[string]string{"url": "a<b&c"}, map[string]any{"usage": int64(1)}))
	require.NoError(t, err)
	require.Contains(t, string(buf), "a<b&c")
}

func TestCases(t *testing.T) {
	folders, err := os.ReadDir("testcases")
	require.NoError(t, err)
	require.NotEmpty(t, folders)

	// Set up for file inputs
	outputs.Add("dummy", func() telegraf.Output {
		return &outputDummy{}
	})

	for _, f := range folders {
		if !f.IsDir() {
			continue
		}

		fname := f.Name()
		t.Run(fname, func(t *testing.T) {
			testdataPath := filepath.Join("testcases", fname)
			configFilename := filepath.Join(testdataPath, "telegraf.conf")
			inputFilename := filepath.Join(testdataPath, "input.influx")
			expectedFilename := filepath.Join(testdataPath, "expected.json")

			parser := &influx.Parser{}
			require.NoError(t, parser.Init())
			input, err := testutil.ParseMetricsFromFile(inputFilename, parser)
			require.NoError(t, err)

			var expected []map[string]any
			ebuf, err := os.ReadFile(expectedFilename)
			require.NoError(t, err)
			require.NoError(t, json.Unmarshal(ebuf, &expected))

			cfg := config.NewConfig()
			require.NoError(t, cfg.LoadConfig(configFilename))
			require.Len(t, cfg.Outputs, 1, "wrong number of outputs")
			plugin, ok := cfg.Outputs[0].Output.(*outputDummy)
			require.True(t, ok)

			require.NoError(t, plugin.Write(input))
			require.Len(t, plugin.output, len(expected))

			actual := make([]map[string]any, 0, len(plugin.output))
			for _, line := range plugin.output {
				var doc map[string]any
				require.NoError(t, json.Unmarshal(line, &doc))
				actual = append(actual, doc)
			}
			require.ElementsMatch(t, expected, actual)
		})
	}
}

// The influx line-protocol parser cannot express +Inf, so the float handling
// options are verified through a config round-trip and programmatic metrics.
func TestFloatHandlingConfigRoundTrip(t *testing.T) {
	tests := []struct {
		name        string
		config      string
		handling    string
		replacement float64
		expected    map[string]any
	}{
		{
			name:     "drop",
			config:   "ecs_float_handling = \"drop\"",
			handling: "drop",
			expected: map[string]any{"ok": 1.5},
		},
		{
			name:        "replace",
			config:      "ecs_float_handling = \"replace\"\n  ecs_float_replacement_value = -1.0",
			handling:    "replace",
			replacement: -1.0,
			expected:    map[string]any{"ok": 1.5, "inf": -1.0, "neg_inf": 1.0},
		},
	}

	outputs.Add("dummy", func() telegraf.Output {
		return &outputDummy{}
	})

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data := "[[outputs.dummy]]\n  data_format = \"elasticcommonschema\"\n  " + tt.config + "\n"
			cfg := config.NewConfig()
			require.NoError(t, cfg.LoadConfigData([]byte(data), config.EmptySourcePath))
			require.Len(t, cfg.Outputs, 1)
			plugin, ok := cfg.Outputs[0].Output.(*outputDummy)
			require.True(t, ok)
			serializer, ok := plugin.serializer.(*models.RunningSerializer).Serializer.(*Serializer)
			require.True(t, ok)
			require.Equal(t, tt.handling, serializer.FloatHandling)
			require.InDelta(t, tt.replacement, serializer.FloatReplacement, 0)

			m := newMetric("test", map[string]string{"host": "srv01"}, map[string]any{
				"ok":      1.5,
				"inf":     math.Inf(1),
				"neg_inf": math.Inf(-1),
			})
			require.NoError(t, plugin.Write([]telegraf.Metric{m}))
			require.Len(t, plugin.output, 1)

			var doc map[string]any
			require.NoError(t, json.Unmarshal(plugin.output[0], &doc))
			require.Equal(t, tt.expected, doc["test"])
		})
	}
}

func TestInvalidFloatHandlingConfig(t *testing.T) {
	outputs.Add("dummy", func() telegraf.Output {
		return &outputDummy{}
	})

	data := "[[outputs.dummy]]\n  data_format = \"elasticcommonschema\"\n  ecs_float_handling = \"bogus\"\n"
	cfg := config.NewConfig()
	err := cfg.LoadConfigData([]byte(data), config.EmptySourcePath)
	require.ErrorContains(t, err, "invalid ecs_float_handling")
}

/* Dummy output to allow full config parsing loop */
type outputDummy struct {
	serializer telegraf.Serializer
	output     [][]byte
}

func (*outputDummy) SampleConfig() string { return "dummy" }

func (*outputDummy) Connect() error { return nil }

func (*outputDummy) Close() error { return nil }

func (o *outputDummy) Write(metrics []telegraf.Metric) error {
	buf, err := o.serializer.SerializeBatch(metrics)
	if err != nil {
		return err
	}
	for line := range bytes.SplitSeq(bytes.TrimRight(buf, "\n"), []byte("\n")) {
		if len(line) > 0 {
			o.output = append(o.output, line)
		}
	}
	return nil
}

func (o *outputDummy) SetSerializer(s telegraf.Serializer) {
	o.serializer = s
}

func TestUnknownOptionIsConfigError(t *testing.T) {
	outputs.Add("dummy", func() telegraf.Output {
		return &outputDummy{}
	})

	data := "[[outputs.dummy]]\n  data_format = \"elasticcommonschema\"\n  ecs_versoin = \"x\"\n"
	cfg := config.NewConfig()
	err := cfg.LoadConfigData([]byte(data), config.EmptySourcePath)
	require.ErrorContains(t, err, "ecs_versoin")
}
