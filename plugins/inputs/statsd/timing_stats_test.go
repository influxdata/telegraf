package statsd

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/influxdata/telegraf/testutil"
)

func TestNoUnusedPercentileBuffer(t *testing.T) {
	s := newTestStatsd()
	s.aggregate(rawMetric{mtype: "ms", hash: "latency", field: defaultFieldName, floatvalue: 10})
	stats := s.timings["latency"].fields[defaultFieldName]
	require.Zero(t, cap(stats.perc))
	require.InDelta(t, 10, stats.median(), 0.001)
}

func TestIncludeStats(t *testing.T) {
	all := map[string]any{
		"count": int64(4), "lower": 1.0, "upper": 5.0, "mean": 3.0,
		"median": 3.0, "stddev": 2.0, "sum": 12.0,
	}
	for _, tt := range []struct {
		name     string
		include  []string
		expected map[string]any
	}{
		{"default", nil, all},
		{"empty", make([]string, 0), all},
		{"wildcard", []string{"count", "*"}, all},
		{"stddev without mean", []string{"stddev"}, map[string]any{"stddev": 2.0}},
		{"mean without stddev", []string{"mean", "mean"}, map[string]any{"mean": 3.0}},
		{"lower only", []string{"lower"}, map[string]any{"lower": 1.0}},
		{"upper only", []string{"upper"}, map[string]any{"upper": 5.0}},
		{"count and sum", []string{"count", "sum"}, map[string]any{"count": int64(4), "sum": 12.0}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newTestStatsd()
			s.IncludeStats = tt.include
			require.NoError(t, s.Init())
			parser, err := s.newGraphiteParser()
			require.NoError(t, err)
			for _, line := range []string{"latency:5|ms|@0.5", "latency:1|ms|@0.5"} {
				require.NoError(t, s.parseStatsdLine(parser, line))
			}
			acc := &testutil.Accumulator{}
			require.NoError(t, s.Gather(acc))
			require.Len(t, acc.Metrics, 1)
			require.Equal(t, tt.expected, acc.Metrics[0].Fields)
		})
	}
}

func TestIncludeStatsHistogram(t *testing.T) {
	s := newTestStatsd()
	s.IncludeStats = []string{"count"}
	s.Percentiles = []Number{90}
	s.FloatTimings = true
	s.Templates = []string{"measurement.field"}
	require.NoError(t, s.Init())
	parser, err := s.newGraphiteParser()
	require.NoError(t, err)

	// Retain the histogram across gathers. The percentile is independent of
	// include_stats, even when the median buffer is disabled.
	for i, line := range []string{"size.read:5|h", "size.read:1|h"} {
		require.NoError(t, s.parseStatsdLine(parser, line))
		acc := &testutil.Accumulator{}
		require.NoError(t, s.Gather(acc))
		require.Len(t, acc.Metrics, 1)
		require.Equal(t, map[string]any{"read_count": float64(i + 1), "read_90_percentile": 5.0}, acc.Metrics[0].Fields)
	}
	for _, timing := range s.timings {
		require.Zero(t, cap(timing.fields["read"].med))
	}
}

func TestIncludeStatsInvalid(t *testing.T) {
	for _, name := range []string{"", "m*", "max", "90_percentile"} {
		s := newTestStatsd()
		s.IncludeStats = []string{"*", name}
		require.ErrorContains(t, s.Init(), "invalid include_stats")
	}
}

func BenchmarkTimingStats(b *testing.B) {
	for _, tt := range []struct {
		name    string
		include []string
	}{
		{"all", nil},
		{"selected", []string{"count", "mean", "stddev", "sum"}},
	} {
		b.Run(tt.name, func(b *testing.B) {
			s := newTestStatsd()
			s.IncludeStats = tt.include
			s.DeleteTimings = true
			require.NoError(b, s.Init())
			acc := &testutil.NopAccumulator{}
			metrics := make([]rawMetric, 256)
			for i := range metrics {
				name := fmt.Sprintf("latency%d", i)
				metrics[i] = rawMetric{mtype: "ms", name: name, hash: name, field: defaultFieldName, floatvalue: float64(i)}
			}
			b.ReportAllocs()
			for b.Loop() {
				for _, m := range metrics {
					s.aggregate(m)
				}
				if err := s.Gather(acc); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
