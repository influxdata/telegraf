package metric

import (
	"fmt"
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/influxdata/telegraf"
)

type serializationBenchCase struct {
	name   string
	metric telegraf.Metric
}

func serializationBenchCases() []serializationBenchCase {
	ts := time.Unix(1700000000, 123456789)

	// Minimal metric with a single tag and field
	small := New(
		"cpu",
		map[string]string{"host": "localhost"},
		map[string]any{"value": 42.0},
		ts,
	)

	// Typical metric with a handful of tags and fields of all supported types
	typical := New(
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
		ts,
	)

	// Large metric with many tags and fields
	tags := make(map[string]string, 20)
	for i := range 20 {
		tags[fmt.Sprintf("tag_key_%02d", i)] = fmt.Sprintf("tag_value_%02d", i)
	}
	fields := make(map[string]any, 50)
	for i := range 50 {
		key := fmt.Sprintf("field_%02d", i)
		switch i % 5 {
		case 0:
			fields[key] = float64(i) * 1.5
		case 1:
			fields[key] = int64(i) * 1000
		case 2:
			fields[key] = uint64(i) * 1000
		case 3:
			fields[key] = fmt.Sprintf("string value %02d", i)
		case 4:
			fields[key] = i%2 == 0
		}
	}
	large := New("large", tags, fields, ts)

	tracking, _ := WithTracking(typical.Copy(), func(telegraf.DeliveryInfo) {})

	return []serializationBenchCase{
		{name: "small", metric: small},
		{name: "typical", metric: typical},
		{name: "large", metric: large},
		{name: "tracking", metric: tracking},
	}
}

func BenchmarkToBytes(b *testing.B) {
	for _, tt := range serializationBenchCases() {
		b.Run(tt.name, func(b *testing.B) {
			buf, err := ToBytes(tt.metric)
			require.NoError(b, err)

			b.ReportAllocs()
			for b.Loop() {
				//nolint:errcheck // Checked above, skip in hot loop
				ToBytes(tt.metric)
			}
			b.ReportMetric(float64(len(buf)), "bytes/metric")
		})
	}
}

func BenchmarkFromBytes(b *testing.B) {
	for _, tt := range serializationBenchCases() {
		b.Run(tt.name, func(b *testing.B) {
			buf, err := ToBytes(tt.metric)
			require.NoError(b, err)

			// Sanity-check the roundtrip before measuring
			m, err := FromBytes(buf)
			require.NoError(b, err)
			require.Equal(b, tt.metric.Name(), m.Name())
			require.Equal(b, tt.metric.Tags(), m.Tags())
			require.Equal(b, tt.metric.Fields(), m.Fields())
			require.Equal(b, tt.metric.Time(), m.Time())

			b.ReportAllocs()
			for b.Loop() {
				//nolint:errcheck // Checked above, skip in hot loop
				FromBytes(buf)
			}
			b.ReportMetric(float64(len(buf)), "bytes/metric")
		})
	}
}

func BenchmarkRoundtrip(b *testing.B) {
	for _, tt := range serializationBenchCases() {
		b.Run(tt.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				buf, err := ToBytes(tt.metric)
				if err != nil {
					b.Fatal(err)
				}
				if _, err := FromBytes(buf); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestRoundtrip(t *testing.T) {
	cases := serializationBenchCases()
	cases = append(cases,
		serializationBenchCase{
			name: "edge values",
			metric: New(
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
			),
		},
		serializationBenchCase{
			name:   "no tags no fields",
			metric: New("empty", nil, nil, time.Unix(0, 0).UTC(), telegraf.Counter),
		},
		serializationBenchCase{
			name:   "zero time",
			metric: New("zero", map[string]string{"a": "b"}, map[string]any{"v": 1.0}, time.Time{}),
		},
		serializationBenchCase{
			name:   "sub-minute zone offset",
			metric: New("lmt", nil, map[string]any{"v": 1.0}, time.Date(1850, 1, 1, 0, 0, 0, 0, time.FixedZone("LMT", 3208))),
		},
	)

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			var tid telegraf.TrackingID
			input := tt.metric
			if tm, ok := input.(telegraf.TrackingMetric); ok {
				tid = tm.TrackingID()
				input = tm.Unwrap()
			}

			// Reference: what the gob roundtrip produces
			v1Buf, err := ToBytesV1(tt.metric)
			require.NoError(t, err)
			require.NotEqual(t, binaryMagic, v1Buf[0], "gob stream must never start with the binary magic")
			v1Metric, err := FromBytesV1(v1Buf)
			require.NoError(t, err)
			v1Metric = unwrapTracking(t, v1Metric, tid)

			buf, err := ToBytes(tt.metric)
			require.NoError(t, err)
			require.Equal(t, binaryMagic, buf[0])
			require.Equal(t, len(buf), cap(buf), "size pre-computation must be exact")

			decoded, err := FromBytes(buf)
			require.NoError(t, err)
			actual := unwrapTracking(t, decoded, tid).(*metric)

			// Strict deep equality with the gob result, including the dynamic
			// type of field values and the location of the timestamp.
			require.True(t, reflect.DeepEqual(v1Metric, actual), "differs from gob result")

			// Data serialized by the old version must still be decodable
			compat, err := FromBytes(v1Buf)
			require.NoError(t, err)
			require.True(t, reflect.DeepEqual(v1Metric, unwrapTracking(t, compat, tid)), "decoding V1 data differs")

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

			// Truncated input must error out, never panic
			for i := range len(buf) {
				_, err := FromBytes(buf[:i])
				require.Error(t, err, "truncated at %d", i)
			}
		})
	}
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
	buf, err := ToBytes(m)
	require.NoError(t, err)
	actual, err := FromBytes(buf)
	require.NoError(t, err)
	require.Equal(t, math.Float64bits(math.NaN()), math.Float64bits(actual.FieldList()[0].Value.(float64)))
}

func TestSkipTracking(t *testing.T) {
	m, _ := WithTracking(New("cpu", nil, map[string]any{"v": 1.0}, time.Unix(0, 0)), func(telegraf.DeliveryInfo) {})
	buf, err := ToBytes(m)
	require.NoError(t, err)

	// Simulate data from a previous Telegraf instance
	mu.Lock()
	delete(trackingStore, m.(telegraf.TrackingMetric).TrackingID())
	mu.Unlock()

	_, err = FromBytes(buf)
	require.ErrorIs(t, err, ErrSkipTracking)
}

func BenchmarkToBytesV1(b *testing.B) {
	for _, tt := range serializationBenchCases() {
		b.Run(tt.name, func(b *testing.B) {
			buf, err := ToBytesV1(tt.metric)
			require.NoError(b, err)

			b.ReportAllocs()
			for b.Loop() {
				//nolint:errcheck // Checked above, skip in hot loop
				ToBytesV1(tt.metric)
			}
			b.ReportMetric(float64(len(buf)), "bytes/metric")
		})
	}
}

func BenchmarkFromBytesV1(b *testing.B) {
	for _, tt := range serializationBenchCases() {
		b.Run(tt.name, func(b *testing.B) {
			buf, err := ToBytesV1(tt.metric)
			require.NoError(b, err)

			b.ReportAllocs()
			for b.Loop() {
				//nolint:errcheck // Checked above, skip in hot loop
				FromBytesV1(buf)
			}
			b.ReportMetric(float64(len(buf)), "bytes/metric")
		})
	}
}
