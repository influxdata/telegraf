package models

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/metric"
	"github.com/influxdata/telegraf/testutil"
)

func TestRunningAggregatorAdd(t *testing.T) {
	a := &mockAggregator{}
	ra := NewRunningAggregator(a, &AggregatorConfig{
		Name: "TestRunningAggregator",
		Filter: Filter{
			NamePass: []string{"*"},
		},
		Period: time.Millisecond * 500,
	})
	require.NoError(t, ra.Config.Filter.Compile())
	acc := testutil.Accumulator{}

	now := time.Now()
	ra.UpdateWindow(now, now.Add(ra.Config.Period))

	m := metric.New("RITest",
		map[string]string{},
		map[string]any{
			"value": int64(101),
		},
		time.Now().Add(time.Millisecond*150),
		telegraf.Untyped)
	require.False(t, ra.Add(m))
	ra.Push(&acc)

	require.Len(t, acc.Metrics, 1)
	require.Equal(t, int64(101), acc.Metrics[0].Fields["sum"])
}

func TestRunningAggregatorAddMetricsOutsideCurrentPeriod(t *testing.T) {
	a := &mockAggregator{}
	ra := NewRunningAggregator(a, &AggregatorConfig{
		Name: "TestRunningAggregator",
		Filter: Filter{
			NamePass: []string{"*"},
		},
		Period: time.Millisecond * 500,
	})
	require.NoError(t, ra.Config.Filter.Compile())
	acc := testutil.Accumulator{}
	now := time.Now()
	ra.UpdateWindow(now, now.Add(ra.Config.Period))

	m := metric.New("RITest",
		map[string]string{},
		map[string]any{
			"value": int64(101),
		},
		now.Add(-time.Hour),
		telegraf.Untyped,
	)
	require.False(t, ra.Add(m))

	// metric after current period
	m = metric.New("RITest",
		map[string]string{},
		map[string]any{
			"value": int64(101),
		},
		now.Add(time.Hour),
		telegraf.Untyped,
	)
	require.False(t, ra.Add(m))

	// "now" metric
	m = metric.New("RITest",
		map[string]string{},
		map[string]any{
			"value": int64(101),
		},
		time.Now().Add(time.Millisecond*50),
		telegraf.Untyped)
	require.False(t, ra.Add(m))

	ra.Push(&acc)
	require.Len(t, acc.Metrics, 1)
	require.Equal(t, int64(101), acc.Metrics[0].Fields["sum"])
}

func TestRunningAggregatorAddMetricsOutsideCurrentPeriodWithGrace(t *testing.T) {
	a := &mockAggregator{}
	ra := NewRunningAggregator(a, &AggregatorConfig{
		Name: "TestRunningAggregator",
		Filter: Filter{
			NamePass: []string{"*"},
		},
		Period: time.Millisecond * 1500,
		Grace:  time.Millisecond * 500,
	})
	require.NoError(t, ra.Config.Filter.Compile())
	acc := testutil.Accumulator{}
	now := time.Now()
	ra.UpdateWindow(now, now.Add(ra.Config.Period))

	m := metric.New("RITest",
		map[string]string{},
		map[string]any{
			"value": int64(101),
		},
		now.Add(-time.Hour),
		telegraf.Untyped,
	)
	require.False(t, ra.Add(m))

	// metric before current period (late)
	m = metric.New("RITest",
		map[string]string{},
		map[string]any{
			"value": int64(100),
		},
		now.Add(-time.Millisecond*1000),
		telegraf.Untyped,
	)
	require.False(t, ra.Add(m))

	// metric before current period, but within grace period (late)
	m = metric.New("RITest",
		map[string]string{},
		map[string]any{
			"value": int64(102),
		},
		now.Add(-time.Millisecond*200),
		telegraf.Untyped,
	)
	require.False(t, ra.Add(m))

	// "now" metric
	m = metric.New("RITest",
		map[string]string{},
		map[string]any{
			"value": int64(101),
		},
		time.Now().Add(time.Millisecond*50),
		telegraf.Untyped)
	require.False(t, ra.Add(m))

	ra.Push(&acc)
	require.Len(t, acc.Metrics, 1)
	require.Equal(t, int64(203), acc.Metrics[0].Fields["sum"])
}

func TestRunningAggregatorAddAndPushOnePeriod(t *testing.T) {
	a := &mockAggregator{}
	ra := NewRunningAggregator(a, &AggregatorConfig{
		Name: "TestRunningAggregator",
		Filter: Filter{
			NamePass: []string{"*"},
		},
		Period: time.Millisecond * 500,
	})
	require.NoError(t, ra.Config.Filter.Compile())
	acc := testutil.Accumulator{}

	now := time.Now()
	ra.UpdateWindow(now, now.Add(ra.Config.Period))

	m := metric.New("RITest",
		map[string]string{},
		map[string]any{
			"value": int64(101),
		},
		time.Now().Add(time.Millisecond*100),
		telegraf.Untyped)
	require.False(t, ra.Add(m))

	ra.Push(&acc)

	acc.AssertContainsFields(t, "TestMetric", map[string]any{"sum": int64(101)})
}

func TestRunningAggregatorAddDropOriginal(t *testing.T) {
	ra := NewRunningAggregator(&mockAggregator{}, &AggregatorConfig{
		Name: "TestRunningAggregator",
		Filter: Filter{
			NamePass: []string{"RI*"},
		},
		DropOriginal: true,
	})
	require.NoError(t, ra.Config.Filter.Compile())

	now := time.Now()
	ra.UpdateWindow(now, now.Add(ra.Config.Period))

	m := metric.New("RITest",
		map[string]string{},
		map[string]any{
			"value": int64(101),
		},
		now,
		telegraf.Untyped)
	require.True(t, ra.Add(m))

	// this metric name doesn't match the filter, so Add will return false
	m2 := metric.New("foobar",
		map[string]string{},
		map[string]any{
			"value": int64(101),
		},
		now,
		telegraf.Untyped)
	require.False(t, ra.Add(m2))
}

func TestRunningAggregatorAddDropOriginalOutsideWindow(t *testing.T) {
	now := time.Now()
	tests := []struct {
		name             string
		timestamp        time.Time
		keepUnaggregated bool
		dropped          bool
		sum              int64
	}{
		{
			name:      "before window is dropped by default",
			timestamp: now.Add(-time.Hour),
			dropped:   true,
		},
		{
			name:      "after window is dropped by default",
			timestamp: now.Add(time.Hour),
			dropped:   true,
		},
		{
			name:             "before window is kept",
			timestamp:        now.Add(-time.Hour),
			keepUnaggregated: true,
		},
		{
			name:             "after window is kept",
			timestamp:        now.Add(time.Hour),
			keepUnaggregated: true,
		},
		{
			name:             "inside window is aggregated and dropped",
			timestamp:        now.Add(time.Second),
			keepUnaggregated: true,
			dropped:          true,
			sum:              101,
		},
		{
			name:             "inside grace period is aggregated and dropped",
			timestamp:        now.Add(-time.Second),
			keepUnaggregated: true,
			dropped:          true,
			sum:              101,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := &mockAggregator{}
			ra := NewRunningAggregator(a, &AggregatorConfig{
				Name:             "TestRunningAggregator",
				DropOriginal:     true,
				KeepUnaggregated: tt.keepUnaggregated,
				Period:           10 * time.Second,
				Grace:            5 * time.Second,
			})
			require.NoError(t, ra.Config.Filter.Compile())
			ra.UpdateWindow(now, now.Add(ra.Config.Period))

			m := metric.New("RITest",
				map[string]string{},
				map[string]any{"value": int64(101)},
				tt.timestamp,
			)
			require.Equal(t, tt.dropped, ra.Add(m))
			require.Equal(t, tt.sum, a.sum)
		})
	}
}

func TestRunningAggregatorAddDoesNotModifyMetric(t *testing.T) {
	ra := NewRunningAggregator(&mockAggregator{}, &AggregatorConfig{
		Name: "TestRunningAggregator",
		Filter: Filter{
			FieldInclude: []string{"a"},
		},
		DropOriginal: true,
	})
	require.NoError(t, ra.Config.Filter.Compile())

	now := time.Now()

	m := metric.New(
		"cpu",
		map[string]string{},
		map[string]any{
			"a": int64(42),
			"b": int64(42),
		},
		now)
	expected := m.Copy()
	ra.Add(m)

	testutil.RequireMetricEqual(t, expected, m)
}

func TestRunningAggregatorPushResetsWindowOnLargeForwardJump(t *testing.T) {
	// Regression guard for PR #16375: the drift safeguard must reset the
	// window when the wall clock is beyond the expected window, such as
	// after hibernation.
	ra := NewRunningAggregator(&mockAggregator{}, &AggregatorConfig{
		Name:   "TestRunningAggregator",
		Filter: Filter{NamePass: []string{"*"}},
		Period: 10 * time.Second,
	})
	require.NoError(t, ra.Config.Filter.Compile())
	acc := testutil.Accumulator{}

	staleEnd := time.Now().Add(-2 * time.Minute)
	ra.UpdateWindow(staleEnd.Add(-ra.Config.Period), staleEnd)

	ra.Push(&acc)

	// After a reset the new window end lands in (now, now+period].
	require.WithinDuration(t, time.Now(), ra.EndPeriod(), ra.Config.Period)
}

type mockAggregator struct {
	sum int64
}

func (*mockAggregator) SampleConfig() string {
	return ""
}

func (t *mockAggregator) Reset() {
	t.sum = 0
}

func (t *mockAggregator) Push(acc telegraf.Accumulator) {
	acc.AddFields("TestMetric",
		map[string]any{"sum": t.sum},
		map[string]string{},
	)
}

func (t *mockAggregator) Add(in telegraf.Metric) {
	for _, v := range in.Fields() {
		if vi, ok := v.(int64); ok {
			t.sum += vi
		}
	}
}
