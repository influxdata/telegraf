package time_field

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/influxdata/telegraf/metric"
	"github.com/influxdata/telegraf/testutil"
)

func newTestPlugin(t *testing.T, p *TimeField) *TimeField {
	t.Helper()
	p.Log = testutil.Logger{}
	require.NoError(t, p.Init())
	return p
}

func TestParseRFC3339(t *testing.T) {
	p := newTestPlugin(t, &TimeField{
		Fields: []string{"created_at"},
		Format: time.RFC3339,
	})

	m := metric.New("events",
		map[string]string{},
		map[string]interface{}{
			"created_at": "2024-05-06T08:30:00+08:00",
			"other":      int64(1),
		},
		time.Now(),
	)

	out := p.Apply(m)
	require.Len(t, out, 1)

	v, ok := out[0].GetField("created_at")
	require.True(t, ok)
	tm, ok := v.(time.Time)
	require.True(t, ok, "expected time.Time, got %T", v)

	expected, err := time.Parse(time.RFC3339, "2024-05-06T08:30:00+08:00")
	require.NoError(t, err)
	require.True(t, expected.Equal(tm))

	other, ok := out[0].GetField("other")
	require.True(t, ok)
	require.Equal(t, int64(1), other)
}

func TestParseUnixSeconds(t *testing.T) {
	p := newTestPlugin(t, &TimeField{
		Fields: []string{"ts"},
		Format: "unix",
	})

	m := metric.New("e",
		nil,
		map[string]interface{}{"ts": int64(1715000000)},
		time.Now(),
	)

	out := p.Apply(m)
	require.Len(t, out, 1)
	v, _ := out[0].GetField("ts")
	tm, ok := v.(time.Time)
	require.True(t, ok)
	require.Equal(t, int64(1715000000), tm.Unix())
}

func TestParseUnixMillisString(t *testing.T) {
	p := newTestPlugin(t, &TimeField{
		Fields: []string{"ts"},
		Format: "unix_ms",
	})

	m := metric.New("e",
		nil,
		map[string]interface{}{"ts": "1715000000123"},
		time.Now(),
	)

	out := p.Apply(m)
	require.Len(t, out, 1)
	v, _ := out[0].GetField("ts")
	tm, ok := v.(time.Time)
	require.True(t, ok)
	require.Equal(t, int64(1715000000123)*int64(time.Millisecond), tm.UnixNano())
}

func TestGlobMatch(t *testing.T) {
	p := newTestPlugin(t, &TimeField{
		Fields: []string{"*_at"},
		Format: time.RFC3339,
	})

	m := metric.New("e",
		nil,
		map[string]interface{}{
			"created_at": "2024-05-06T08:30:00Z",
			"updated_at": "2024-05-06T09:00:00Z",
			"name":       "x",
		},
		time.Now(),
	)

	out := p.Apply(m)
	require.Len(t, out, 1)

	for _, key := range []string{"created_at", "updated_at"} {
		v, _ := out[0].GetField(key)
		_, ok := v.(time.Time)
		require.Truef(t, ok, "field %q expected time.Time, got %T", key, v)
	}
	v, _ := out[0].GetField("name")
	require.Equal(t, "x", v)
}

func TestGlobPrefixWildcard(t *testing.T) {
	// "m*_time" should match anything starting with m and ending with _time.
	p := newTestPlugin(t, &TimeField{
		Fields: []string{"m*_time"},
		Format: time.RFC3339,
	})

	m := metric.New("e",
		nil,
		map[string]interface{}{
			"maaa_time":   "2024-05-06T08:30:00Z",
			"m_time":      "2024-05-06T09:00:00Z",
			"main_time":   "2024-05-06T10:00:00Z",
			"other_time":  "2024-05-06T11:00:00Z", // must NOT match
			"m_timestamp": "2024-05-06T12:00:00Z", // must NOT match (suffix differs)
		},
		time.Now(),
	)

	out := p.Apply(m)
	require.Len(t, out, 1)

	for _, key := range []string{"maaa_time", "m_time", "main_time"} {
		v, _ := out[0].GetField(key)
		_, ok := v.(time.Time)
		require.Truef(t, ok, "%s expected time.Time, got %T", key, v)
	}
	for _, key := range []string{"other_time", "m_timestamp"} {
		v, _ := out[0].GetField(key)
		_, ok := v.(time.Time)
		require.Falsef(t, ok, "%s should NOT have been converted (got %T)", key, v)
	}
}

func TestOnErrorDropField(t *testing.T) {
	p := newTestPlugin(t, &TimeField{
		Fields: []string{"ts"},
		Format: time.RFC3339,
	})

	m := metric.New("e",
		nil,
		map[string]interface{}{"ts": "not-a-date", "value": int64(1)},
		time.Now(),
	)

	out := p.Apply(m)
	require.Len(t, out, 1)
	_, ok := out[0].GetField("ts")
	require.False(t, ok)
	v, _ := out[0].GetField("value")
	require.Equal(t, int64(1), v)
}

func TestOnErrorDropMetric(t *testing.T) {
	p := newTestPlugin(t, &TimeField{
		Fields:  []string{"ts"},
		Format:  time.RFC3339,
		OnError: "drop_metric",
	})

	good := metric.New("e", nil,
		map[string]interface{}{"ts": "2024-05-06T08:30:00Z"}, time.Now())
	bad := metric.New("e", nil,
		map[string]interface{}{"ts": "garbage"}, time.Now())

	out := p.Apply(good, bad)
	require.Len(t, out, 1)
	v, _ := out[0].GetField("ts")
	_, ok := v.(time.Time)
	require.True(t, ok)
}

func TestOnErrorKeep(t *testing.T) {
	p := newTestPlugin(t, &TimeField{
		Fields:  []string{"ts"},
		Format:  time.RFC3339,
		OnError: "keep",
	})

	m := metric.New("e", nil,
		map[string]interface{}{"ts": "garbage"}, time.Now())

	out := p.Apply(m)
	require.Len(t, out, 1)
	v, _ := out[0].GetField("ts")
	require.Equal(t, "garbage", v)
}

func TestAlreadyTimeTimeIsLeftAlone(t *testing.T) {
	p := newTestPlugin(t, &TimeField{
		Fields: []string{"ts"},
		Format: time.RFC3339,
	})

	original := time.Date(2024, 5, 6, 8, 30, 0, 0, time.UTC)
	m := metric.New("e", nil,
		map[string]interface{}{"ts": original}, time.Now())

	out := p.Apply(m)
	require.Len(t, out, 1)
	v, _ := out[0].GetField("ts")
	tm, ok := v.(time.Time)
	require.True(t, ok)
	require.True(t, original.Equal(tm))
}

func TestInitErrors(t *testing.T) {
	require.Error(t, (&TimeField{Format: "x"}).Init())                    // empty fields
	require.Error(t, (&TimeField{Fields: []string{"a"}}).Init())          // empty format
	require.Error(t, (&TimeField{Fields: []string{"a"}, Format: "x", OnError: "bad"}).Init())
	require.Error(t, (&TimeField{Fields: []string{"a"}, Format: "x", Timezone: "Mars/Phobos"}).Init())

	// Mapping with empty fields/format is invalid.
	require.Error(t, (&TimeField{
		Mappings: []Mapping{{Name: "m", Format: "x"}},
	}).Init())
	require.Error(t, (&TimeField{
		Mappings: []Mapping{{Name: "m", Fields: []string{"a"}}},
	}).Init())

	// Neither top-level nor mappings is invalid.
	require.Error(t, (&TimeField{}).Init())
}

func TestMappingAndTopLevelCoexist(t *testing.T) {
	// Mapping handles the fields it lists; top-level handles anything else.
	p := newTestPlugin(t, &TimeField{
		Fields: []string{"ts"},
		Format: "unix_ns",
		Mappings: []Mapping{
			{
				Name:   "events",
				Fields: []string{"created_at", "updated_at"},
				Format: time.RFC3339,
			},
		},
	})

	events := metric.New("events", nil,
		map[string]interface{}{
			"created_at": "2024-05-06T08:30:00Z",
			"updated_at": "2024-05-06T09:00:00Z",
			"ts":         int64(1715000000123456789),
		},
		time.Now(),
	)
	other := metric.New("other", nil,
		map[string]interface{}{
			"ts":         int64(1715000000123456789),
			"created_at": "ignored", // top-level rule doesn't list this
		},
		time.Now(),
	)

	out := p.Apply(events, other)
	require.Len(t, out, 2)

	// events: mapping handles created_at/updated_at, top-level handles ts.
	for _, key := range []string{"created_at", "updated_at", "ts"} {
		v, ok := out[0].GetField(key)
		require.True(t, ok, "field %q missing", key)
		_, ok = v.(time.Time)
		require.Truef(t, ok, "events.%s expected time.Time, got %T", key, v)
	}

	// other: no mapping matches → top-level handles ts; created_at untouched.
	v, _ := out[1].GetField("ts")
	_, ok := v.(time.Time)
	require.True(t, ok)
	v, _ = out[1].GetField("created_at")
	require.Equal(t, "ignored", v)
}

func TestTopLevelDoesNotRetryMappingClaimedField(t *testing.T) {
	// A field listed by a matching mapping is off-limits for the top-level
	// rule, even when the mapping kept the original value because parsing
	// failed.
	p := newTestPlugin(t, &TimeField{
		Fields:  []string{"created_at"},
		Format:  time.RFC3339, // would succeed if it ran
		OnError: "keep",
		Mappings: []Mapping{
			{
				Name:   "events",
				Fields: []string{"created_at"},
				Format: "unix_ms", // wrong format → parse fails, kept as string
			},
		},
	})

	m := metric.New("events", nil,
		map[string]interface{}{"created_at": "2024-05-06T08:30:00Z"},
		time.Now(),
	)

	out := p.Apply(m)
	require.Len(t, out, 1)
	v, _ := out[0].GetField("created_at")
	require.Equal(t, "2024-05-06T08:30:00Z", v, "top-level must not retry a mapping-claimed field")
}

func TestMappingsRouteByMetricName(t *testing.T) {
	p := newTestPlugin(t, &TimeField{
		Mappings: []Mapping{
			{
				Name:   "events",
				Fields: []string{"created_at", "updated_at"},
				Format: time.RFC3339,
			},
			{
				Name:   "sessions",
				Fields: []string{"start_time"},
				Format: "unix_ms",
			},
		},
	})

	events := metric.New("events", nil,
		map[string]interface{}{
			"created_at": "2024-05-06T08:30:00Z",
			"updated_at": "2024-05-06T09:00:00Z",
			"start_time": "2024-05-06T07:00:00Z", // wrong measurement; must NOT be touched
		},
		time.Now(),
	)
	sessions := metric.New("sessions", nil,
		map[string]interface{}{
			"start_time": int64(1715000000123),
			"created_at": "2024-05-06T08:30:00Z", // wrong measurement; must NOT be touched
		},
		time.Now(),
	)
	other := metric.New("other", nil,
		map[string]interface{}{"created_at": "2024-05-06T08:30:00Z"},
		time.Now(),
	)

	out := p.Apply(events, sessions, other)
	require.Len(t, out, 3)

	// events: created_at + updated_at converted, start_time left as string.
	for _, key := range []string{"created_at", "updated_at"} {
		v, _ := out[0].GetField(key)
		_, ok := v.(time.Time)
		require.Truef(t, ok, "events.%s expected time.Time, got %T", key, v)
	}
	v, _ := out[0].GetField("start_time")
	require.Equal(t, "2024-05-06T07:00:00Z", v)

	// sessions: start_time converted, created_at left as string.
	v, _ = out[1].GetField("start_time")
	tm, ok := v.(time.Time)
	require.True(t, ok)
	require.Equal(t, int64(1715000000123)*int64(time.Millisecond), tm.UnixNano())
	v, _ = out[1].GetField("created_at")
	require.Equal(t, "2024-05-06T08:30:00Z", v)

	// other: no mapping matches, passes through untouched.
	v, _ = out[2].GetField("created_at")
	require.Equal(t, "2024-05-06T08:30:00Z", v)
}

func TestMappingNameGlobAndEmptyMatchesAll(t *testing.T) {
	p := newTestPlugin(t, &TimeField{
		Mappings: []Mapping{
			{
				Name:   "audit_*",
				Fields: []string{"ts"},
				Format: "unix",
			},
			{
				// Empty Name acts as a catch-all.
				Fields: []string{"created_at"},
				Format: time.RFC3339,
			},
		},
	})

	auditLogin := metric.New("audit_login", nil,
		map[string]interface{}{"ts": int64(1715000000)}, time.Now())
	events := metric.New("events", nil,
		map[string]interface{}{"created_at": "2024-05-06T08:30:00Z"}, time.Now())

	out := p.Apply(auditLogin, events)
	require.Len(t, out, 2)

	v, _ := out[0].GetField("ts")
	_, ok := v.(time.Time)
	require.True(t, ok)

	v, _ = out[1].GetField("created_at")
	_, ok = v.(time.Time)
	require.True(t, ok)
}

func TestMultipleMappingsApplyToSameMetric(t *testing.T) {
	// Two mappings both target the "events" metric but cover different
	// fields with different source formats. Both should run.
	p := newTestPlugin(t, &TimeField{
		Mappings: []Mapping{
			{
				Name:   "events",
				Fields: []string{"created_at"},
				Format: time.RFC3339,
			},
			{
				Name:   "events",
				Fields: []string{"epoch_ms"},
				Format: "unix_ms",
			},
		},
	})

	m := metric.New("events", nil,
		map[string]interface{}{
			"created_at": "2024-05-06T08:30:00Z",
			"epoch_ms":   int64(1715000000123),
		},
		time.Now(),
	)

	out := p.Apply(m)
	require.Len(t, out, 1)
	for _, key := range []string{"created_at", "epoch_ms"} {
		v, _ := out[0].GetField(key)
		_, ok := v.(time.Time)
		require.Truef(t, ok, "field %q expected time.Time, got %T", key, v)
	}
}
