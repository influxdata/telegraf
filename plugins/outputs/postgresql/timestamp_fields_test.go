package postgresql

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/config"
	"github.com/influxdata/telegraf/internal"
)

func TestTimestampFieldsIntegration(t *testing.T) {
	t.Setenv("TELEGRAF_TEST_TIMESTAMP_GLOB", "event_*")
	const timestampSettings = `
  [outputs.postgresql.timestamp_fields]
    "2006-01-02T15:04:05Z07:00" = ["event_at"]
    unix_ms = ["*_time"]
    unix_ns = ["received_at"]
`
	start := time.UnixMilli(1700000000123).UTC()
	event := time.Date(2024, time.May, 6, 0, 30, 0, 0, time.UTC)
	received := time.Unix(1700000000, 123456789).UTC()
	second := time.Unix(1, 0).UTC()

	type databaseCase struct {
		columns  string
		rejected []int
	}
	tests := []struct {
		name      string
		settings  string
		initError string
		fields    []MSI
		expected  []MSI
		database  *databaseCase
	}{
		{
			name:     "timestamp conversion",
			settings: timestampSettings,
			fields: []MSI{
				{
					"start_time":  "1700000000123",
					"end_time":    uint64(1700000000456),
					"event_at":    "2024-05-06T08:30:00+08:00",
					"received_at": int64(1700000000123456789),
					"value":       int64(42),
				},
				{"start_time": true, "event_at": "invalid", "value": int64(43)},
				{"start_time": "invalid"},
			},
			expected: []MSI{
				{
					"start_time":  start,
					"end_time":    time.UnixMilli(1700000000456).UTC(),
					"event_at":    event,
					"received_at": received,
					"value":       int64(42),
				},
				{"start_time": nil, "end_time": nil, "event_at": nil, "received_at": nil, "value": int64(43)},
				nil, // The only field is invalid, so the metric is skipped.
			},
		},
		{
			name: "multiple patterns and formats",
			settings: `
  [outputs.postgresql.timestamp_fields]
    unix_us = ["${TELEGRAF_TEST_TIMESTAMP_GLOB}", "queued_at"]
    unix_ms = ["start_*", "aux_*"]
    unix = ["created_at"]
`,
			fields: []MSI{{
				"aux_reading":      int64(1000),
				"queued_at":        int64(1000000),
				"start_time":       int64(1000),
				"event_start_time": int64(1000),
				"event_end_time":   float64(1.25),
				"created_at":       int64(1),
			}},
			expected: []MSI{{
				"aux_reading":      second,
				"queued_at":        second,
				"start_time":       second,
				"event_start_time": time.Unix(0, int64(time.Millisecond)).UTC(),
				"event_end_time":   time.Unix(0, 1250).UTC(),
				"created_at":       second,
			}},
		},
		{
			name:     "literal backslash and glob",
			settings: `  timestamp_fields = { unix_ms = ['path\time', "other*"] }`,
			fields:   []MSI{{`path\time`: int64(1000), "pathtime": int64(2000), "other_at": int64(3000)}},
			expected: []MSI{{`path\time`: second, "pathtime": int64(2000), "other_at": time.UnixMilli(3000).UTC()}},
		},
		{
			name: "JSONB fields",
			settings: `
  fields_as_jsonb = true
  [outputs.postgresql.timestamp_fields]
    unix_ms = ["event_time"]
`,
			initError: "fields_as_jsonb",
		},
		{
			name:      "invalid glob",
			settings:  `  timestamp_fields = { unix_ms = ["[", "event_*"] }`,
			initError: `"["`,
		},
		{
			name:      "empty format",
			settings:  `  timestamp_fields = { "" = ["event_time"] }`,
			initError: `"event_time"`,
		},
		{
			name:      "empty pattern list",
			settings:  `  timestamp_fields = { unix_ms = [] }`,
			initError: "requires at least one pattern",
		},
		{
			name:     "create table",
			settings: timestampSettings,
			database: &databaseCase{},
			fields: []MSI{
				{
					"start_time":  int64(1700000000123),
					"event_at":    "2024-05-06T08:30:00+08:00",
					"received_at": int64(1700000000123456789),
					"value":       int64(42),
				},
				{"start_time": "invalid", "value": int64(43)},
			},
			expected: []MSI{
				{"start_time": start, "event_at": event, "received_at": received.Truncate(time.Microsecond), "value": int64(42)},
				{"start_time": nil, "event_at": nil, "received_at": nil, "value": int64(43)},
			},
		},
		{
			name:     "existing timestamp columns",
			settings: timestampSettings,
			database: &databaseCase{columns: "time timestamp, start_time timestamp, event_at timestamp"},
			fields:   []MSI{{"start_time": int64(1700000000123), "event_at": "2024-05-06T08:30:00+08:00"}},
			expected: []MSI{{"start_time": start, "event_at": event}},
		},
		{
			name:     "required timestamp",
			settings: timestampSettings,
			database: &databaseCase{
				columns:  "time timestamp, start_time timestamptz NOT NULL, value bigint",
				rejected: []int{0, 1},
			},
			fields: []MSI{
				{"start_time": int64(1700000000123), "value": int64(1)},
				{"start_time": "invalid", "value": int64(2)},
			},
		},
	}

	// Bind the shared container to the parent so it outlives each database subtest.
	parent := t
	var database *PostgresqlTest
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.database != nil && testing.Short() {
				t.Skip("Skipping integration test in short mode")
			}

			c := config.NewConfig()
			require.NoError(t, c.LoadConfigData([]byte(`
[[outputs.postgresql]]
  connection = "dbname=telegraf_test"
`+tt.settings), config.EmptySourcePath))
			require.Len(t, c.Outputs, 1)
			p := c.Outputs[0].Output.(*Postgresql)
			if tt.database != nil {
				if database == nil {
					var err error
					database, err = newPostgresqlTest(parent)
					require.NoError(t, err)
				}
				p.Connection = database.Connection
			}
			if tt.initError != "" {
				require.ErrorContains(t, p.Init(), tt.initError)
				return
			}
			require.NoError(t, p.Init())

			metrics := make([]telegraf.Metric, len(tt.fields))
			for i, fields := range tt.fields {
				metrics[i] = newMetric(t, "", nil, fields)
			}
			if tt.database == nil {
				source := NewTableSource(p, p.Schema, t.Name())
				for _, m := range metrics {
					source.AddMetric(m)
				}
				for _, column := range source.FieldColumns() {
					if _, ok := tt.expected[0][column.Name].(time.Time); ok {
						require.Equal(t, PgTimestampWithTimeZone, column.Type)
					} else {
						require.Equal(t, PgBigInt, column.Type)
					}
				}
				require.Len(t, tt.expected, len(metrics))
				for i, expected := range tt.expected {
					if expected == nil {
						continue
					}
					expected["time"] = metrics[i].Time().UTC()
					require.Equal(t, expected, nextSrcRow(source))
				}
				require.False(t, source.Next())
				for i, m := range metrics {
					require.Equal(t, tt.expected[i] == nil, source.skipped[i])
					require.Equal(t, tt.fields[i], m.Fields())
				}
				return
			}

			require.NoError(t, p.Connect())
			t.Cleanup(func() { require.NoError(t, p.Close()) })
			table := pgx.Identifier{t.Name()}.Sanitize()
			if tt.database.columns != "" {
				_, err := p.db.Exec(ctx, "CREATE TABLE "+table+" ("+tt.database.columns+")")
				require.NoError(t, err)
			}
			err := p.Write(metrics)
			if len(tt.database.rejected) > 0 {
				var partial *internal.PartialWriteError
				require.ErrorAs(t, err, &partial)
				require.Empty(t, partial.MetricsAccept)
				require.Equal(t, tt.database.rejected, partial.MetricsReject)
			} else {
				require.NoError(t, err)
			}
			if tt.database.columns == "" {
				var columnType string
				err = p.db.QueryRow(ctx, "SELECT pg_typeof(start_time)::text FROM "+table+" LIMIT 1").Scan(&columnType)
				require.NoError(t, err)
				require.Equal(t, PgTimestampWithTimeZone, columnType)
			}
			rows := dbTableDump(t, p.db, "")
			for _, row := range rows {
				for name, value := range row {
					if timestamp, ok := value.(time.Time); ok {
						row[name] = timestamp.UTC()
					}
				}
			}
			for i, expected := range tt.expected {
				expected["time"] = metrics[i].Time().UTC().Truncate(time.Microsecond)
			}
			require.ElementsMatch(t, tt.expected, rows)
		})
	}
}
