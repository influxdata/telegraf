package postgresql

import (
	"context"
	"fmt"
	"math"
	"math/rand"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/tracelog"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/config"
	"github.com/influxdata/telegraf/internal"
	"github.com/influxdata/telegraf/metric"
	"github.com/influxdata/telegraf/models"
	"github.com/influxdata/telegraf/plugins/outputs/postgresql/sqltemplate"
	"github.com/influxdata/telegraf/plugins/outputs/postgresql/utils"
	"github.com/influxdata/telegraf/testutil"
)

type Log struct {
	level  tracelog.LogLevel
	format string
	args   []any
}

func (l Log) String() string {
	// We have to use Errorf() as Sprintf() doesn't allow usage of %w.
	return fmt.Errorf("%s: "+l.format, append([]any{l.level}, l.args...)...).Error()
}

// LogAccumulator is a log collector that satisfies telegraf.Logger.
type LogAccumulator struct {
	logs      []Log
	cond      *sync.Cond
	tb        testing.TB
	emitLevel tracelog.LogLevel
}

func NewLogAccumulator(tb testing.TB) *LogAccumulator {
	return &LogAccumulator{
		cond: sync.NewCond(&sync.Mutex{}),
		tb:   tb,
	}
}

func (la *LogAccumulator) Level() telegraf.LogLevel {
	switch la.emitLevel {
	case tracelog.LogLevelInfo:
		return telegraf.Info
	case tracelog.LogLevelWarn:
		return telegraf.Warn
	case tracelog.LogLevelError:
		return telegraf.Error
	case tracelog.LogLevelNone:
		return telegraf.None
	}
	return telegraf.Debug
}

// Unused
func (*LogAccumulator) AddAttribute(string, any) {}

func (la *LogAccumulator) append(level tracelog.LogLevel, format string, args []any) {
	la.tb.Helper()

	la.cond.L.Lock()
	log := Log{level, format, args}
	la.logs = append(la.logs, log)

	if la.emitLevel == 0 || log.level <= la.emitLevel {
		la.tb.Log(log.String())
	}

	la.cond.Broadcast()
	la.cond.L.Unlock()
}

func (la *LogAccumulator) HasLevel(level tracelog.LogLevel) bool {
	la.cond.L.Lock()
	defer la.cond.L.Unlock()
	for _, log := range la.logs {
		if log.level > 0 && log.level <= level {
			return true
		}
	}
	return false
}

func (la *LogAccumulator) WaitLen(n int) []Log {
	la.cond.L.Lock()
	defer la.cond.L.Unlock()
	for len(la.logs) < n {
		la.cond.Wait()
	}
	return la.logs[:]
}

// Waits for a specific query log from pgx to show up.
func (la *LogAccumulator) WaitFor(f func(l Log) bool, waitCommit bool) {
	la.cond.L.Lock()
	defer la.cond.L.Unlock()
	i := 0
	var commitPid uint32
	for {
		for ; i < len(la.logs); i++ {
			log := la.logs[i]
			if commitPid == 0 {
				if f(log) {
					if !waitCommit {
						return
					}
					commitPid = log.args[1].(MSI)["pid"].(uint32)
				}
			} else {
				if len(log.args) < 2 {
					continue
				}
				data, ok := log.args[1].(MSI)
				if !ok || data["pid"] != commitPid {
					continue
				}
				if log.args[0] == "Exec" && data["sql"] == "commit" {
					return
				} else if log.args[0] == "Exec" && data["sql"] == "rollback" {
					// transaction aborted, start looking for another match
					commitPid = 0
				} else if log.level == tracelog.LogLevelError {
					commitPid = 0
				}
			}
		}
		la.cond.Wait()
	}
}

func (la *LogAccumulator) WaitForQuery(str string, waitCommit bool) {
	la.WaitFor(func(log Log) bool {
		return log.format == "PG %s - %+v" &&
			(log.args[0].(string) == "Query" || log.args[0].(string) == "Exec") &&
			strings.Contains(log.args[1].(MSI)["sql"].(string), str)
	}, waitCommit)
}

func (la *LogAccumulator) WaitForCopy(tableName string, waitCommit bool) {
	la.WaitFor(func(log Log) bool {
		return log.format == "PG %s - %+v" &&
			log.args[0].(string) == "CopyFrom" &&
			log.args[1].(MSI)["tableName"].(pgx.Identifier)[1] == tableName
	}, waitCommit)
}

// Clear any stored logs.
// Do not run this while any WaitFor* operations are in progress.
func (la *LogAccumulator) Clear() {
	la.cond.L.Lock()
	if len(la.logs) > 0 {
		la.logs = nil
	}
	la.cond.L.Unlock()
}

func (la *LogAccumulator) Logs() []Log {
	la.cond.L.Lock()
	defer la.cond.L.Unlock()
	return la.logs[:]
}

func (la *LogAccumulator) Errorf(format string, args ...any) {
	la.tb.Helper()
	la.append(tracelog.LogLevelError, format, args)
}

func (la *LogAccumulator) Error(args ...any) {
	la.tb.Helper()
	la.append(tracelog.LogLevelError, "%v", args)
}

func (la *LogAccumulator) Warnf(format string, args ...any) {
	la.tb.Helper()
	la.append(tracelog.LogLevelWarn, format, args)
}

func (la *LogAccumulator) Warn(args ...any) {
	la.tb.Helper()
	la.append(tracelog.LogLevelWarn, "%v", args)
}

func (la *LogAccumulator) Infof(format string, args ...any) {
	la.tb.Helper()
	la.append(tracelog.LogLevelInfo, format, args)
}

func (la *LogAccumulator) Info(args ...any) {
	la.tb.Helper()
	la.append(tracelog.LogLevelInfo, "%v", args)
}

func (la *LogAccumulator) Debugf(format string, args ...any) {
	la.tb.Helper()
	la.append(tracelog.LogLevelDebug, format, args)
}

func (la *LogAccumulator) Debug(args ...any) {
	la.tb.Helper()
	la.append(tracelog.LogLevelDebug, "%v", args)
}

func (la *LogAccumulator) Tracef(format string, args ...any) {
	la.tb.Helper()
	la.append(tracelog.LogLevelDebug, format, args)
}

func (la *LogAccumulator) Trace(args ...any) {
	la.tb.Helper()
	la.append(tracelog.LogLevelDebug, "%v", args)
}

var ctx = context.Background()

type PostgresqlTest struct {
	*Postgresql
	Logger *LogAccumulator
}

func newPostgresqlTest(tb testing.TB) (*PostgresqlTest, error) {
	if testing.Short() {
		tb.Skip("Skipping integration test in short mode")
	}

	servicePort := "5432"
	username := "postgres"
	password := "postgres"
	testDatabaseName := "telegraf_test"

	container := testutil.Container{
		Image:        "postgres:alpine",
		ExposedPorts: []string{servicePort},
		Env: map[string]string{
			"POSTGRES_USER":     username,
			"POSTGRES_PASSWORD": password,
			"POSTGRES_DB":       "telegraf_test",
		},
		WaitingFor: wait.ForAll(
			// the database comes up twice, once right away, then again a second
			// time after the docker entrypoint starts configuration
			wait.ForLog("database system is ready to accept connections").WithOccurrence(2),
			wait.ForListeningPort(servicePort),
		),
	}
	tb.Cleanup(container.Terminate)

	if err := container.Start(); err != nil {
		return nil, fmt.Errorf("failed to start container: %w", err)
	}

	p := newPostgresql()
	connection := fmt.Sprintf(
		"host=%s port=%s user=%s password=%s dbname=%s",
		container.Address,
		container.Ports[servicePort],
		username,
		password,
		testDatabaseName,
	)
	p.Connection = config.NewSecret([]byte(connection))
	logger := NewLogAccumulator(tb)
	p.Logger = logger
	p.LogLevel = "debug"

	if err := p.Init(); err != nil {
		return nil, fmt.Errorf("failed to init plugin: %w", err)
	}

	pt := &PostgresqlTest{Postgresql: p}
	pt.Logger = logger

	return pt, nil
}

func TestPostgresqlConnectIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	p, err := newPostgresqlTest(t)
	require.NoError(t, err)
	require.NoError(t, p.Connect())
	require.EqualValues(t, 1, p.db.Stat().MaxConns())

	p, err = newPostgresqlTest(t)
	require.NoError(t, err)
	connection, err := p.Connection.Get()
	require.NoError(t, err)
	p.Connection = config.NewSecret([]byte(connection.String() + " pool_max_conns=2"))
	connection.Destroy()

	require.NoError(t, p.Init())
	require.NoError(t, p.Connect())
	require.EqualValues(t, 2, p.db.Stat().MaxConns())
}

func TestConnectionIssueAtStartup(t *testing.T) {
	// Test case for https://github.com/influxdata/telegraf/issues/14365
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	servicePort := "5432"
	username := "postgres"
	password := "postgres"
	testDatabaseName := "telegraf_test"

	container := testutil.Container{
		Image:        "postgres:alpine",
		ExposedPorts: []string{servicePort},
		Env: map[string]string{
			"POSTGRES_USER":     username,
			"POSTGRES_PASSWORD": password,
			"POSTGRES_DB":       "telegraf_test",
		},
		WaitingFor: wait.ForAll(
			// the database comes up twice, once right away, then again a second
			// time after the docker entrypoint starts configuration
			wait.ForLog("database system is ready to accept connections").WithOccurrence(2),
			wait.ForListeningPort(servicePort),
		),
	}
	require.NoError(t, container.Start(), "failed to start container")
	defer container.Terminate()

	// Pause the container for connectivity issues
	require.NoError(t, container.Pause())

	// Create a model to be able to use the startup retry strategy
	dsn := config.NewSecret([]byte(fmt.Sprintf(
		"host=%s port=%s user=%s password=%s dbname=%s  connect_timeout=1",
		container.Address,
		container.Ports[servicePort],
		username,
		password,
		testDatabaseName,
	)))
	defer dsn.Destroy()
	plugin := newPostgresql()
	plugin.Connection = dsn
	plugin.Logger = testutil.Logger{}
	plugin.LogLevel = "debug"
	model, err := models.NewRunningOutput(
		plugin,
		&models.OutputConfig{
			Name:                 "postgres",
			StartupErrorBehavior: "retry",
		},
		1000, 1000,
	)
	require.NoError(t, err)
	require.NoError(t, model.Init())

	// The connect call should succeed even though the table creation was not
	// successful due to the "retry" strategy
	require.NoError(t, model.Connect())

	// Writing the metrics in this state should fail because we are not fully
	// started up
	metrics := testutil.MockMetrics()
	for _, m := range metrics {
		model.AddMetric(m)
	}
	require.ErrorIs(t, model.WriteBatch(), internal.ErrNotConnected)

	// Unpause the container, now writes should succeed
	require.NoError(t, container.Resume())
	require.NoError(t, model.WriteBatch())
	model.Close()
}

func newMetric(
	t *testing.T,
	suffix string,
	tags map[string]string,
	fields map[string]any,
) telegraf.Metric {
	return metric.New(t.Name()+suffix, tags, fields, time.Now())
}

type MSS = map[string]string
type MSI = map[string]any

func dbTableDump(t *testing.T, db *pgxpool.Pool, suffix string) []MSI {
	return dbIdentifierDump(t, db, pgx.Identifier{t.Name() + suffix})
}

func dbIdentifierDump(t *testing.T, db *pgxpool.Pool, ident pgx.Identifier) []MSI {
	rows, err := db.Query(ctx, "SELECT * FROM "+ident.Sanitize())
	require.NoError(t, err)
	defer rows.Close()

	var dump []MSI
	for rows.Next() {
		msi := MSI{}
		vals, err := rows.Values()
		require.NoError(t, err)
		for i, fd := range rows.FieldDescriptions() {
			msi[fd.Name] = vals[i]
		}
		dump = append(dump, msi)
	}
	require.NoError(t, rows.Err())
	return dump
}

func TestWriteIntegration_sequential(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	p, err := newPostgresqlTest(t)
	require.NoError(t, err)
	require.NoError(t, p.Connect())

	metrics := []telegraf.Metric{
		newMetric(t, "_a", MSS{}, MSI{"v": 1}),
		newMetric(t, "_b", MSS{}, MSI{"v": 2}),
		newMetric(t, "_a", MSS{}, MSI{"v": 3}),
	}
	require.NoError(t, p.Write(metrics))

	dumpA := dbTableDump(t, p.db, "_a")
	dumpB := dbTableDump(t, p.db, "_b")

	require.Len(t, dumpA, 2)
	require.EqualValues(t, 1, dumpA[0]["v"])
	require.EqualValues(t, 3, dumpA[1]["v"])

	require.Len(t, dumpB, 1)
	require.EqualValues(t, 2, dumpB[0]["v"])

	p.Logger.Clear()
	require.NoError(t, p.Write(metrics))

	stmtCount := 0
	for _, log := range p.Logger.Logs() {
		if strings.Contains(log.String(), "info: PG ") {
			stmtCount++
		}
	}
	require.Equal(t, 6, stmtCount) // BEGIN, SAVEPOINT, COPY table _a, SAVEPOINT, COPY table _b, COMMIT
}

func TestWriteIntegration_concurrent(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	p, err := newPostgresqlTest(t)
	require.NoError(t, err)
	p.dbConfig.MaxConns = 3
	require.NoError(t, p.Connect())

	// Write a metric so it creates a table we can lock.
	metrics := []telegraf.Metric{
		newMetric(t, "_a", MSS{}, MSI{"v": 1}),
	}
	require.NoError(t, p.Write(metrics))
	p.Logger.WaitForCopy(t.Name()+"_a", false)
	// clear so that the WaitForCopy calls below don't pick up this one
	p.Logger.Clear()

	// Lock the table so that we ensure the writes hangs and the plugin has to open another connection.
	tx, err := p.db.Begin(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx) //nolint:errcheck // ignore the returned error as we cannot do anything about it anyway
	_, err = tx.Exec(ctx, "LOCK TABLE "+utils.QuoteIdentifier(t.Name()+"_a"))
	require.NoError(t, err)

	metrics = []telegraf.Metric{
		newMetric(t, "_a", MSS{}, MSI{"v": 2}),
	}
	require.NoError(t, p.Write(metrics))

	// Note, there is technically a possible race here, where it doesn't try to insert into _a until after _b. However
	// this should be practically impossible, and trying to engineer a solution to account for it would be even more
	// complex than we already are.

	metrics = []telegraf.Metric{
		newMetric(t, "_b", MSS{}, MSI{"v": 3}),
	}
	require.NoError(t, p.Write(metrics))

	p.Logger.WaitForCopy(t.Name()+"_b", false)
	// release the lock on table _a
	require.NoError(t, tx.Rollback(ctx))
	p.Logger.WaitForCopy(t.Name()+"_a", false)

	dumpA := dbTableDump(t, p.db, "_a")
	dumpB := dbTableDump(t, p.db, "_b")

	require.Len(t, dumpA, 2)
	require.EqualValues(t, 1, dumpA[0]["v"])
	require.EqualValues(t, 2, dumpA[1]["v"])

	require.Len(t, dumpB, 1)
	require.EqualValues(t, 3, dumpB[0]["v"])

	// We should have had 3 connections. One for the lock, and one for each table.
	require.EqualValues(t, 3, p.db.Stat().TotalConns())
}

// Test that the bad metric is dropped, and the rest of the batch succeeds.
func TestWriteIntegration_sequentialPermError(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	p, err := newPostgresqlTest(t)
	require.NoError(t, err)
	require.NoError(t, p.Connect())

	metrics := []telegraf.Metric{
		newMetric(t, "_a", MSS{}, MSI{"v": 1}),
		newMetric(t, "_b", MSS{}, MSI{"v": 2}),
	}
	require.NoError(t, p.Write(metrics))

	metrics = []telegraf.Metric{
		newMetric(t, "_a", MSS{}, MSI{"v": "a"}),
		newMetric(t, "_b", MSS{}, MSI{"v": 3}),
	}
	err = p.Write(metrics)
	var writeErr *internal.PartialWriteError
	require.ErrorAs(t, err, &writeErr)
	require.ElementsMatch(t, []int{1}, writeErr.MetricsAccept)
	require.ElementsMatch(t, []int{0}, writeErr.MetricsReject)

	dumpA := dbTableDump(t, p.db, "_a")
	dumpB := dbTableDump(t, p.db, "_b")
	require.Len(t, dumpA, 1)
	require.Len(t, dumpB, 2)

	haveError := false
	for _, l := range p.Logger.Logs() {
		if strings.Contains(l.String(), "write error") {
			haveError = true
			break
		}
	}
	require.True(t, haveError, "write error not found in log")
}

func TestWriteIntegration_sequentialPermErrorBatchIndices(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	p, err := newPostgresqlTest(t)
	require.NoError(t, err)
	require.NoError(t, p.Connect())

	metrics := []telegraf.Metric{
		newMetric(t, "_a", MSS{}, MSI{"v": 1}),
		newMetric(t, "_b", MSS{}, MSI{"v": 1}),
	}
	require.NoError(t, p.Write(metrics))

	metrics = []telegraf.Metric{
		newMetric(t, "_a", MSS{}, MSI{"v": "x"}),
		newMetric(t, "_b", MSS{}, MSI{"v": 2}),
		newMetric(t, "_a", MSS{}, MSI{"v": "x"}),
		newMetric(t, "_b", MSS{}, MSI{"v": 3}),
	}
	err = p.Write(metrics)
	var writeErr *internal.PartialWriteError
	require.ErrorAs(t, err, &writeErr)
	require.ElementsMatch(t, []int{1, 3}, writeErr.MetricsAccept)
	require.ElementsMatch(t, []int{0, 2}, writeErr.MetricsReject)

	require.Len(t, dbTableDump(t, p.db, "_a"), 1)
	require.Len(t, dbTableDump(t, p.db, "_b"), 3)
}

// Test that a permanent error in a single sub-batch rejects the whole batch.
func TestWriteIntegration_sequentialSinglePermError(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	p, err := newPostgresqlTest(t)
	require.NoError(t, err)
	require.NoError(t, p.Connect())

	metrics := []telegraf.Metric{
		newMetric(t, "", MSS{}, MSI{"v": 1}),
	}
	require.NoError(t, p.Write(metrics))

	metrics = []telegraf.Metric{
		newMetric(t, "", MSS{}, MSI{"v": "a"}),
	}
	err = p.Write(metrics)
	var writeErr *internal.PartialWriteError
	require.ErrorAs(t, err, &writeErr)
	require.Empty(t, writeErr.MetricsAccept)
	require.ElementsMatch(t, []int{0}, writeErr.MetricsReject)
}

// Test that a column added in a dropped sub-batch is added again by the next write.
func TestWriteIntegration_sequentialPermErrorAddColumn(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	p, err := newPostgresqlTest(t)
	require.NoError(t, err)
	require.NoError(t, p.Connect())

	metrics := []telegraf.Metric{
		newMetric(t, "_a", MSS{}, MSI{"v": 1}),
		newMetric(t, "_b", MSS{}, MSI{"v": 1}),
	}
	require.NoError(t, p.Write(metrics))

	// The ALTER TABLE adding "g" is rolled back together with the sub-batch.
	metrics = []telegraf.Metric{
		newMetric(t, "_a", MSS{}, MSI{"v": "a", "g": 1}),
		newMetric(t, "_b", MSS{}, MSI{"v": 2}),
	}
	err = p.Write(metrics)
	var writeErr *internal.PartialWriteError
	require.ErrorAs(t, err, &writeErr)
	require.ElementsMatch(t, []int{1}, writeErr.MetricsAccept)
	require.ElementsMatch(t, []int{0}, writeErr.MetricsReject)

	metrics = []telegraf.Metric{
		newMetric(t, "_a", MSS{}, MSI{"v": 3, "g": 1}),
		newMetric(t, "_b", MSS{}, MSI{"v": 3}),
	}
	require.NoError(t, p.Write(metrics))

	dumpA := dbTableDump(t, p.db, "_a")
	require.Len(t, dumpA, 2)
	require.EqualValues(t, 3, dumpA[1]["v"])
	require.EqualValues(t, 1, dumpA[1]["g"])
	require.Len(t, dbTableDump(t, p.db, "_b"), 3)
}

// Test that a column added in a rolled back transaction is added again by the next write.
func TestWriteIntegration_sequentialSinglePermErrorAddColumn(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	p, err := newPostgresqlTest(t)
	require.NoError(t, err)
	require.NoError(t, p.Connect())

	metrics := []telegraf.Metric{
		newMetric(t, "", MSS{}, MSI{"v": 1}),
	}
	require.NoError(t, p.Write(metrics))

	metrics = []telegraf.Metric{
		newMetric(t, "", MSS{}, MSI{"v": "a", "g": 1}),
	}
	err = p.Write(metrics)
	var writeErr *internal.PartialWriteError
	require.ErrorAs(t, err, &writeErr)
	require.Empty(t, writeErr.MetricsAccept)
	require.ElementsMatch(t, []int{0}, writeErr.MetricsReject)

	metrics = []telegraf.Metric{
		newMetric(t, "", MSS{}, MSI{"v": 3, "g": 1}),
	}
	require.NoError(t, p.Write(metrics))

	dump := dbTableDump(t, p.db, "")
	require.Len(t, dump, 2)
	require.EqualValues(t, 3, dump[1]["v"])
	require.EqualValues(t, 1, dump[1]["g"])
}

// Test that metrics which cannot be written due to missing columns are rejected and not accepted.
func TestWriteIntegration_sequentialSkippedRejected(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	p, err := newPostgresqlTest(t)
	require.NoError(t, err)
	require.NoError(t, p.Connect())

	metrics := []telegraf.Metric{
		newMetric(t, "", MSS{}, MSI{"v": 1}),
	}
	require.NoError(t, p.Write(metrics))

	// Disable schema updates so the metric only having the new field "x" is skipped
	p.AddColumnTemplates = nil
	metrics = []telegraf.Metric{
		newMetric(t, "", MSS{}, MSI{"v": 2}),
		newMetric(t, "", MSS{}, MSI{"x": 3}),
	}
	err = p.Write(metrics)
	var writeErr *internal.PartialWriteError
	require.ErrorAs(t, err, &writeErr)
	require.ElementsMatch(t, []int{0}, writeErr.MetricsAccept)
	require.ElementsMatch(t, []int{1}, writeErr.MetricsReject)

	dump := dbTableDump(t, p.db, "")
	require.Len(t, dump, 2)
	require.EqualValues(t, 2, dump[1]["v"])
}

// Test that a tag inserted in a dropped sub-batch is inserted again by the next write.
func TestWriteIntegration_sequentialPermErrorTagCache(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	p, err := newPostgresqlTest(t)
	require.NoError(t, err)
	p.TagsAsForeignKeys = true
	p.ForeignTagConstraint = true
	require.NoError(t, p.Connect())

	metrics := []telegraf.Metric{
		newMetric(t, "_a", MSS{"tag": "foo"}, MSI{"v": 1}),
		newMetric(t, "_b", MSS{"tag": "foo"}, MSI{"v": 1}),
	}
	require.NoError(t, p.Write(metrics))

	// The tag row for "bar" is rolled back together with the sub-batch.
	metrics = []telegraf.Metric{
		newMetric(t, "_a", MSS{"tag": "bar"}, MSI{"v": "a"}),
		newMetric(t, "_b", MSS{"tag": "foo"}, MSI{"v": 2}),
	}
	err = p.Write(metrics)
	var writeErr *internal.PartialWriteError
	require.ErrorAs(t, err, &writeErr)
	require.ElementsMatch(t, []int{1}, writeErr.MetricsAccept)
	require.ElementsMatch(t, []int{0}, writeErr.MetricsReject)

	metrics = []telegraf.Metric{
		newMetric(t, "_a", MSS{"tag": "bar"}, MSI{"v": 3}),
		newMetric(t, "_b", MSS{"tag": "foo"}, MSI{"v": 3}),
	}
	require.NoError(t, p.Write(metrics))

	dumpA := dbTableDump(t, p.db, "_a")
	require.Len(t, dumpA, 2)
	require.EqualValues(t, 3, dumpA[1]["v"])
	require.Len(t, dbTableDump(t, p.db, "_a_tag"), 2)
}

// Test that the bad metric is dropped, and the rest of the batch succeeds.
func TestWriteIntegration_concurrentPermError(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	p, err := newPostgresqlTest(t)
	require.NoError(t, err)
	p.dbConfig.MaxConns = 2
	require.NoError(t, p.Connect())

	metrics := []telegraf.Metric{
		newMetric(t, "_a", MSS{}, MSI{"v": 1}),
	}
	require.NoError(t, p.Write(metrics))
	p.Logger.WaitForCopy(t.Name()+"_a", false)

	metrics = []telegraf.Metric{
		newMetric(t, "_a", MSS{}, MSI{"v": "a"}),
		newMetric(t, "_b", MSS{}, MSI{"v": 2}),
	}
	require.NoError(t, p.Write(metrics))
	p.Logger.WaitFor(func(l Log) bool {
		return strings.Contains(l.String(), "write error")
	}, false)
	p.Logger.WaitForCopy(t.Name()+"_b", false)

	dumpA := dbTableDump(t, p.db, "_a")
	dumpB := dbTableDump(t, p.db, "_b")
	require.Len(t, dumpA, 1)
	require.Len(t, dumpB, 1)
}

// Verify that in sequential mode, errors are returned allowing telegraf agent to handle & retry
func TestWriteIntegration_sequentialTempError(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	p, err := newPostgresqlTest(t)
	require.NoError(t, err)
	require.NoError(t, p.Connect())

	// To avoid a race condition, we need to know when our goroutine has started listening to the log.
	wg := sync.WaitGroup{}
	wg.Add(1)

	go func() {
		// Wait for the CREATE TABLE, and then kill the connection.
		// The WaitFor callback holds a lock on the log. Meaning it will block logging of the next action. So we trigger
		// on CREATE TABLE so that there's a few statements to go before the COMMIT.
		p.Logger.WaitFor(func(log Log) bool {
			if strings.Contains(log.String(), "release wg") {
				wg.Done()
			}

			if !strings.Contains(log.String(), "CREATE TABLE") {
				return false
			}
			pid := log.args[1].(MSI)["pid"].(uint32)

			conf := p.db.Config().ConnConfig
			conf.Tracer = nil
			c, err := pgx.ConnectConfig(t.Context(), conf)
			if err != nil {
				t.Error(err)
				return true
			}
			_, err = c.Exec(t.Context(), "SELECT pg_terminate_backend($1)", pid)
			if err != nil {
				t.Error(err)
			}
			return true
		}, false)
	}()

	p.Logger.Infof("release wg")
	wg.Wait()

	metrics := []telegraf.Metric{
		newMetric(t, "_a", MSS{}, MSI{"v": 1}),
	}
	require.Error(t, p.Write(metrics))
}

// Verify that when using concurrency, errors are not returned, but instead logged and automatically retried
func TestWriteIntegration_concurrentTempError(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	p, err := newPostgresqlTest(t)
	require.NoError(t, err)
	p.dbConfig.MaxConns = 2
	require.NoError(t, p.Connect())

	// To avoid a race condition, we need to know when our goroutine has started listening to the log.
	wg := sync.WaitGroup{}
	wg.Add(1)

	go func() {
		// Wait for the CREATE TABLE, and then kill the connection.
		// The WaitFor callback holds a lock on the log. Meaning it will block logging of the next action. So we trigger
		// on CREATE TABLE so that there's a few statements to go before the COMMIT.
		p.Logger.WaitFor(func(log Log) bool {
			if strings.Contains(log.String(), "release wg") {
				wg.Done()
			}

			if !strings.Contains(log.String(), "CREATE TABLE") {
				return false
			}
			pid := log.args[1].(MSI)["pid"].(uint32)

			conf := p.db.Config().ConnConfig
			conf.Tracer = nil
			c, err := pgx.ConnectConfig(t.Context(), conf)
			if err != nil {
				t.Error(err)
				return true
			}
			_, err = c.Exec(t.Context(), "SELECT pg_terminate_backend($1)", pid)
			if err != nil {
				t.Error(err)
			}
			return true
		}, false)
	}()
	p.Logger.Infof("release wg")
	wg.Wait()

	metrics := []telegraf.Metric{
		newMetric(t, "_a", MSS{}, MSI{"v": 1}),
	}
	require.NoError(t, p.Write(metrics))

	p.Logger.WaitForCopy(t.Name()+"_a", false)
	dumpA := dbTableDump(t, p.db, "_a")
	require.Len(t, dumpA, 1)

	haveError := false
	for _, l := range p.Logger.Logs() {
		if strings.Contains(l.String(), "write error") {
			haveError = true
			break
		}
	}
	require.True(t, haveError, "write error not found in log")
}

func TestTimestampColumnNameIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	p, err := newPostgresqlTest(t)
	require.NoError(t, err)
	p.TimestampColumnName = "timestamp"
	require.NoError(t, p.Init())
	require.NoError(t, p.Connect())

	metrics := []telegraf.Metric{
		metric.New(t.Name(), map[string]string{}, map[string]any{"v": 42}, time.Unix(1691747345, 0)),
	}
	require.NoError(t, p.Write(metrics))

	dump := dbTableDump(t, p.db, "")
	require.Len(t, dump, 1)
	require.EqualValues(t, 42, dump[0]["v"])
	require.EqualValues(t, time.Unix(1691747345, 0).UTC(), dump[0]["timestamp"])
	require.NotContains(t, dump[0], "time")

	p.Logger.Clear()
	require.NoError(t, p.Write(metrics))

	stmtCount := 0
	for _, log := range p.Logger.Logs() {
		if strings.Contains(log.String(), "info: PG ") {
			stmtCount++
		}
	}
	require.Equal(t, 3, stmtCount) // BEGIN, COPY metrics table, COMMIT
}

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
			name:     "escaped backslash and glob",
			settings: `  timestamp_fields = { unix_ms = ['path\\time', "other*"] }`,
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
			database: &databaseCase{columns: "time timestamp, fields jsonb"},
			fields:   []MSI{{"event_time": int64(1000)}},
			expected: []MSI{{"fields": MSI{"event_time": float64(1000)}}},
		},
		{
			name:      "invalid glob",
			settings:  `  timestamp_fields = { unix_ms = ["[", "event_*"] }`,
			initError: `error compiling timestamp_fields for "unix_ms"`,
		},
		{
			name:      "empty format",
			settings:  `  timestamp_fields = { "" = ["event_time"] }`,
			initError: "non-empty format",
		},
		{
			name:     "empty pattern list and empty pattern",
			settings: `  timestamp_fields = { unix_ns = [], unix_ms = ["", "*_time"] }`,
			fields:   []MSI{{"event_time": int64(1000), "value": int64(42)}},
			expected: []MSI{{"event_time": second, "value": int64(42)}},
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
				sources := NewTableSources(p, metrics)
				source := sources[tableKey{schema: p.Schema, name: t.Name()}]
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

func TestWriteTagTableIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	p, err := newPostgresqlTest(t)
	require.NoError(t, err)
	p.TagsAsForeignKeys = true
	require.NoError(t, p.Connect())

	metrics := []telegraf.Metric{
		newMetric(t, "", MSS{"tag": "foo"}, MSI{"v": 1}),
	}
	require.NoError(t, p.Write(metrics))

	dump := dbTableDump(t, p.db, "")
	require.Len(t, dump, 1)
	require.EqualValues(t, 1, dump[0]["v"])

	dumpTags := dbTableDump(t, p.db, p.TagTableSuffix)
	require.Len(t, dumpTags, 1)
	require.EqualValues(t, dump[0]["tag_id"], dumpTags[0]["tag_id"])
	require.EqualValues(t, "foo", dumpTags[0]["tag"])

	p.Logger.Clear()
	require.NoError(t, p.Write(metrics))

	stmtCount := 0
	for _, log := range p.Logger.Logs() {
		if strings.Contains(log.String(), "info: PG ") {
			stmtCount++
		}
	}
	require.Equal(t, 3, stmtCount) // BEGIN, COPY metrics table, COMMIT
}

func TestWriteIntegration_schemaTag(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	tests := []struct {
		name              string
		tagsAsForeignKeys bool
		maxConns          int
	}{
		{name: "sequential"},
		{name: "sequential with tag tables", tagsAsForeignKeys: true},
		{name: "concurrent", maxConns: 2},
		{name: "concurrent with tag tables", tagsAsForeignKeys: true, maxConns: 2},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := newPostgresqlTest(t)
			require.NoError(t, err)
			p.SchemaTag = "schema"
			p.ExcludeSchemaTag = true
			p.TagsAsForeignKeys = tt.tagsAsForeignKeys
			if tt.maxConns > 0 {
				p.dbConfig.MaxConns = int32(tt.maxConns)
			}
			require.NoError(t, p.Connect())
			defer p.Close()

			for _, schema := range []string{"schema_a", "schema_b"} {
				_, err := p.db.Exec(ctx, "CREATE SCHEMA "+pgx.Identifier{schema}.Sanitize())
				require.NoError(t, err)
			}

			// Use a fixed name as the subtest names exceed the table name length limit
			const name = "schema_tag_metric"
			now := time.Now()
			metrics := []telegraf.Metric{
				metric.New(name, MSS{"schema": "schema_a", "host": "h1"}, MSI{"v": 1}, now),
				metric.New(name, MSS{"schema": "schema_b", "host": "h1"}, MSI{"v": 2}, now),
				metric.New(name, MSS{"host": "h1"}, MSI{"v": 3}, now),
				metric.New(name, MSS{"schema": "schema_a", "host": "h1"}, MSI{"v": 4}, now),
			}
			require.NoError(t, p.Write(metrics))

			// The original metrics must not be modified
			require.True(t, metrics[0].HasTag("schema"))

			expected := map[string][]int64{
				"schema_a": {1, 4},
				"schema_b": {2},
				"public":   {3},
			}
			for schema, values := range expected {
				ident := pgx.Identifier{schema, name}
				// Writes in concurrent mode are asynchronous, so wait for the rows to arrive
				require.Eventually(t, func() bool {
					var count int
					err := p.db.QueryRow(ctx, "SELECT count(*) FROM "+ident.Sanitize()).Scan(&count)
					return err == nil && count == len(values)
				}, 5*time.Second, 50*time.Millisecond, "schema %q", schema)
				dump := dbIdentifierDump(t, p.db, ident)

				actual := make([]int64, 0, len(dump))
				for _, row := range dump {
					require.NotContains(t, row, "schema")
					actual = append(actual, row["v"].(int64))
				}
				require.ElementsMatch(t, values, actual, "schema %q", schema)

				if tt.tagsAsForeignKeys {
					// Each schema has its own tag table, so the tag cache must not prevent writing the same
					// tag set into the tag table of another schema.
					dumpTags := dbIdentifierDump(t, p.db, pgx.Identifier{schema, name + p.TagTableSuffix})
					require.Len(t, dumpTags, 1, "schema %q", schema)
					require.Equal(t, "h1", dumpTags[0]["host"])
					require.NotContains(t, dumpTags[0], "schema")
					require.Equal(t, dumpTags[0]["tag_id"], dump[0]["tag_id"])
				} else {
					require.Equal(t, "h1", dump[0]["host"])
				}
			}
		})
	}
}

// Verify that the schema can be created from the templates as documented in the README.
func TestWriteIntegration_schemaTagCreateSchema(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	p, err := newPostgresqlTest(t)
	require.NoError(t, err)
	p.SchemaTag = "schema"
	p.TagsAsForeignKeys = true

	createSchema := &sqltemplate.Template{}
	require.NoError(t, createSchema.UnmarshalText([]byte(`CREATE SCHEMA IF NOT EXISTS {{ .table.Schema|quoteIdentifier }}`)))
	p.CreateTemplates = append([]*sqltemplate.Template{createSchema}, p.CreateTemplates...)
	p.TagTableCreateTemplates = append([]*sqltemplate.Template{createSchema}, p.TagTableCreateTemplates...)
	require.NoError(t, p.Connect())
	defer p.Close()

	metrics := []telegraf.Metric{
		newMetric(t, "", MSS{"schema": "new schema", "host": "h1"}, MSI{"v": 1}),
	}
	require.NoError(t, p.Write(metrics))

	dump := dbIdentifierDump(t, p.db, pgx.Identifier{"new schema", t.Name()})
	require.Len(t, dump, 1)
	require.EqualValues(t, 1, dump[0]["v"])

	dumpTags := dbIdentifierDump(t, p.db, pgx.Identifier{"new schema", t.Name() + p.TagTableSuffix})
	require.Len(t, dumpTags, 1)
	require.Equal(t, "new schema", dumpTags[0]["schema"])
	require.Equal(t, "h1", dumpTags[0]["host"])
}

// Verify that when using TagsAsForeignKeys and a tag can't be written, that we still add the metrics.
func TestWriteIntegration_tagError(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	p, err := newPostgresqlTest(t)
	require.NoError(t, err)
	p.TagsAsForeignKeys = true
	require.NoError(t, p.Connect())

	metrics := []telegraf.Metric{
		newMetric(t, "", MSS{"tag": "foo"}, MSI{"v": 1}),
	}
	require.NoError(t, p.Write(metrics))

	// It'll have the table cached, so won't know we dropped it, will try insert, and get error.
	_, err = p.db.Exec(ctx, "DROP TABLE \""+t.Name()+"_tag\"")
	require.NoError(t, err)

	metrics = []telegraf.Metric{
		newMetric(t, "", MSS{"tag": "foo"}, MSI{"v": 2}),
	}
	require.NoError(t, p.Write(metrics))

	dump := dbTableDump(t, p.db, "")
	require.Len(t, dump, 2)
	require.EqualValues(t, 1, dump[0]["v"])
	require.EqualValues(t, 2, dump[1]["v"])
}

// Verify that when using TagsAsForeignKeys and ForeignTagConstraint and a tag can't be written, that we drop the metrics.
func TestWriteIntegration_tagError_foreignConstraint(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	p, err := newPostgresqlTest(t)
	require.NoError(t, err)
	p.TagsAsForeignKeys = true
	p.ForeignTagConstraint = true
	require.NoError(t, p.Connect())

	metrics := []telegraf.Metric{
		newMetric(t, "", MSS{"tag": "foo"}, MSI{"v": 1}),
	}
	require.NoError(t, p.Write(metrics))

	// It'll have the table cached, so won't know we dropped it, will try insert, and get error.
	_, err = p.db.Exec(ctx, "DROP TABLE \""+t.Name()+"_tag\"")
	require.NoError(t, err)

	metrics = []telegraf.Metric{
		newMetric(t, "", MSS{"tag": "bar"}, MSI{"v": 2}),
	}
	err = p.Write(metrics)
	var writeErr *internal.PartialWriteError
	require.ErrorAs(t, err, &writeErr)
	require.Empty(t, writeErr.MetricsAccept)
	require.ElementsMatch(t, []int{0}, writeErr.MetricsReject)
	haveError := false
	for _, l := range p.Logger.Logs() {
		if strings.Contains(l.String(), "write error") {
			haveError = true
			break
		}
	}
	require.True(t, haveError, "write error not found in log")

	dump := dbTableDump(t, p.db, "")
	require.Len(t, dump, 1)
	require.EqualValues(t, 1, dump[0]["v"])
}

func TestWriteIntegration_utf8(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	p, err := newPostgresqlTest(t)
	require.NoError(t, err)
	p.TagsAsForeignKeys = true
	require.NoError(t, p.Connect())

	metrics := []telegraf.Metric{
		newMetric(t, "Ѧ𝙱Ƈᗞ",
			MSS{"ăѣ𝔠ծ": "𝘈Ḇ𝖢𝕯٤ḞԍНǏ𝙅ƘԸⲘ𝙉০Ρ𝗤Ɍ𝓢ȚЦ𝒱Ѡ𝓧ƳȤ"},
			MSI{"АḂⲤ𝗗": "𝘢ƀ𝖼ḋếᵮℊ𝙝Ꭵ𝕛кιṃդⱺ𝓅𝘲𝕣𝖘ŧ𝑢ṽẉ𝘅ყž𝜡"},
		),
	}
	require.NoError(t, p.Write(metrics))

	dump := dbTableDump(t, p.db, "Ѧ𝙱Ƈᗞ")
	require.Len(t, dump, 1)
	require.EqualValues(t, "𝘢ƀ𝖼ḋếᵮℊ𝙝Ꭵ𝕛кιṃդⱺ𝓅𝘲𝕣𝖘ŧ𝑢ṽẉ𝘅ყž𝜡", dump[0]["АḂⲤ𝗗"])

	dumpTags := dbTableDump(t, p.db, "Ѧ𝙱Ƈᗞ"+p.TagTableSuffix)
	require.Len(t, dumpTags, 1)
	require.EqualValues(t, dump[0]["tag_id"], dumpTags[0]["tag_id"])
	require.EqualValues(t, "𝘈Ḇ𝖢𝕯٤ḞԍНǏ𝙅ƘԸⲘ𝙉০Ρ𝗤Ɍ𝓢ȚЦ𝒱Ѡ𝓧ƳȤ", dumpTags[0]["ăѣ𝔠ծ"])
}

func TestWriteIntegration_UnsignedIntegers(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	p, err := newPostgresqlTest(t)
	require.NoError(t, err)
	p.Uint64Type = PgUint8
	require.NoError(t, p.Init())
	if err := p.Connect(); err != nil {
		if strings.Contains(err.Error(), "retrieving OID for uint8 data type") {
			t.Skipf("pguint extension is not installed")
			t.SkipNow()
		}
		require.NoError(t, err)
	}

	metrics := []telegraf.Metric{
		newMetric(t, "", MSS{}, MSI{"v": uint64(math.MaxUint64)}),
	}
	require.NoError(t, p.Write(metrics))

	dump := dbTableDump(t, p.db, "")

	require.Len(t, dump, 1)
	require.EqualValues(t, uint64(math.MaxUint64), dump[0]["v"])
}

// Last ditch effort to find any concurrency issues.
func TestStressConcurrencyIntegration(t *testing.T) {
	t.Skip("Skipping very long test - run locally with no timeout")

	metrics := []telegraf.Metric{
		newMetric(t, "", MSS{"foo": "bar"}, MSI{"a": 1}),
		newMetric(t, "", MSS{"pop": "tart"}, MSI{"b": 1}),
		newMetric(t, "", MSS{"foo": "bar", "pop": "tart"}, MSI{"a": 2, "b": 2}),
		newMetric(t, "_b", MSS{"foo": "bar"}, MSI{"a": 1}),
	}

	concurrency := 4
	loops := 100

	pctl, err := newPostgresqlTest(t)
	require.NoError(t, err)
	pctl.Logger.emitLevel = tracelog.LogLevelWarn
	require.NoError(t, pctl.Connect())

	for range loops {
		var wgStart, wgDone sync.WaitGroup
		wgStart.Add(concurrency)
		wgDone.Add(concurrency)
		for range concurrency {
			go func() {
				mShuf := make([]telegraf.Metric, len(metrics))
				copy(mShuf, metrics)
				rand.Shuffle(len(mShuf), func(a, b int) { mShuf[a], mShuf[b] = mShuf[b], mShuf[a] })

				p, err := newPostgresqlTest(t)
				if err != nil {
					t.Error(err)
				}

				p.TagsAsForeignKeys = true
				p.Logger.emitLevel = tracelog.LogLevelWarn
				p.dbConfig.MaxConns = int32(rand.Intn(3) + 1)
				if err := p.Connect(); err != nil {
					t.Error(err)
				}
				wgStart.Done()
				wgStart.Wait()

				if err := p.Write(mShuf); err != nil {
					t.Error(err)
				}
				if err := p.Close(); err != nil {
					t.Error(err)
				}
				if p.Logger.HasLevel(tracelog.LogLevelWarn) {
					t.Errorf("logger mustn't have a warning level")
				}

				wgDone.Done()
			}()
		}
		wgDone.Wait()

		if t.Failed() {
			break
		}
	}
}

func TestLongColumnNamesErrorIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	// Setup the plugin
	p, err := newPostgresqlTest(t)
	require.NoError(t, err)
	require.NoError(t, p.Init())
	require.NoError(t, p.Connect())

	// Define the metric to send
	metrics := []telegraf.Metric{
		metric.New(
			t.Name(),
			map[string]string{},
			map[string]any{
				"a_field_with_a_some_very_long_name_exceeding_the_column_name_limit_of_postgres_of_63": int64(0),
				"value": 42,
			},
			time.Unix(0, 0).UTC(),
		),
		metric.New(
			t.Name(),
			map[string]string{},
			map[string]any{
				"a_field_with_a_some_very_long_name_exceeding_the_column_name_limit_of_postgres_of_63": int64(1),
				"value": 43,
			},
			time.Unix(0, 1).UTC(),
		),
		metric.New(
			t.Name(),
			map[string]string{},
			map[string]any{
				"a_field_with_a_some_very_long_name_exceeding_the_column_name_limit_of_postgres_of_63": int64(2),
				"value": 44,
			},
			time.Unix(0, 2).UTC(),
		),
		metric.New(
			t.Name(),
			map[string]string{},
			map[string]any{
				"a_field_with_another_very_long_name_exceeding_the_column_name_limit_of_postgres_of_63": int64(99),
				"value": 45,
			},
			time.Unix(0, 9).UTC(),
		),
	}
	require.NoError(t, p.Write(metrics))
	require.NoError(t, p.Write(metrics))

	// Check if the logging is restricted to once per field and all columns are
	// mentioned
	var longColLogErrs []string
	for _, l := range p.Logger.logs {
		msg := l.String()
		if l.level == tracelog.LogLevelError && strings.Contains(msg, "Column name too long") {
			longColLogErrs = append(longColLogErrs, strings.TrimPrefix(msg, "error: Column name too long: "))
		}
	}
	excpectedLongColumns := []string{
		`"a_field_with_a_some_very_long_name_exceeding_the_column_name_limit_of_postgres_of_63"`,
		`"a_field_with_another_very_long_name_exceeding_the_column_name_limit_of_postgres_of_63"`,
	}
	require.ElementsMatch(t, excpectedLongColumns, longColLogErrs)

	// Denote the expected data in the table
	expected := []map[string]any{
		{"time": time.Unix(0, 0).Unix(), "value": int64(42)},
		{"time": time.Unix(0, 1).Unix(), "value": int64(43)},
		{"time": time.Unix(0, 2).Unix(), "value": int64(44)},
		{"time": time.Unix(0, 9).Unix(), "value": int64(45)},
		{"time": time.Unix(0, 0).Unix(), "value": int64(42)},
		{"time": time.Unix(0, 1).Unix(), "value": int64(43)},
		{"time": time.Unix(0, 2).Unix(), "value": int64(44)},
		{"time": time.Unix(0, 9).Unix(), "value": int64(45)},
	}

	// Get the actual table data nd convert the time to a timestamp for
	// easier comparison
	dump := dbTableDump(t, p.db, "")
	require.Len(t, dump, len(expected))
	for i, actual := range dump {
		if raw, found := actual["time"]; found {
			if t, ok := raw.(time.Time); ok {
				actual["time"] = t.Unix()
			}
		}
		require.EqualValues(t, expected[i], actual)
	}
}

func TestLongColumnNamesClipIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	// Setup the plugin
	p, err := newPostgresqlTest(t)
	require.NoError(t, err)
	p.ColumnNameLenLimit = 63
	require.NoError(t, p.Init())
	require.NoError(t, p.Connect())

	// Define the metric to send
	metrics := []telegraf.Metric{
		metric.New(
			t.Name(),
			map[string]string{},
			map[string]any{
				"a_field_with_a_some_very_long_name_exceeding_the_column_name_limit_of_postgres_of_63": int64(0),
				"value": 42,
			},
			time.Unix(0, 0).UTC(),
		),
		metric.New(
			t.Name(),
			map[string]string{},
			map[string]any{
				"a_field_with_a_some_very_long_name_exceeding_the_column_name_limit_of_postgres_of_63": int64(1),
				"value": 43,
			},
			time.Unix(0, 1).UTC(),
		),
		metric.New(
			t.Name(),
			map[string]string{},
			map[string]any{
				"a_field_with_a_some_very_long_name_exceeding_the_column_name_limit_of_postgres_of_63": int64(2),
				"value": 44,
			},
			time.Unix(0, 2).UTC(),
		),
		metric.New(
			t.Name(),
			map[string]string{},
			map[string]any{
				"a_field_with_another_very_long_name_exceeding_the_column_name_limit_of_postgres_of_63": int64(99),
				"value": 45,
			},
			time.Unix(0, 9).UTC(),
		),
	}
	require.NoError(t, p.Write(metrics))
	require.NoError(t, p.Write(metrics))

	// Check if the logging is restricted to once per field and all columns are mentioned
	var longColLogWarns []string
	var longColLogErrs []string
	for _, l := range p.Logger.logs {
		msg := l.String()
		if l.level == tracelog.LogLevelWarn && strings.Contains(msg, "Limiting too long column name") {
			longColLogWarns = append(longColLogWarns, strings.TrimPrefix(msg, "warn: Limiting too long column name: "))
			continue
		}
		if l.level == tracelog.LogLevelError && strings.Contains(msg, "Column name too long") {
			longColLogErrs = append(longColLogErrs, strings.TrimPrefix(msg, "error: Column name too long: "))
			continue
		}
	}

	excpectedLongColumns := []string{
		`"a_field_with_a_some_very_long_name_exceeding_the_column_name_limit_of_postgres_of_63"`,
		`"a_field_with_another_very_long_name_exceeding_the_column_name_limit_of_postgres_of_63"`,
	}
	require.ElementsMatch(t, excpectedLongColumns, longColLogWarns)
	require.Empty(t, longColLogErrs)

	// Denote the expected data in the table
	expected := []map[string]any{
		{
			"time": time.Unix(0, 0).Unix(),
			"a_field_with_a_some_very_long_name_exceeding_the_column_name_li": int64(0),
			"a_field_with_another_very_long_name_exceeding_the_column_name_l": nil,
			"value": int64(42),
		},
		{
			"time": time.Unix(0, 1).Unix(),
			"a_field_with_a_some_very_long_name_exceeding_the_column_name_li": int64(1),
			"a_field_with_another_very_long_name_exceeding_the_column_name_l": nil,
			"value": int64(43),
		},
		{
			"time": time.Unix(0, 2).Unix(),
			"a_field_with_a_some_very_long_name_exceeding_the_column_name_li": int64(2),
			"a_field_with_another_very_long_name_exceeding_the_column_name_l": nil,
			"value": int64(44),
		},
		{
			"time": time.Unix(0, 9).Unix(),
			"a_field_with_a_some_very_long_name_exceeding_the_column_name_li": nil,
			"a_field_with_another_very_long_name_exceeding_the_column_name_l": int64(99),
			"value": int64(45),
		},
		{
			"time": time.Unix(0, 0).Unix(),
			"a_field_with_a_some_very_long_name_exceeding_the_column_name_li": int64(0),
			"a_field_with_another_very_long_name_exceeding_the_column_name_l": nil,
			"value": int64(42),
		},
		{
			"time": time.Unix(0, 1).Unix(),
			"a_field_with_a_some_very_long_name_exceeding_the_column_name_li": int64(1),
			"a_field_with_another_very_long_name_exceeding_the_column_name_l": nil,
			"value": int64(43),
		},
		{
			"time": time.Unix(0, 2).Unix(),
			"a_field_with_a_some_very_long_name_exceeding_the_column_name_li": int64(2),
			"a_field_with_another_very_long_name_exceeding_the_column_name_l": nil,
			"value": int64(44),
		},
		{
			"time": time.Unix(0, 9).Unix(),
			"a_field_with_a_some_very_long_name_exceeding_the_column_name_li": nil,
			"a_field_with_another_very_long_name_exceeding_the_column_name_l": int64(99),
			"value": int64(45),
		},
	}

	// Get the actual table data nd convert the time to a timestamp for
	// easier comparison
	dump := dbTableDump(t, p.db, "")
	require.Len(t, dump, len(expected))
	for i, actual := range dump {
		if raw, found := actual["time"]; found {
			if t, ok := raw.(time.Time); ok {
				actual["time"] = t.Unix()
			}
		}
		require.EqualValues(t, expected[i], actual)
	}
}

func TestWriteMetricsFromMeasureRejectsEmptyName(t *testing.T) {
	p := newPostgresql()
	m := metric.New("cpu", map[string]string{}, map[string]any{"value": int64(1)}, time.Unix(0, 0))
	m.SetName("")
	src := NewTableSource(p, p.Schema, "")
	src.AddMetric(m)
	require.Empty(t, src.Name())

	err := p.writeMetricsFromMeasure(context.Background(), nil, src)
	require.ErrorContains(t, err, "empty measurement name")
}

func TestTagTempTableName(t *testing.T) {
	name := tagTempTableName("public", "cpu_tag")
	require.True(t, strings.HasSuffix(name, "_temp"))
	require.Equal(t, name, tagTempTableName("public", "cpu_tag"))

	// The same table name in another schema must not share the temp table
	require.NotEqual(t, name, tagTempTableName("other", "cpu_tag"))
	require.NotEqual(t, tagTempTableName("ab", "c"), tagTempTableName("a", "bc"))

	// PostgreSQL truncates identifiers to 63 bytes
	long := strings.Repeat("x", 63)
	longName := tagTempTableName(long, long)
	require.LessOrEqual(t, len(longName), 63)
	require.NotEqual(t, longName, tagTempTableName(long, long[:62]+"y"))
}
