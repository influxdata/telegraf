package models

import (
	"bytes"
	"encoding/gob"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/wal"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/metric"
	"github.com/influxdata/telegraf/testutil"
)

// TestDiskBufferTruncate is a regression test for
// https://github.com/influxdata/telegraf/issues/16696
func TestDiskBufferTruncate(t *testing.T) {
	// Create a disk buffer
	buf, err := NewBuffer("test", "id123", "", 0, "disk_write_through", "", t.TempDir(), true)
	require.NoError(t, err)
	defer buf.Close()
	diskBuf, ok := buf.(*DiskBuffer)
	require.True(t, ok, "buffer is not a disk buffer")

	// Add some metrics to the buffer
	expected := make([]telegraf.Metric, 0, 10)
	for i := range 10 {
		m := metric.New("test", map[string]string{}, map[string]any{"value": i}, time.Now())
		buf.Add(m)
		expected = append(expected, m)
	}

	// Get a batch, test the metrics and acknowledge all metrics
	tx := buf.BeginTransaction(4)
	testutil.RequireMetricsEqual(t, expected[:4], tx.Batch)
	tx.AcceptAll()
	buf.EndTransaction(tx)

	// The buffer must have been truncated on disk and the mask should be empty
	require.Equal(t, 6, diskBuf.entries())
	require.Empty(t, diskBuf.mask)

	// Get a second batch, test the metrics and acknowledge all metrics except
	// for the first one.
	tx = buf.BeginTransaction(4)
	testutil.RequireMetricsEqual(t, expected[4:8], tx.Batch)
	tx.Accept = []int{1, 2, 3}
	buf.EndTransaction(tx)

	// The buffer cannot be truncated on disk as the first metric must be kept.
	// However, the mask now must contain the accepted indices...
	require.Equal(t, 6, diskBuf.entries())
	require.Equal(t, []int{1, 2, 3}, diskBuf.mask)

	// Get a third batch with all the remaining metrics, test them and
	// acknowledge all
	tx = buf.BeginTransaction(4)
	remaining := append([]telegraf.Metric{expected[4]}, expected[8:]...)
	testutil.RequireMetricsEqual(t, remaining, tx.Batch)
	tx.AcceptAll()
	buf.EndTransaction(tx)

	// Ensure the buffer was fully truncated on disk and the mask is consistent with that
	require.Zero(t, diskBuf.entries())
	require.Empty(t, diskBuf.mask)

	// We shouldn't get any metric when requesting a new batch
	tx = buf.BeginTransaction(4)
	require.Empty(t, tx.Batch)
}

// TestDiskBufferEmptyReuse is a regression test for making sure all metrics are
// output after being added to an fully drained (i.e. empty) buffer. Related to
// https://github.com/influxdata/telegraf/issues/16981
func TestDiskBufferEmptyReuse(t *testing.T) {
	// Create a disk buffer
	buf, err := NewBuffer("test", "id123", "", 0, "disk_write_through", "", t.TempDir(), true)
	require.NoError(t, err)
	defer buf.Close()
	diskBuf, ok := buf.(*DiskBuffer)
	require.True(t, ok, "buffer is not a disk buffer")

	// Add some metrics to the buffer
	expected := make([]telegraf.Metric, 0, 5)
	for i := range 5 {
		m := metric.New("test", map[string]string{}, map[string]any{"value": i}, time.Now())
		buf.Add(m)
		expected = append(expected, m)
	}

	// Read the complete set of metrics such that the buffer is empty again
	tx := buf.BeginTransaction(5)
	testutil.RequireMetricsEqual(t, expected, tx.Batch)
	tx.AcceptAll()
	buf.EndTransaction(tx)

	// Ensure all storage elements of the buffer are consistent with it being empty
	require.Zero(t, diskBuf.length())
	require.Zero(t, diskBuf.entries())
	require.Empty(t, diskBuf.mask)

	// Try to read the buffer again. This should return an empty transaction...
	tx = buf.BeginTransaction(5)
	require.Empty(t, tx.Batch)
	buf.EndTransaction(tx)

	// Now add another set of metrics and make sure we can read it
	m := metric.New("test", map[string]string{}, map[string]any{"value": 42}, time.Now())
	buf.Add(m)

	// Read the complete set of metrics such that the buffer is empty again
	tx = buf.BeginTransaction(5)
	testutil.RequireMetricsEqual(t, []telegraf.Metric{m}, tx.Batch)
	tx.AcceptAll()
	buf.EndTransaction(tx)
}

// TestDiskBufferEmptyClose is a regression test for making sure that we do not
// encounter any metrics in a reopened buffer if it was closed in an empty state.
// This should be the normal case if all metrics are successfully written when
// stopping Telegraf. On next startup the buffer should be empty. Related to
// https://github.com/influxdata/telegraf/issues/16981
func TestDiskBufferEmptyClose(t *testing.T) {
	tmpdir := t.TempDir()

	// Create a disk buffer
	buf, err := NewBuffer("test", "id123", "", 0, "disk_write_through", "", tmpdir, true)
	require.NoError(t, err)
	defer buf.Close()
	diskBuf, ok := buf.(*DiskBuffer)
	require.True(t, ok, "buffer is not a disk buffer")

	// Add some metrics to the buffer
	expected := make([]telegraf.Metric, 0, 5)
	for i := range 5 {
		m := metric.New("test", map[string]string{}, map[string]any{"value": i}, time.Now())
		buf.Add(m)
		expected = append(expected, m)
	}

	// Read the complete set of metrics such that the buffer is empty again
	tx := buf.BeginTransaction(5)
	testutil.RequireMetricsEqual(t, expected, tx.Batch)
	tx.AcceptAll()
	buf.EndTransaction(tx)

	// Make sure the buffer was fully emptied
	require.Zero(t, diskBuf.length())
	require.Zero(t, diskBuf.entries())

	// Close the buffer to simulate stopping Telegraf in a normal shutdown
	require.NoError(t, diskBuf.Close())

	// Reopen the buffer with the parameters above to see the same buffer
	reopened, err := NewBuffer("test", "id123", "", 0, "disk_write_through", "", tmpdir, true)
	require.NoError(t, err)
	defer reopened.Close()
	_, ok = reopened.(*DiskBuffer)
	require.True(t, ok, "reopened buffer is not a disk buffer")

	// Try to read the buffer again. This should return an empty transaction...
	tx = reopened.BeginTransaction(5)
	require.Empty(t, tx.Batch)
	reopened.EndTransaction(tx)

	// However, adding a new metric to the buffer should work
	// Now add another set of metrics and make sure we can read it
	m := metric.New("test", map[string]string{}, map[string]any{"value": 42}, time.Now())
	reopened.Add(m)

	// Read the complete set of metrics such that the buffer is empty again
	tx = reopened.BeginTransaction(5)
	testutil.RequireMetricsEqual(t, []telegraf.Metric{m}, tx.Batch)
	tx.AcceptAll()
	reopened.EndTransaction(tx)
}

func TestDiskBufferEmptyCloseRemovesDirectory(t *testing.T) {
	tmpdir := t.TempDir()

	buf, err := NewBuffer("test", "id123", "", 0, "disk_write_through", "", tmpdir, true)
	require.NoError(t, err)
	require.DirExists(t, filepath.Join(tmpdir, "id123"))

	// Write and remove a metric so the buffer is empty again
	buf.Add(metric.New("test", map[string]string{}, map[string]any{"value": 1}, time.Now()))
	tx := buf.BeginTransaction(5)
	tx.AcceptAll()
	buf.EndTransaction(tx)
	require.Zero(t, buf.Len())

	// Closing the empty buffer should remove its directory
	require.NoError(t, buf.Close())
	require.NoDirExists(t, filepath.Join(tmpdir, "id123"))

	entries, err := os.ReadDir(tmpdir)
	require.NoError(t, err)
	require.Empty(t, entries)
}

func TestDiskBufferNonEmptyCloseKeepsMetrics(t *testing.T) {
	tmpdir := t.TempDir()

	buf, err := NewBuffer("test", "id123", "", 0, "disk_write_through", "", tmpdir, true)
	require.NoError(t, err)

	m := metric.New("test", map[string]string{}, map[string]any{"value": 1}, time.Now())
	buf.Add(m)

	// Closing a buffer that still holds metrics must keep its directory
	require.NoError(t, buf.Close())
	require.DirExists(t, filepath.Join(tmpdir, "id123"))

	// The metric should still be there after reopening the buffer
	reopened, err := NewBuffer("test", "id123", "", 0, "disk_write_through", "", tmpdir, true)
	require.NoError(t, err)
	defer reopened.Close()

	tx := reopened.BeginTransaction(5)
	testutil.RequireMetricsEqual(t, []telegraf.Metric{m}, tx.Batch)
	tx.AcceptAll()
	reopened.EndTransaction(tx)
}

func TestDiskBufferRetainsTrackingInformation(t *testing.T) {
	m := metric.New("cpu", map[string]string{}, map[string]any{"value": 42.0}, time.Unix(0, 0))

	var delivered int
	mm, _ := metric.WithTracking(m, func(telegraf.DeliveryInfo) { delivered++ })

	buf, err := NewBuffer("test", "123", "", 0, "disk_write_through", "", t.TempDir(), true)
	require.NoError(t, err)
	buf.Stats().MetricsAdded.Set(0)
	buf.Stats().MetricsWritten.Set(0)
	buf.Stats().MetricsDropped.Set(0)
	defer buf.Close()

	buf.Add(mm)
	tx := buf.BeginTransaction(1)
	tx.AcceptAll()
	buf.EndTransaction(tx)
	require.Equal(t, 1, delivered)
}

func TestDiskBufferTrackingDroppedFromOldWal(t *testing.T) {
	m := metric.New("cpu", map[string]string{}, map[string]any{"value": 42.0}, time.Unix(0, 0))

	tm, _ := metric.WithTracking(m, func(telegraf.DeliveryInfo) {})
	metrics := []telegraf.Metric{
		// Basic metric with 1 field, 0 timestamp
		metric.New("cpu", map[string]string{}, map[string]any{"value": 42.0}, time.Unix(0, 0)),
		// Basic metric with 1 field, different timestamp
		metric.New("cpu", map[string]string{}, map[string]any{"value": 20.0}, time.Now()),
		// Metric with a field
		metric.New("cpu", map[string]string{"x": "y"}, map[string]any{"value": 18.0}, time.Now()),
		// Tracking metric
		tm,
		// Metric with lots of tag types
		metric.New(
			"cpu",
			map[string]string{},
			map[string]any{
				"value_f64":        20.0,
				"value_uint64":     uint64(10),
				"value_int16":      int16(5),
				"value_string":     "foo",
				"value_boolean":    true,
				"value_byte_array": []byte{1, 2, 3, 4, 5},
			},
			time.Now(),
		),
	}

	// Prefill the WAL file
	path := t.TempDir()
	walfile, err := wal.Open(filepath.Join(path, "123"), &wal.Options{
		AllowEmpty: true,
	})
	require.NoError(t, err)
	defer walfile.Close()
	serializer := metric.NewMetricSerializer()
	for i, m := range metrics {
		data, err := serializer.Serialize(m)
		require.NoError(t, err)
		require.NoError(t, walfile.Write(uint64(i+1), data))
	}
	walfile.Close()

	// Create a buffer
	buf, err := NewBuffer("123", "123", "", 0, "disk_write_through", "", path, true)
	require.NoError(t, err)
	buf.Stats().MetricsAdded.Set(0)
	buf.Stats().MetricsWritten.Set(0)
	buf.Stats().MetricsDropped.Set(0)
	defer buf.Close()

	tx := buf.BeginTransaction(4)

	// Check that the tracking metric is skipped
	expected := []telegraf.Metric{
		metrics[0], metrics[1], metrics[2], metrics[4],
	}
	testutil.RequireMetricsEqual(t, expected, tx.Batch)
}

// TestDiskBufferTrackingOnOutputOutage is a regression test for making sure
// that we send all metrics if an output goes down and comes up again. In this
// special test we use tracking metrics as e.g. used for Kafka or MQTT.
// Related to https://github.com/influxdata/telegraf/issues/16981
func TestDiskBufferTrackingOnOutputOutage(t *testing.T) {
	// Create some tracking metrics with a callback that records the accepted
	// metrics (or at least the tracking ID).
	const count = 10

	var mu sync.Mutex

	created := make([]telegraf.TrackingID, 0, count)
	delivered := make([]telegraf.TrackingID, 0, count)
	inputs := make([]telegraf.Metric, 0, count)
	expected := make([]telegraf.Metric, 0, count)
	for i := range count {
		m := metric.New(
			"cpu",
			map[string]string{},
			map[string]any{"value": i},
			time.Unix(0, 0),
		)
		tm, tid := metric.WithTracking(m, func(di telegraf.DeliveryInfo) {
			mu.Lock()
			defer mu.Unlock()
			t.Logf("delivered metric %v successfully: %v", di.ID(), di.Delivered())
			delivered = append(delivered, di.ID())
		})
		t.Logf("tracking metric %v", tid)
		inputs = append(inputs, tm)
		expected = append(expected, tm)
		created = append(created, tid)
	}

	// Create a disk buffer
	buf, err := NewBuffer("test", "id123", "", 0, "disk_write_through", "", t.TempDir(), true)
	require.NoError(t, err)
	defer buf.Close()
	diskBuf, ok := buf.(*DiskBuffer)
	require.True(t, ok, "buffer is not a disk buffer")

	// Make sure the new buffer is fully empty
	require.Zero(t, diskBuf.length())
	require.Zero(t, diskBuf.entries())

	// Add a first metric and make sure we get it on transaction. Accept the
	// metric simulating that the buffer is up.
	t.Log("checking first accepted metric")
	require.Zero(t, buf.Add(inputs[0]))
	tx := buf.BeginTransaction(count)
	testutil.RequireMetricsEqual(t, expected[:1], tx.Batch)
	tx.AcceptAll()
	buf.EndTransaction(tx)

	// Add the remaining metrics except the last one
	middle := inputs[1 : count-1]
	middleExpected := expected[1 : count-1]
	require.Zero(t, buf.Add(middle...))

	// Get the metrics into a batch and keep them to simulate the output was
	// not able to deliver the metrics.
	t.Log("checking rejected batch")
	tx = buf.BeginTransaction(count)
	testutil.RequireMetricsEqual(t, middleExpected, tx.Batch)
	tx.KeepAll()
	buf.EndTransaction(tx)

	// Make sure we see the same, kept metrics again on next read
	t.Log("checking rejected batch a second time")
	tx = buf.BeginTransaction(count)
	testutil.RequireMetricsEqual(t, middleExpected, tx.Batch)
	tx.KeepAll()
	buf.EndTransaction(tx)

	// Now read the metrics again but this time we accept the metric to simulate
	// the output is back up again.
	t.Log("checking rejected batch but now accept")
	tx = buf.BeginTransaction(count)
	testutil.RequireMetricsEqual(t, middleExpected, tx.Batch)
	tx.AcceptAll()
	buf.EndTransaction(tx)

	// Add the last metric to the buffer, read it into a batch and accept it
	t.Log("checking last accepted metric")
	require.Zero(t, buf.Add(inputs[count-1:]...))
	tx = buf.BeginTransaction(count)
	testutil.RequireMetricsEqual(t, expected[count-1:], tx.Batch)
	tx.AcceptAll()
	buf.EndTransaction(tx)

	// Check that we got a delivery signal for all of the metrics
	mu.Lock()
	defer mu.Unlock()
	require.ElementsMatch(t, created, delivered, "tracking information mismatch")
}

// gobMetric mirrors the structure used by older Telegraf versions to serialize
// metrics to disk using gob encoding (serialization version 0)
type gobMetric struct {
	M   telegraf.Metric
	TID telegraf.TrackingID
}

func writeGobWAL(t *testing.T, path string, metrics []telegraf.Metric) {
	t.Helper()

	walfile, err := wal.Open(path, &wal.Options{AllowEmpty: true})
	require.NoError(t, err)
	defer walfile.Close()

	for i, m := range metrics {
		gm := gobMetric{M: m}
		if tm, ok := m.(telegraf.TrackingMetric); ok {
			gm.M = tm.Unwrap()
			gm.TID = tm.TrackingID()
		}
		var buf bytes.Buffer
		require.NoError(t, gob.NewEncoder(&buf).Encode(&gm))
		require.NoError(t, walfile.Write(uint64(i+1), buf.Bytes()))
	}
}

func TestDiskBufferMigrateSerialization(t *testing.T) {
	// Tracking metric of a "previous" Telegraf instance without tracking data
	tm, _ := metric.WithTracking(
		metric.New("tracking", map[string]string{}, map[string]any{"value": 1.0}, time.Unix(0, 0)),
		func(telegraf.DeliveryInfo) {},
	)

	metrics := []telegraf.Metric{
		metric.New("cpu", map[string]string{"host": "a"}, map[string]any{"value": 42.0}, time.Unix(0, 0)),
		metric.New("cpu", map[string]string{"host": "b"}, map[string]any{"value": int64(23)}, time.Unix(1, 0)),
		tm,
		metric.New(
			"mixed",
			map[string]string{"x": "y"},
			map[string]any{
				"f": 1.5,
				"i": int64(-5),
				"u": uint64(10),
				"s": "foo",
				"b": true,
			},
			time.Unix(2, 0),
		),
		metric.New("mem", map[string]string{}, map[string]any{"value": 1.0}, time.Unix(3, 0)),
	}

	// Prefill the WAL file with gob encoded metrics and remove the first one
	// to simulate a buffer where the front was already written
	path := t.TempDir()
	walPath := filepath.Join(path, "123")
	writeGobWAL(t, walPath, metrics)
	walfile, err := wal.Open(walPath, &wal.Options{AllowEmpty: true})
	require.NoError(t, err)
	require.NoError(t, walfile.TruncateFront(2))
	require.NoError(t, walfile.Close())

	// Create a buffer which should migrate the data
	buf, err := NewBuffer("123", "123", "", 0, "disk_write_through", "", path, true)
	require.NoError(t, err)
	defer buf.Close()

	// The tracking metric is dropped during migration
	require.Equal(t, 3, buf.Len())

	// All entries must be in the current format and no migration
	// left-overs must exist
	diskBuf := buf.(*DiskBuffer)
	first, err := diskBuf.file.FirstIndex()
	require.NoError(t, err)
	last, err := diskBuf.file.LastIndex()
	require.NoError(t, err)
	for idx := first; idx <= last; idx++ {
		data, err := diskBuf.file.Read(idx)
		require.NoError(t, err)
		version, err := metric.SerializationVersion(data)
		require.NoError(t, err)
		require.Equal(t, metric.CurrentSerializationVersion, version)
	}
	require.NoDirExists(t, walPath+".migrate")
	require.NoDirExists(t, walPath+".backup")

	// New metrics are appended in the current format
	added := metric.New("new", map[string]string{}, map[string]any{"value": 1.0}, time.Unix(4, 0))
	buf.Add(added)

	tx := buf.BeginTransaction(10)
	expected := []telegraf.Metric{metrics[1], metrics[3], metrics[4], added}
	testutil.RequireMetricsEqual(t, expected, tx.Batch)
	tx.AcceptAll()
	buf.EndTransaction(tx)
	require.Zero(t, buf.Len())
}

func TestDiskBufferMigrationRecovery(t *testing.T) {
	metrics := []telegraf.Metric{
		metric.New("cpu", map[string]string{}, map[string]any{"value": 42.0}, time.Unix(0, 0)),
		metric.New("cpu", map[string]string{}, map[string]any{"value": 23.0}, time.Unix(1, 0)),
	}

	t.Run("interrupted during conversion", func(t *testing.T) {
		path := t.TempDir()
		walPath := filepath.Join(path, "123")
		writeGobWAL(t, walPath, metrics)

		// Incomplete migration output
		require.NoError(t, os.MkdirAll(walPath+".migrate", 0750))
		require.NoError(t, os.WriteFile(filepath.Join(walPath+".migrate", "garbage"), []byte("foo"), 0600))

		buf, err := NewBuffer("123", "123", "", 0, "disk_write_through", "", path, true)
		require.NoError(t, err)
		defer buf.Close()

		require.NoDirExists(t, walPath+".migrate")
		tx := buf.BeginTransaction(10)
		testutil.RequireMetricsEqual(t, metrics, tx.Batch)
	})

	t.Run("interrupted between renames", func(t *testing.T) {
		path := t.TempDir()
		walPath := filepath.Join(path, "123")

		// The original data was moved to the backup location but the migrated
		// data was not moved in place yet
		writeGobWAL(t, walPath+".backup", metrics)
		require.NoError(t, os.MkdirAll(walPath+".migrate", 0750))

		buf, err := NewBuffer("123", "123", "", 0, "disk_write_through", "", path, true)
		require.NoError(t, err)
		defer buf.Close()

		require.NoDirExists(t, walPath+".migrate")
		require.NoDirExists(t, walPath+".backup")
		tx := buf.BeginTransaction(10)
		testutil.RequireMetricsEqual(t, metrics, tx.Batch)
	})

	t.Run("interrupted before removing backup", func(t *testing.T) {
		path := t.TempDir()
		walPath := filepath.Join(path, "123")

		// The migrated data is in place but the backup still exists
		walfile, err := wal.Open(walPath, &wal.Options{AllowEmpty: true})
		require.NoError(t, err)
		serializer := metric.NewMetricSerializer()
		for i, m := range metrics {
			data, err := serializer.Serialize(m)
			require.NoError(t, err)
			require.NoError(t, walfile.Write(uint64(i+1), data))
		}
		require.NoError(t, walfile.Close())
		writeGobWAL(t, walPath+".backup", metrics[:1])

		buf, err := NewBuffer("123", "123", "", 0, "disk_write_through", "", path, true)
		require.NoError(t, err)
		defer buf.Close()

		require.NoDirExists(t, walPath+".backup")
		tx := buf.BeginTransaction(10)
		testutil.RequireMetricsEqual(t, metrics, tx.Batch)
	})
}

// benchmarkDiskBufferMetric is a typical metric with a handful of tags and
// fields of all supported types
var benchmarkDiskBufferMetric = metric.New(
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
)

func BenchmarkDiskBufferAdd(b *testing.B) {
	for _, batchSize := range []int{1, 100, 1000} {
		b.Run("batch_"+strconv.Itoa(batchSize), func(b *testing.B) {
			// Disable disk-sync to measure the processing overhead and not the
			// performance of the disk
			buf, err := NewBuffer("bench", "123", "", 0, "disk_write_through", "", b.TempDir(), false)
			require.NoError(b, err)
			defer buf.Close()

			metrics := make([]telegraf.Metric, 0, batchSize)
			for range batchSize {
				metrics = append(metrics, benchmarkDiskBufferMetric.Copy())
			}

			b.ReportAllocs()
			for b.Loop() {
				buf.Add(metrics...)
			}
			b.ReportMetric(float64(b.N*batchSize)/b.Elapsed().Seconds(), "metrics/s")
		})
	}
}

func BenchmarkDiskBufferRead(b *testing.B) {
	for _, batchSize := range []int{1, 100, 1000} {
		b.Run("batch_"+strconv.Itoa(batchSize), func(b *testing.B) {
			// Disable disk-sync to measure the processing overhead and not the
			// performance of the disk
			buf, err := NewBuffer("bench", "123", "", 0, "disk_write_through", "", b.TempDir(), false)
			require.NoError(b, err)
			defer buf.Close()

			metrics := make([]telegraf.Metric, 0, batchSize)
			for range batchSize {
				metrics = append(metrics, benchmarkDiskBufferMetric.Copy())
			}
			buf.Add(metrics...)

			b.ReportAllocs()
			for b.Loop() {
				// Neither accept nor reject the metrics to keep them in the
				// buffer and read the same batch again in the next iteration
				tx := buf.BeginTransaction(batchSize)
				buf.EndTransaction(tx)
			}
			b.ReportMetric(float64(b.N*batchSize)/b.Elapsed().Seconds(), "metrics/s")
		})
	}
}

func BenchmarkDiskBufferAddWrite(b *testing.B) {
	for _, batchSize := range []int{1, 100, 1000} {
		b.Run("batch_"+strconv.Itoa(batchSize), func(b *testing.B) {
			// Disable disk-sync to measure the processing overhead and not the
			// performance of the disk
			buf, err := NewBuffer("bench", "123", "", 0, "disk_write_through", "", b.TempDir(), false)
			require.NoError(b, err)
			defer buf.Close()

			metrics := make([]telegraf.Metric, 0, batchSize)
			for range batchSize {
				metrics = append(metrics, benchmarkDiskBufferMetric.Copy())
			}

			b.ReportAllocs()
			for b.Loop() {
				buf.Add(metrics...)
				tx := buf.BeginTransaction(batchSize)
				tx.AcceptAll()
				buf.EndTransaction(tx)
			}
			b.ReportMetric(float64(b.N*batchSize)/b.Elapsed().Seconds(), "metrics/s")
		})
	}
}
