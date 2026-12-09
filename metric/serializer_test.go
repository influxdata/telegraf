package metric

import (
	"bytes"
	"encoding/gob"
	"fmt"
	"maps"
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/influxdata/telegraf"
)

var benchmarkCases = map[string]telegraf.Metric{
	// Minimal metric with a single tag and field
	"small": New(
		"cpu",
		map[string]string{"host": "localhost"},
		map[string]any{"value": 42.0},
		time.Unix(1700000000, 123456789),
	),
	// Typical metric with a handful of tags and fields of all supported types
	"typical": New(
		"system",
		map[string]string{
			"host":       "server01.example.com",
			"datacenter": "us-east-1",
			"rack":       "r42",
			"env":        "production",
		},
		map[string]any{
			"load1":       0.42,
			"load5":       0.37,
			"load15":      0.31,
			"n_cpus":      int64(16),
			"n_users":     uint64(3),
			"uptime":      int64(1234567),
			"uptime_text": "14 days, 6:56",
			"healthy":     true,
		},
		time.Unix(1700000000, 123456789),
	),
	// Large metric with many tags and fields
	"large": New(
		"large",
		map[string]string{
			"tag_key_00": "tag_value_00",
			"tag_key_01": "tag_value_01",
			"tag_key_02": "tag_value_02",
			"tag_key_03": "tag_value_03",
			"tag_key_04": "tag_value_04",
			"tag_key_05": "tag_value_05",
			"tag_key_06": "tag_value_06",
			"tag_key_07": "tag_value_07",
			"tag_key_08": "tag_value_08",
			"tag_key_09": "tag_value_09",
			"tag_key_10": "tag_value_10",
			"tag_key_11": "tag_value_11",
			"tag_key_12": "tag_value_12",
			"tag_key_13": "tag_value_13",
			"tag_key_14": "tag_value_14",
			"tag_key_15": "tag_value_15",
			"tag_key_16": "tag_value_16",
			"tag_key_17": "tag_value_17",
			"tag_key_18": "tag_value_18",
			"tag_key_19": "tag_value_19",
		},
		map[string]any{
			"field_00": 0.0,
			"field_01": int64(1000),
			"field_02": uint64(2000),
			"field_03": "string value 03",
			"field_04": true,
			"field_05": 7.5,
			"field_06": int64(6000),
			"field_07": uint64(7000),
			"field_08": "string value 08",
			"field_09": false,
			"field_10": 15.0,
			"field_11": int64(11000),
			"field_12": uint64(12000),
			"field_13": "string value 13",
			"field_14": true,
			"field_15": 22.5,
			"field_16": int64(16000),
			"field_17": uint64(17000),
			"field_18": "string value 18",
			"field_19": false,
			"field_20": 30.0,
			"field_21": int64(21000),
			"field_22": uint64(22000),
			"field_23": "string value 23",
			"field_24": true,
			"field_25": 37.5,
			"field_26": int64(26000),
			"field_27": uint64(27000),
			"field_28": "string value 28",
			"field_29": false,
			"field_30": 45.0,
			"field_31": int64(31000),
			"field_32": uint64(32000),
			"field_33": "string value 33",
			"field_34": true,
			"field_35": 52.5,
			"field_36": int64(36000),
			"field_37": uint64(37000),
			"field_38": "string value 38",
			"field_39": false,
			"field_40": 60.0,
			"field_41": int64(41000),
			"field_42": uint64(42000),
			"field_43": "string value 43",
			"field_44": true,
			"field_45": 67.5,
			"field_46": int64(46000),
			"field_47": uint64(47000),
			"field_48": "string value 48",
			"field_49": false,
		},
		time.Unix(1700000000, 123456789),
	),
	// Tracking variant of the typical metric
	"tracking": func() telegraf.Metric {
		m, _ := WithTracking(
			New(
				"system",
				map[string]string{
					"host":       "server01.example.com",
					"datacenter": "us-east-1",
					"rack":       "r42",
					"env":        "production",
				},
				map[string]any{
					"load1":       0.42,
					"load5":       0.37,
					"load15":      0.31,
					"n_cpus":      int64(16),
					"n_users":     uint64(3),
					"uptime":      int64(1234567),
					"uptime_text": "14 days, 6:56",
					"healthy":     true,
				},
				time.Unix(1700000000, 123456789),
			),
			func(telegraf.DeliveryInfo) {},
		)
		return m
	}(),
}

func TestRoundtrip(t *testing.T) {
	cases := maps.Clone(benchmarkCases)
	cases["edge values"] = New(
		"edge ✓ unicode",
		map[string]string{"": "", "empty": "", "ütf8": "värde"},
		map[string]any{
			"max_int":    int64(math.MaxInt64),
			"min_int":    int64(math.MinInt64),
			"neg_int":    int64(-1),
			"zero_int":   int64(0),
			"max_uint":   uint64(math.MaxUint64),
			"zero_uint":  uint64(0),
			"neg_zero":   math.Copysign(0, -1),
			"pos_inf":    math.Inf(1),
			"neg_inf":    math.Inf(-1),
			"tiny":       math.SmallestNonzeroFloat64,
			"empty_str":  "",
			"false_bool": false,
			"true_bool":  true,
		},
		time.Date(2024, 2, 29, 23, 59, 59, 999999999, time.FixedZone("CEST", 2*60*60)),
		telegraf.Histogram,
	)
	cases["no tags no fields"] = New("empty", nil, nil, time.Unix(0, 0).UTC(), telegraf.Counter)
	cases["zero time"] = New("zero", map[string]string{"a": "b"}, map[string]any{"v": 1.0}, time.Time{})
	cases["sub-minute zone offset"] = New("lmt", nil, map[string]any{"v": 1.0}, time.Date(1850, 1, 1, 0, 0, 0, 0, time.FixedZone("LMT", 3208)))

	deserializerV0, err := NewMetricDeserializer(0)
	require.NoError(t, err)
	deserializer, err := NewMetricDeserializer(CurrentSerializationVersion)
	require.NoError(t, err)

	for name, m := range cases {
		t.Run(name, func(t *testing.T) {
			var tid telegraf.TrackingID
			input := m
			if tm, ok := input.(telegraf.TrackingMetric); ok {
				tid = tm.TrackingID()
				input = tm.Unwrap()
			}

			// Reference: what the gob roundtrip produces
			v0Buf, err := toBytesV0(m)
			require.NoError(t, err)
			version, err := SerializationVersion(v0Buf)
			require.NoError(t, err)
			require.Zero(t, version)
			v0Metric, err := deserializerV0.Deserialize(v0Buf)
			require.NoError(t, err)
			v0Metric = unwrapTracking(t, v0Metric, tid)

			buf, err := NewMetricSerializer().Serialize(m)
			require.NoError(t, err)
			version, err = SerializationVersion(buf)
			require.NoError(t, err)
			require.Equal(t, CurrentSerializationVersion, version)

			// The size pre-computation must be exact
			exact, err := encodeBinary(nil, input.(*metric), tid)
			require.NoError(t, err)
			require.Equal(t, len(exact), cap(exact))

			decoded, err := deserializer.Deserialize(buf)
			require.NoError(t, err)
			actual := unwrapTracking(t, decoded, tid).(*metric)

			// Strict deep equality with the gob result, including the dynamic
			// type of field values and the location of the timestamp.
			require.True(t, reflect.DeepEqual(v0Metric, actual), "differs from gob result")

			// Compared to the input, time.Time's binary encoding (used by gob
			// as well) preserves the instant and zone offset but not the zone
			// name, so compare the time separately...
			_, expectedOffset := input.Time().Zone()
			_, actualOffset := actual.MetricTime.Zone()
			require.True(t, input.Time().Equal(actual.MetricTime))
			require.Equal(t, expectedOffset, actualOffset)

			// ... and everything else strictly
			actual.MetricTime = input.Time()
			require.True(t, reflect.DeepEqual(input, actual), "expected %#v, got %#v", input, actual)

			// Formats must not be mixed
			_, err = deserializer.Deserialize(v0Buf)
			require.Error(t, err)
			_, err = deserializerV0.Deserialize(buf)
			require.Error(t, err)

			// Truncated input must error out, never panic
			for i := range len(buf) {
				_, err := deserializer.Deserialize(buf[:i])
				require.Error(t, err, "truncated at %d", i)
			}
		})
	}
}

func TestSerializerReuse(t *testing.T) {
	// Serialize metrics of different sizes with the same serializer and make
	// sure the reused buffer does not leak data between calls
	serializer := NewMetricSerializer()
	deserializer, err := NewMetricDeserializer(CurrentSerializationVersion)
	require.NoError(t, err)
	for _, name := range []string{"large", "small", "typical", "large", "small"} {
		buf, err := serializer.Serialize(benchmarkCases[name])
		require.NoError(t, err)
		expected, err := NewMetricSerializer().Serialize(benchmarkCases[name])
		require.NoError(t, err)
		require.Equal(t, expected, buf)

		m, err := deserializer.Deserialize(buf)
		require.NoError(t, err)
		require.Equal(t, benchmarkCases[name].Name(), m.Name())
	}
}

func TestSerializationVersion(t *testing.T) {
	_, err := SerializationVersion(nil)
	require.Error(t, err)
	_, err = SerializationVersion([]byte{binaryMagic})
	require.Error(t, err)
	_, err = SerializationVersion([]byte{binaryMagic, 42})
	require.Error(t, err)

	_, err = NewMetricDeserializer(42)
	require.Error(t, err)
}

func unwrapTracking(t *testing.T, m telegraf.Metric, tid telegraf.TrackingID) telegraf.Metric {
	t.Helper()
	tm, ok := m.(telegraf.TrackingMetric)
	if tid == 0 {
		require.False(t, ok, "unexpected tracking metric")
		return m
	}
	require.True(t, ok, "expected tracking metric")
	require.Equal(t, tid, tm.TrackingID())
	return tm.Unwrap()
}

func TestRoundtripNaN(t *testing.T) {
	m := New("nan", nil, map[string]any{"v": math.NaN()}, time.Unix(0, 0))
	buf, err := NewMetricSerializer().Serialize(m)
	require.NoError(t, err)
	deserializer, err := NewMetricDeserializer(CurrentSerializationVersion)
	require.NoError(t, err)
	actual, err := deserializer.Deserialize(buf)
	require.NoError(t, err)
	require.Equal(t, math.Float64bits(math.NaN()), math.Float64bits(actual.FieldList()[0].Value.(float64)))
}

func TestSkipTracking(t *testing.T) {
	m, _ := WithTracking(New("cpu", nil, map[string]any{"v": 1.0}, time.Unix(0, 0)), func(telegraf.DeliveryInfo) {})
	buf, err := NewMetricSerializer().Serialize(m)
	require.NoError(t, err)

	// Simulate data from a previous Telegraf instance
	mu.Lock()
	delete(trackingStore, m.(telegraf.TrackingMetric).TrackingID())
	mu.Unlock()

	deserializer, err := NewMetricDeserializer(CurrentSerializationVersion)
	require.NoError(t, err)
	_, err = deserializer.Deserialize(buf)
	require.ErrorIs(t, err, ErrSkipTracking)
}

func BenchmarkSerialize(b *testing.B) {
	for name, input := range benchmarkCases {
		b.Run(name, func(b *testing.B) {
			serializer := NewMetricSerializer()
			buf, err := serializer.Serialize(input)
			require.NoError(b, err)
			size := len(buf)

			b.ReportAllocs()
			for b.Loop() {
				//nolint:errcheck // Checked above, skip in hot loop
				serializer.Serialize(input)
			}
			b.ReportMetric(float64(size), "bytes/metric")
		})
	}
}

func BenchmarkDeserialize(b *testing.B) {
	for name, input := range benchmarkCases {
		b.Run(name, func(b *testing.B) {
			buf, err := NewMetricSerializer().Serialize(input)
			require.NoError(b, err)

			deserializer, err := NewMetricDeserializer(CurrentSerializationVersion)
			require.NoError(b, err)

			// Sanity-check the roundtrip before measuring
			m, err := deserializer.Deserialize(buf)
			require.NoError(b, err)
			require.Equal(b, input.Name(), m.Name())
			require.Equal(b, input.Tags(), m.Tags())
			require.Equal(b, input.Fields(), m.Fields())
			require.Equal(b, input.Time(), m.Time())

			b.ReportAllocs()
			for b.Loop() {
				//nolint:errcheck // Checked above, skip in hot loop
				deserializer.Deserialize(buf)
			}
			b.ReportMetric(float64(len(buf)), "bytes/metric")
		})
	}
}

func BenchmarkRoundtrip(b *testing.B) {
	for name, input := range benchmarkCases {
		b.Run(name, func(b *testing.B) {
			serializer := NewMetricSerializer()
			deserializer, err := NewMetricDeserializer(CurrentSerializationVersion)
			require.NoError(b, err)

			b.ReportAllocs()
			for b.Loop() {
				buf, err := serializer.Serialize(input)
				if err != nil {
					b.Fatal(err)
				}
				if _, err := deserializer.Deserialize(buf); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkSerializeV0(b *testing.B) {
	for name, input := range benchmarkCases {
		b.Run(name, func(b *testing.B) {
			buf, err := toBytesV0(input)
			require.NoError(b, err)

			b.ReportAllocs()
			for b.Loop() {
				//nolint:errcheck // Checked above, skip in hot loop
				toBytesV0(input)
			}
			b.ReportMetric(float64(len(buf)), "bytes/metric")
		})
	}
}

func BenchmarkDeserializeV0(b *testing.B) {
	for name, input := range benchmarkCases {
		b.Run(name, func(b *testing.B) {
			buf, err := toBytesV0(input)
			require.NoError(b, err)

			deserializer, err := NewMetricDeserializer(0)
			require.NoError(b, err)

			b.ReportAllocs()
			for b.Loop() {
				//nolint:errcheck // Checked above, skip in hot loop
				deserializer.Deserialize(buf)
			}
			b.ReportMetric(float64(len(buf)), "bytes/metric")
		})
	}
}

// toBytesV0 serializes the given metric using gob encoding. This is the
// serialization format used by older versions of Telegraf (version 0), kept
// to test backward compatibility.
func toBytesV0(m telegraf.Metric) ([]byte, error) {
	var sm serializedMetric
	if um, ok := m.(telegraf.UnwrappableMetric); ok {
		sm.M = um.Unwrap()
	} else {
		sm.M = m
	}

	if tm, ok := m.(telegraf.TrackingMetric); ok {
		sm.TID = tm.TrackingID()
		mu.Lock()
		trackingStore[sm.TID] = tm.TrackingData()
		mu.Unlock()
	}

	var buf bytes.Buffer
	encoder := gob.NewEncoder(&buf)
	if err := encoder.Encode(&sm); err != nil {
		return nil, fmt.Errorf("failed to encode metric to bytes: %w", err)
	}
	return buf.Bytes(), nil
}
