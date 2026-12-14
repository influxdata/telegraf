package postgresql

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/config"
	"github.com/influxdata/telegraf/internal"
	"github.com/influxdata/telegraf/testutil"
)

func loadTimestampFieldsConfig(t *testing.T, settings string) *Postgresql {
	t.Helper()

	c := config.NewConfig()
	require.NoError(t, c.LoadConfigData([]byte(`
[[outputs.postgresql]]
  connection = "dbname=telegraf_test"
`+settings), config.EmptySourcePath))
	require.Len(t, c.Outputs, 1)
	return c.Outputs[0].Output.(*Postgresql)
}

func TestTimestampFields(t *testing.T) {
	p := loadTimestampFieldsConfig(t, `
  [outputs.postgresql.timestamp_fields]
    "2006-01-02T15:04:05Z07:00" = ["event_time"]
    unix_ms = ["*_time"]
    unix_ns = ["received_at"]
`)
	logger := &testutil.CaptureLogger{}
	p.Logger = logger
	require.NoError(t, p.Init())

	good := newMetric(t, "", nil, MSI{
		"start_time":  "1700000000123",
		"end_time":    uint64(1700000000456),
		"event_time":  "2024-05-06T08:30:00+08:00",
		"received_at": int64(1700000000123456789),
		"value":       int64(42),
	})
	bad := newMetric(t, "", nil, MSI{
		"start_time": true,
		"event_time": "invalid",
		"value":      int64(43),
	})
	invalid := newMetric(t, "", nil, MSI{"start_time": "invalid"})
	source := NewTableSources(p, []telegraf.Metric{good, bad, invalid})[tableKey{p.Schema, t.Name()}]

	for _, column := range source.FieldColumns() {
		if column.Name == "value" {
			require.Equal(t, PgBigInt, column.Type)
		} else {
			require.Equal(t, PgTimestampWithTimeZone, column.Type)
		}
	}
	require.Equal(t, MSI{
		"time":        good.Time().UTC(),
		"start_time":  time.Unix(1700000000, 123000000).UTC(),
		"end_time":    time.Unix(1700000000, 456000000).UTC(),
		"event_time":  time.Date(2024, time.May, 6, 0, 30, 0, 0, time.UTC),
		"received_at": time.Unix(1700000000, 123456789).UTC(),
		"value":       int64(42),
	}, nextSrcRow(source))
	require.Equal(t, MSI{
		"time": bad.Time().UTC(), "value": int64(43),
		"start_time": nil, "end_time": nil, "event_time": nil, "received_at": nil,
	}, nextSrcRow(source))
	require.False(t, source.Next())
	require.True(t, source.skipped[2])
	require.Len(t, logger.Warnings(), 3)
	value, ok := good.GetField("start_time")
	require.True(t, ok)
	require.Equal(t, "1700000000123", value)
}

func TestTimestampFieldsMatchOrder(t *testing.T) {
	t.Setenv("TELEGRAF_TEST_TIMESTAMP_GLOB", "event_*")
	p := loadTimestampFieldsConfig(t, `
  [outputs.postgresql.timestamp_fields]
    unix_us = ["${TELEGRAF_TEST_TIMESTAMP_GLOB}", "queued_at"]
    unix_ms = ["*_time", "aux_*"]
    unix_ns = ["*"]
    unix = ["event_end_time", "created_at"]
`)
	logger := &testutil.CaptureLogger{}
	p.Logger = logger
	require.NoError(t, p.Init())

	m := newMetric(t, "", nil, MSI{
		"aux_reading":      int64(1000),
		"queued_at":        int64(1000000),
		"start_time":       int64(1000),
		"event_start_time": int64(1000),
		"event_end_time":   float64(1.25),
		"created_at":       int64(1000000000),
	})
	source := NewTableSources(p, []telegraf.Metric{m})[tableKey{p.Schema, t.Name()}]
	second := time.Unix(1, 0).UTC()
	require.Equal(t, MSI{
		"time":             m.Time().UTC(),
		"aux_reading":      second,
		"queued_at":        second,
		"start_time":       second,
		"event_start_time": time.Unix(0, int64(time.Millisecond)).UTC(),
		"event_end_time":   time.Unix(0, 1250).UTC(),
		"created_at":       second,
	}, nextSrcRow(source))
	require.Empty(t, logger.Warnings())
}

func TestTimestampFieldsExactBackslashName(t *testing.T) {
	p := loadTimestampFieldsConfig(t, `
  [outputs.postgresql.timestamp_fields]
    unix_ms = ['path\time', "other*"]
`)
	require.NoError(t, p.Init())

	m := newMetric(t, "", nil, MSI{
		`path\time`: int64(1000),
		"pathtime":  int64(2000),
		"other_at":  int64(3000),
	})
	source := NewTableSources(p, []telegraf.Metric{m})[tableKey{p.Schema, t.Name()}]
	require.Equal(t, MSI{
		"time":      m.Time().UTC(),
		`path\time`: time.UnixMilli(1000).UTC(),
		"pathtime":  int64(2000),
		"other_at":  time.UnixMilli(3000).UTC(),
	}, nextSrcRow(source))
}

func TestTimestampFieldsInvalidConfig(t *testing.T) {
	for _, tt := range []struct {
		name     string
		settings string
		message  string
	}{
		{
			name: "JSONB fields",
			settings: `
  fields_as_jsonb = true
  [outputs.postgresql.timestamp_fields]
    unix_ms = ["event_time"]
`,
			message: "fields_as_jsonb",
		},
		{
			name: "invalid glob",
			settings: `
  [outputs.postgresql.timestamp_fields]
    unix_ms = ["[", "event_*"]
`,
			message: `"["`,
		},
		{
			name: "empty format",
			settings: `
  [outputs.postgresql.timestamp_fields]
    "" = ["event_time"]
`,
			message: `"event_time"`,
		},
		{
			name: "empty pattern list",
			settings: `
  [outputs.postgresql.timestamp_fields]
    unix_ms = []
`,
			message: "requires at least one pattern",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := loadTimestampFieldsConfig(t, tt.settings)
			require.ErrorContains(t, p.Init(), tt.message)
		})
	}
}

func TestTimestampFieldsIntegration(t *testing.T) {
	p, err := newPostgresqlTest(t)
	require.NoError(t, err)
	p.TimestampFields = timestampFieldRules{
		{Format: time.RFC3339, Patterns: []string{"event_time"}},
		{Format: "unix_ms", Patterns: []string{"*_time"}},
		{Format: "unix_ns", Patterns: []string{"received_at"}},
	}
	p.ColumnNameLenLimit = maxIdentifierLength
	require.NoError(t, p.Init())
	require.NoError(t, p.Connect())
	t.Cleanup(func() { require.NoError(t, p.Close()) })

	auto := newMetric(t, "", nil, MSI{
		"start_time":  int64(1700000000123),
		"event_time":  "2024-05-06T08:30:00+08:00",
		"received_at": int64(1700000000123456789),
		"value":       int64(42),
	})
	bad := newMetric(t, "", nil, MSI{"start_time": "invalid", "value": int64(43)})
	require.NoError(t, p.Write([]telegraf.Metric{auto, bad}))
	rows := dbTableDump(t, p.db, "")
	require.Len(t, rows, 2)
	for _, row := range rows {
		for _, field := range []string{"start_time", "event_time", "received_at"} {
			if value, ok := row[field].(time.Time); ok {
				row[field] = value.UTC()
			}
		}
	}
	require.Contains(t, rows, MSI{
		"time":        auto.Time().UTC().Truncate(time.Microsecond),
		"start_time":  time.Unix(1700000000, 123000000).UTC(),
		"event_time":  time.Date(2024, time.May, 6, 0, 30, 0, 0, time.UTC),
		"received_at": time.Unix(1700000000, 123456000).UTC(),
		"value":       int64(42),
	})
	require.Contains(t, rows, MSI{
		"time": bad.Time().UTC().Truncate(time.Microsecond), "value": int64(43),
		"start_time": nil, "event_time": nil, "received_at": nil,
	})
	var columnType string
	autoTable := pgx.Identifier{auto.Name()}.Sanitize()
	err = p.db.QueryRow(ctx, `SELECT pg_typeof(start_time)::text FROM `+autoTable+` LIMIT 1`).Scan(&columnType)
	require.NoError(t, err)
	require.Equal(t, PgTimestampWithTimeZone, columnType)

	m := newMetric(t, "_existing", nil, MSI{
		"start_time": int64(1700000000123),
		"event_time": "2024-05-06T08:30:00+08:00",
	})
	existing := pgx.Identifier{m.Name()}.Sanitize()
	_, err = p.db.Exec(ctx, `CREATE TABLE `+existing+` (time timestamp, start_time timestamp, event_time timestamp)`)
	require.NoError(t, err)
	require.NoError(t, p.Write([]telegraf.Metric{m}))
	rows = dbTableDump(t, p.db, "_existing")
	require.Len(t, rows, 1)
	require.Equal(t, time.Unix(1700000000, 123000000).UTC(), rows[0]["start_time"])
	require.Equal(t, time.Date(2024, time.May, 6, 0, 30, 0, 0, time.UTC), rows[0]["event_time"])

	t.Run("required", func(t *testing.T) {
		valid := newMetric(t, "", nil, MSI{"start_time": int64(1700000000123), "value": int64(1)})
		table := pgx.Identifier{valid.Name()}.Sanitize()
		_, err := p.db.Exec(ctx, `CREATE TABLE `+table+` (time timestamp, start_time timestamptz NOT NULL, value bigint)`)
		require.NoError(t, err)
		err = p.Write([]telegraf.Metric{
			valid,
			newMetric(t, "", nil, MSI{"start_time": "invalid", "value": int64(2)}),
			newMetric(t, "", nil, MSI{"value": int64(3)}),
		})
		var partial *internal.PartialWriteError
		require.ErrorAs(t, err, &partial)
		require.Equal(t, []int{0}, partial.MetricsAccept)
		require.Equal(t, []int{1, 2}, partial.MetricsReject)
		rows := dbTableDump(t, p.db, "")
		require.Len(t, rows, 1)
		require.Equal(t, int64(1), rows[0]["value"])
	})

	m = newMetric(t, "_incompatible", nil, MSI{"start_time": int64(1700000000123)})
	incompatible := pgx.Identifier{m.Name()}.Sanitize()
	_, err = p.db.Exec(ctx, `CREATE TABLE `+incompatible+` (time timestamp, start_time text)`)
	require.NoError(t, err)
	err = p.Write([]telegraf.Metric{m})
	require.ErrorContains(t, err, `timestamp field "start_time"`)
	require.ErrorContains(t, err, `type "text"`)
	require.Empty(t, dbTableDump(t, p.db, "_incompatible"))

	t.Run("clipped", func(t *testing.T) {
		clippedField := strings.Repeat("a", maxIdentifierLength)
		m := newMetric(t, "", nil, MSI{clippedField + "_time": int64(1700000000123)})
		table := pgx.Identifier{m.Name()}.Sanitize()
		_, err := p.db.Exec(ctx, `CREATE TABLE `+table+` (time timestamp, `+clippedField+` date)`)
		require.NoError(t, err)
		require.ErrorContains(t, p.Write([]telegraf.Metric{m}), `type "date"`)
		require.Empty(t, dbTableDump(t, p.db, ""))
	})
}
