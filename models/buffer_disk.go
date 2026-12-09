package models

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync"

	"github.com/tidwall/wal"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/metric"
)

type DiskBuffer struct {
	BufferStats
	sync.Mutex

	file *wal.Log
	path string

	serializer   metric.MetricSerializer
	deserializer metric.MetricDeserializer

	batchFirst uint64 // Index of the first metric in the batch
	batchSize  uint64 // Number of metrics currently in the batch

	// Ending point of metrics read from disk on telegraf launch.
	// Used to know whether to discard tracking metrics.
	originalEnd uint64

	// The mask contains offsets of metric already removed during a previous
	// transaction. Metrics at those offsets should not be contained in new
	// batches.
	mask []int

	// Cache the buffer length for informatory calls to Len() e.g. when running
	// Telegraf with --once. See https://github.com/influxdata/telegraf/issues/19248
	closedLength *int
}

func NewDiskBuffer(id, path string, stats BufferStats, diskSync bool) (*DiskBuffer, error) {
	filePath := filepath.Join(path, id)
	if err := recoverMigration(filePath); err != nil {
		return nil, err
	}

	// Avoid copying the data on reads as the deserializers neither modify nor
	// keep a reference to the data
	walFile, err := wal.Open(filePath, &wal.Options{
		AllowEmpty: true,
		NoSync:     !diskSync,
		NoCopy:     true,
	})
	if err != nil {
		if errors.Is(err, wal.ErrCorrupt) {
			return nil, fmt.Errorf("wal file is corrupt, you have to manually delete the wal at %q and restart Telegraf", filePath)
		}
		return nil, fmt.Errorf("failed to open wal file: %w", err)
	}

	// Migrate buffers serialized with an older format to make sure a buffer
	// never contains mixed serialization formats
	walFile, err = migrate(walFile, filePath, diskSync)
	if err != nil {
		return nil, err
	}

	deserializer, err := metric.NewMetricDeserializer(metric.CurrentSerializationVersion)
	if err != nil {
		walFile.Close()
		return nil, err
	}

	buf := &DiskBuffer{
		BufferStats:  stats,
		file:         walFile,
		path:         filePath,
		serializer:   metric.NewMetricSerializer(),
		deserializer: deserializer,
	}
	if buf.Len() > 0 {
		buf.originalEnd = buf.writeIndex()
	}
	return buf, nil
}

func (b *DiskBuffer) Len() int {
	if b.closedLength != nil {
		return *b.closedLength
	}

	b.Lock()
	defer b.Unlock()
	return b.length()
}

func (b *DiskBuffer) length() int {
	return b.entries() - len(b.mask)
}

func (b *DiskBuffer) entries() int {
	if b.readIndex() == 0 {
		return 0
	}
	return int(b.writeIndex() - b.readIndex())
}

// readIndex is the first index to start reading metrics from, or the head of the buffer
func (b *DiskBuffer) readIndex() uint64 {
	index, err := b.file.FirstIndex()
	if err != nil {
		panic(err) // can only occur with a corrupt or closed wal file
	}
	return index
}

// writeIndex is the first index to start writing metrics to, or the tail of the buffer
func (b *DiskBuffer) writeIndex() uint64 {
	index, err := b.file.LastIndex()
	if err != nil {
		panic(err) // can only occur with a corrupt or closed wal file
	}
	return index + 1
}

func (b *DiskBuffer) Add(metrics ...telegraf.Metric) int {
	b.Lock()
	defer b.Unlock()

	var batch wal.Batch
	idx := b.writeIndex()
	startIdx := idx
	for _, m := range metrics {
		data, err := b.serializer.Serialize(m)
		if err != nil {
			panic(err)
		}
		batch.Write(idx, data)
		idx++
	}

	if err := b.file.WriteBatch(&batch); err != nil {
		// This calculation assumes a single writer to the WAL, which is
		// guaranteed by the mutex and one WAL per buffer instance.
		dropped := uint64(len(metrics)) - (b.writeIndex() - startIdx)
		return int(dropped)
	}

	b.metricAdded(int64(len(metrics)))
	b.BufferSize.Set(int64(b.length()))
	return 0
}

func (b *DiskBuffer) BeginTransaction(batchSize int) *Transaction {
	b.Lock()
	defer b.Unlock()

	if b.length() == 0 {
		return &Transaction{}
	}
	b.batchFirst = b.readIndex()
	b.batchSize = 0

	metrics := make([]telegraf.Metric, 0, batchSize)
	offsets := make([]int, 0, batchSize)
	readIndex := b.batchFirst
	endIndex := b.writeIndex()
	for offset := 0; batchSize > 0 && readIndex < endIndex; offset++ {
		data, err := b.file.Read(readIndex)
		if err != nil {
			panic(err)
		}
		readIndex++

		if slices.Contains(b.mask, offset) {
			// Metric is masked by a previous write and is scheduled for removal
			continue
		}

		// Validate that a tracking metric is from this instance of telegraf and skip ones from older instances.
		// A tracking metric can be skipped here because metric.Accept() is only called once data is successfully
		// written to an output, so any tracking metrics from older instances can be dropped and reacquired to
		// have an accurate tracking information.
		// There are two primary cases here:
		// - ErrSkipTracking:  means that the tracking information was unable to be found for a tracking ID.
		// - Outside of range: means that the metric was guaranteed to be left over from the previous instance
		//                     as it was here when we opened the wal file in this instance.
		m, err := b.deserializer.Deserialize(data)
		if err != nil {
			if errors.Is(err, metric.ErrSkipTracking) {
				// Could not look up tracking information for metric so skip
				// the metric and mask it so it is truncated later on.
				b.mask = append(b.mask, offset)
				continue
			}
			// non-recoverable error in deserialization, abort
			log.Printf("E! raw metric data: %v", data)
			panic(err)
		}
		if _, ok := m.(telegraf.TrackingMetric); ok && readIndex < b.originalEnd {
			// This tracking metric is a left-over from a previous instance e.g.
			// after restarting Telegraf. Skip the metric and mask it so it is
			// trucated later on
			b.mask = append(b.mask, offset)
			continue
		}

		metrics = append(metrics, m)
		offsets = append(offsets, offset)
		b.batchSize++
		batchSize--
	}
	return &Transaction{Batch: metrics, valid: true, state: offsets}
}

func (b *DiskBuffer) EndTransaction(tx *Transaction) {
	if len(tx.Batch) == 0 {
		return
	}

	// Ignore invalid transactions and make sure they can only be finished once
	if !tx.valid {
		return
	}
	tx.valid = false

	// Get the metric offsets from the transaction
	offsets := tx.state.([]int)

	b.Lock()
	defer b.Unlock()

	// Mark metrics which should be removed in the internal mask
	remove := make([]int, 0, len(tx.Accept)+len(tx.Reject))
	for _, idx := range tx.Accept {
		b.metricWritten(tx.Batch[idx])
		remove = append(remove, offsets[idx])
	}
	for _, idx := range tx.Reject {
		b.metricRejected(tx.Batch[idx])
		remove = append(remove, offsets[idx])
	}
	b.mask = append(b.mask, remove...)
	sort.Ints(b.mask)

	// Remove the metrics that are marked for removal from the front of the
	// WAL file. All other metrics must be kept.
	if len(b.mask) == 0 || b.mask[0] != 0 {
		// Mask is empty or the first index is not the front of the file, so
		// exit early as there is nothing to remove
		return
	}

	// Determine how many entries we can remove from the front of the WAL file
	var removeIdx int
	for i, offset := range b.mask {
		if offset != i {
			break
		}
		removeIdx = i + 1
	}

	// Remove the metrics in front from the WAL file
	if err := b.file.TruncateFront(b.batchFirst + uint64(removeIdx)); err != nil {
		log.Printf("E! batch length: %d, first: %d, size: %d", len(tx.Batch), b.batchFirst, b.batchSize)
		panic(err)
	}

	// Truncate the mask and update the relative offsets
	b.mask = b.mask[removeIdx:]
	for i := range b.mask {
		b.mask[i] -= removeIdx
	}

	// check if the original end index is still valid, clear if not
	if b.originalEnd < b.readIndex() {
		b.originalEnd = 0
	}

	b.resetBatch()
	b.BufferSize.Set(int64(b.length()))
}

func (b *DiskBuffer) Stats() BufferStats {
	return b.BufferStats
}

func (b *DiskBuffer) Close() error {
	// Cache the length before closing the buffer
	b.closedLength = new(b.Len())

	if err := b.file.Close(); err != nil {
		return fmt.Errorf("closing buffer failed: %w", err)
	}

	// Remove the directory of an empty buffer, its name depends on the output's
	// ID so it would be left behind when the output's configuration changes
	if *b.closedLength == 0 {
		if err := os.RemoveAll(b.path); err != nil {
			return fmt.Errorf("removing empty buffer directory failed: %w", err)
		}
	}

	return nil
}

func (b *DiskBuffer) resetBatch() {
	b.batchFirst = 0
	b.batchSize = 0
}

// recoverMigration cleans up after a migration interrupted e.g. by a crash.
// The migration writes the new WAL to a temporary directory and then swaps the
// directories using two renames, so the original data is either at filePath
// or at the backup location.
func recoverMigration(filePath string) error {
	backupPath := filePath + ".backup"
	if _, err := os.Stat(backupPath); err == nil {
		if _, err := os.Stat(filePath); err == nil {
			// Swapping finished, the backup is no longer needed
			if err := os.RemoveAll(backupPath); err != nil {
				return fmt.Errorf("removing wal backup failed: %w", err)
			}
		} else if errors.Is(err, os.ErrNotExist) {
			// Interrupted in between the renames, restore the original
			if err := os.Rename(backupPath, filePath); err != nil {
				return fmt.Errorf("restoring wal backup failed: %w", err)
			}
		} else {
			return fmt.Errorf("checking wal file failed: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("checking wal backup failed: %w", err)
	}

	// Remove any incomplete migration output
	if err := os.RemoveAll(filePath + ".migrate"); err != nil {
		return fmt.Errorf("removing incomplete wal migration failed: %w", err)
	}
	return nil
}

// migrate converts the metrics in the given WAL file to the current
// serialization format if necessary and returns the WAL file to use.
func migrate(walFile *wal.Log, filePath string, diskSync bool) (*wal.Log, error) {
	first, err := walFile.FirstIndex()
	if err != nil {
		walFile.Close()
		return nil, fmt.Errorf("reading first wal index failed: %w", err)
	}
	last, err := walFile.LastIndex()
	if err != nil {
		walFile.Close()
		return nil, fmt.Errorf("reading last wal index failed: %w", err)
	}
	if first == 0 || last < first {
		// Empty buffer, nothing to migrate
		return walFile, nil
	}

	// Determine the version of the existing data
	data, err := walFile.Read(first)
	if err != nil {
		walFile.Close()
		return nil, fmt.Errorf("reading wal entry %d failed: %w", first, err)
	}
	version, err := metric.SerializationVersion(data)
	if err != nil {
		walFile.Close()
		return nil, fmt.Errorf("determining serialization version of wal %q failed: %w", filePath, err)
	}
	if version == metric.CurrentSerializationVersion {
		return walFile, nil
	}

	log.Printf("I! Migrating %d metrics in buffer %q from serialization version %d to %d...",
		last-first+1, filePath, version, metric.CurrentSerializationVersion)
	written, skipped, err := convertWAL(walFile, filePath+".migrate", version, first, last)
	if cerr := walFile.Close(); cerr != nil && err == nil {
		err = fmt.Errorf("closing wal file failed: %w", cerr)
	}
	if err != nil {
		os.RemoveAll(filePath + ".migrate")
		return nil, fmt.Errorf("migrating wal %q failed: %w", filePath, err)
	}

	// Swap the directories, see recoverMigration for handling interruptions
	backupPath := filePath + ".backup"
	if err := os.Rename(filePath, backupPath); err != nil {
		return nil, fmt.Errorf("moving wal to backup failed: %w", err)
	}
	if err := os.Rename(filePath+".migrate", filePath); err != nil {
		return nil, fmt.Errorf("moving migrated wal failed: %w", err)
	}
	if err := os.RemoveAll(backupPath); err != nil {
		return nil, fmt.Errorf("removing wal backup failed: %w", err)
	}
	log.Printf("I! Migrated %d metrics in buffer %q, skipped %d left-over tracking metrics", written, filePath, skipped)

	migrated, err := wal.Open(filePath, &wal.Options{
		AllowEmpty: true,
		NoSync:     !diskSync,
		NoCopy:     true,
	})
	if err != nil {
		if errors.Is(err, wal.ErrCorrupt) {
			return nil, fmt.Errorf("migrated wal file is corrupt, you have to manually delete the wal at %q and restart Telegraf", filePath)
		}
		return nil, fmt.Errorf("failed to open migrated wal file: %w", err)
	}
	return migrated, nil
}

// convertWAL writes all metrics of the source WAL in the current serialization
// format to a new WAL at the given path.
func convertWAL(src *wal.Log, dstPath string, version uint8, first, last uint64) (written, skipped uint64, err error) {
	deserializer, err := metric.NewMetricDeserializer(version)
	if err != nil {
		return 0, 0, err
	}
	serializer := metric.NewMetricSerializer()

	dst, err := wal.Open(dstPath, &wal.Options{AllowEmpty: true, NoSync: true})
	if err != nil {
		return 0, 0, fmt.Errorf("creating wal file failed: %w", err)
	}
	defer dst.Close()

	var batch wal.Batch
	for idx := first; idx <= last; idx++ {
		data, err := src.Read(idx)
		if err != nil {
			return 0, 0, fmt.Errorf("reading wal entry %d failed: %w", idx, err)
		}
		m, err := deserializer.Deserialize(data)
		if err != nil && !errors.Is(err, metric.ErrSkipTracking) {
			return 0, 0, fmt.Errorf("decoding wal entry %d failed: %w", idx, err)
		}

		// Tracking metrics are left-overs from a previous Telegraf instance
		// and would be skipped when reading the buffer anyway.
		if _, ok := m.(telegraf.TrackingMetric); ok || err != nil {
			skipped++
			continue
		}

		buf, err := serializer.Serialize(m)
		if err != nil {
			return 0, 0, fmt.Errorf("encoding wal entry %d failed: %w", idx, err)
		}
		written++
		batch.Write(written, buf)

		if written%1000 == 0 {
			if err := dst.WriteBatch(&batch); err != nil {
				return 0, 0, fmt.Errorf("writing wal entries failed: %w", err)
			}
			batch.Clear()
		}
	}
	if err := dst.WriteBatch(&batch); err != nil {
		return 0, 0, fmt.Errorf("writing wal entries failed: %w", err)
	}
	if err := dst.Sync(); err != nil {
		return 0, 0, fmt.Errorf("syncing wal file failed: %w", err)
	}
	return written, skipped, nil
}
