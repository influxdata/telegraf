package metric

import (
	"bytes"
	"encoding/binary"
	"encoding/gob"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/influxdata/telegraf"
)

// storage for tracking data that can't be serialized to disk
var (
	// grouped tracking metrics means that ID->Data association is not one to one,
	// many metrics could be associated with one tracking ID so we cannot just
	// clear this every time when deserializing.
	trackingStore = make(map[telegraf.TrackingID]telegraf.TrackingData)
	mu            = sync.Mutex{}

	// ErrSkipTracking indicates that tracking information could not be found after
	// deserializing a metric from bytes. In this case we should skip the metric
	// and continue as if it does not exist.
	ErrSkipTracking = errors.New("metric tracking data not found")
)

type serializedMetric struct {
	M   telegraf.Metric
	TID telegraf.TrackingID
}

// CurrentSerializationVersion is the serialization format version written by
// serializers returned from NewMetricSerializer.
const CurrentSerializationVersion = uint8(binaryVersion)

// MetricSerializer serializes metrics for storing them e.g. on disk. For
// tracking metrics, only the tracking ID is serialized and the tracking data
// is kept in memory to be restored by the corresponding deserializer.
//
// Implementations are not safe for concurrent use.
type MetricSerializer interface {
	// Serialize the given metric. The returned slice is only valid until the
	// next call to Serialize.
	Serialize(m telegraf.Metric) ([]byte, error)
}

// MetricDeserializer deserializes metrics serialized with a specific format
// version.
//
// Implementations are not safe for concurrent use.
type MetricDeserializer interface {
	// Deserialize the given data. For tracking metrics with unknown tracking
	// data, e.g. metrics stored by a previous Telegraf instance, the metric is
	// returned without tracking information together with ErrSkipTracking.
	Deserialize(b []byte) (telegraf.Metric, error)
}

// NewMetricSerializer returns a serializer for the current serialization
// format version.
func NewMetricSerializer() MetricSerializer {
	return &binarySerializer{}
}

// NewMetricDeserializer returns a deserializer for the given serialization
// format version.
func NewMetricDeserializer(version uint8) (MetricDeserializer, error) {
	switch version {
	case 0:
		return &gobDeserializer{}, nil
	case binaryVersion:
		return &binaryDeserializer{}, nil
	}
	return nil, fmt.Errorf("unsupported metric serialization version %d", version)
}

// SerializationVersion determines the serialization format version of the
// given serialized metric.
func SerializationVersion(sample []byte) (uint8, error) {
	if len(sample) == 0 {
		return 0, errors.New("empty serialized metric")
	}

	// The binary magic can never be the first byte of a gob stream so this
	// must be data serialized by an older version.
	if sample[0] != binaryMagic {
		return 0, nil
	}

	if len(sample) < 2 {
		return 0, errBinaryTruncated
	}
	if sample[1] != binaryVersion {
		return 0, fmt.Errorf("unsupported metric serialization version %d", sample[1])
	}
	return sample[1], nil
}

type binarySerializer struct {
	buf []byte
}

func (s *binarySerializer) Serialize(m telegraf.Metric) ([]byte, error) {
	inner := m
	if um, ok := m.(telegraf.UnwrappableMetric); ok {
		inner = um.Unwrap()
	}

	var tid telegraf.TrackingID
	if tm, ok := m.(telegraf.TrackingMetric); ok {
		tid = tm.TrackingID()
		mu.Lock()
		trackingStore[tid] = tm.TrackingData()
		mu.Unlock()
	}

	im, ok := inner.(*metric)
	if !ok {
		// Foreign metric implementation, convert it to our representation
		im = FromMetric(inner).(*metric)
	}

	buf, err := encodeBinary(s.buf, im, tid)
	if err != nil {
		return nil, fmt.Errorf("failed to encode metric to bytes: %w", err)
	}
	s.buf = buf
	return buf, nil
}

type binaryDeserializer struct{}

func (*binaryDeserializer) Deserialize(b []byte) (telegraf.Metric, error) {
	m, tid, err := decodeBinary(b)
	if err != nil {
		return nil, fmt.Errorf("failed to decode metric from bytes: %w", err)
	}
	return restoreTracking(m, tid)
}

// gobDeserializer deserializes metrics serialized via gob encoding as done by
// older versions of Telegraf (version 0).
type gobDeserializer struct{}

func (*gobDeserializer) Deserialize(b []byte) (telegraf.Metric, error) {
	if len(b) > 0 && b[0] == binaryMagic {
		return nil, errors.New("failed to decode metric from bytes: unexpected binary serialization format")
	}

	decoder := gob.NewDecoder(bytes.NewBuffer(b))
	var sm *serializedMetric
	if err := decoder.Decode(&sm); err != nil {
		return nil, fmt.Errorf("failed to decode metric from bytes: %w", err)
	}
	return restoreTracking(sm.M, sm.TID)
}

func restoreTracking(m telegraf.Metric, tid telegraf.TrackingID) (telegraf.Metric, error) {
	// Not a tracking metric
	if tid == 0 {
		return m, nil
	}

	// Try to lookup the tracking ID in the tracking-data store. If we cannot
	// find it, this is likely a left-ever from a previous read and we should
	// skip the tracking metric.
	mu.Lock()
	defer mu.Unlock()
	td, found := trackingStore[tid]
	if !found {
		return m, ErrSkipTracking
	}

	// Add back the tracking information to the metric
	return &trackingMetric{Metric: m, d: td.(*trackingData)}, nil
}

// Binary serialization format (all integers are unsigned varints unless noted)
//
//	magic       byte    0xC5, can never be the first byte of a gob stream
//	version     byte    currently 1
//	tracking ID uvarint
//	value type  byte
//	name        string  (uvarint length + bytes)
//	time        byte length + time.Time binary encoding (keeps zone offset)
//	#tags       uvarint
//	  key       string
//	  value     string
//	#fields     uvarint
//	  key       string
//	  type      byte
//	  value     float64: 8 bytes little-endian IEEE754
//	            int64:   zig-zag varint
//	            uint64:  uvarint
//	            string:  string
//	            bool:    encoded in the type byte, no payload
const (
	binaryMagic   byte = 0xC5
	binaryVersion byte = 1
)

const (
	fieldTypeFloat byte = iota + 1
	fieldTypeInt
	fieldTypeUint
	fieldTypeString
	fieldTypeFalse
	fieldTypeTrue
)

var errBinaryUnsupported = errors.New("metric not supported by binary serialization")

func stringSize(s string) int {
	return uvarintSize(uint64(len(s))) + len(s)
}

func uvarintSize(v uint64) int {
	n := 1
	for v >= 0x80 {
		v >>= 7
		n++
	}
	return n
}

// timeSize returns the length of time.Time's binary encoding: version 2 with
// an additional byte is only used for zone offsets with a seconds part.
func timeSize(t time.Time) int {
	if _, offset := t.Zone(); offset%60 != 0 {
		return 16
	}
	return 15
}

func appendString(buf []byte, s string) []byte {
	buf = binary.AppendUvarint(buf, uint64(len(s)))
	return append(buf, s...)
}

// encodeBinary serializes the metric reusing the memory of dst if possible.
func encodeBinary(dst []byte, m *metric, tid telegraf.TrackingID) ([]byte, error) {
	// Compute the exact size so we allocate at most once
	size := 2 + uvarintSize(uint64(tid)) + 1 + stringSize(m.MetricName) + 1 + timeSize(m.MetricTime)
	size += uvarintSize(uint64(len(m.MetricTags)))
	for _, t := range m.MetricTags {
		size += stringSize(t.Key) + stringSize(t.Value)
	}
	size += uvarintSize(uint64(len(m.MetricFields)))
	for _, f := range m.MetricFields {
		size += stringSize(f.Key) + 1
		switch v := f.Value.(type) {
		case float64:
			size += 8
		case int64:
			size += uvarintSize(uint64(v<<1) ^ uint64(v>>63))
		case uint64:
			size += uvarintSize(v)
		case string:
			size += stringSize(v)
		case bool:
		default:
			return nil, fmt.Errorf("%w: field %q has type %T", errBinaryUnsupported, f.Key, f.Value)
		}
	}

	buf := dst[:0]
	if cap(buf) < size {
		buf = make([]byte, 0, size)
	}
	buf = append(buf, binaryMagic, binaryVersion)
	buf = binary.AppendUvarint(buf, uint64(tid))
	buf = append(buf, byte(m.MetricType))
	buf = appendString(buf, m.MetricName)

	// Reserve one byte for the length of the time encoding
	lenPos := len(buf)
	buf = append(buf, 0)
	buf, err := m.MetricTime.AppendBinary(buf)
	if err != nil {
		return nil, fmt.Errorf("encoding time failed: %w", err)
	}
	buf[lenPos] = byte(len(buf) - lenPos - 1)

	buf = binary.AppendUvarint(buf, uint64(len(m.MetricTags)))
	for _, t := range m.MetricTags {
		buf = appendString(buf, t.Key)
		buf = appendString(buf, t.Value)
	}

	buf = binary.AppendUvarint(buf, uint64(len(m.MetricFields)))
	for _, f := range m.MetricFields {
		buf = appendString(buf, f.Key)
		switch v := f.Value.(type) {
		case float64:
			buf = append(buf, fieldTypeFloat)
			buf = binary.LittleEndian.AppendUint64(buf, math.Float64bits(v))
		case int64:
			buf = append(buf, fieldTypeInt)
			buf = binary.AppendVarint(buf, v)
		case uint64:
			buf = append(buf, fieldTypeUint)
			buf = binary.AppendUvarint(buf, v)
		case string:
			buf = append(buf, fieldTypeString)
			buf = appendString(buf, v)
		case bool:
			if v {
				buf = append(buf, fieldTypeTrue)
			} else {
				buf = append(buf, fieldTypeFalse)
			}
		}
	}

	return buf, nil
}

var errBinaryTruncated = errors.New("truncated binary metric")

// binaryDecoder reads from a string copy of the input buffer so that all
// strings of the decoded metric can share a single allocation.
type binaryDecoder struct {
	data string
	pos  int
}

func (d *binaryDecoder) byte() (byte, error) {
	if d.pos >= len(d.data) {
		return 0, errBinaryTruncated
	}
	b := d.data[d.pos]
	d.pos++
	return b, nil
}

func (d *binaryDecoder) uvarint() (uint64, error) {
	var v uint64
	for shift := uint(0); shift < 64; shift += 7 {
		b, err := d.byte()
		if err != nil {
			return 0, err
		}
		v |= uint64(b&0x7f) << shift
		if b < 0x80 {
			return v, nil
		}
	}
	return 0, errors.New("varint overflow")
}

func (d *binaryDecoder) varint() (int64, error) {
	u, err := d.uvarint()
	if err != nil {
		return 0, err
	}
	// Undo zig-zag encoding
	return int64(u>>1) ^ -int64(u&1), nil
}

func (d *binaryDecoder) bytes(n int) (string, error) {
	if n < 0 || n > len(d.data)-d.pos {
		return "", errBinaryTruncated
	}
	s := d.data[d.pos : d.pos+n]
	d.pos += n
	return s, nil
}

func (d *binaryDecoder) string() (string, error) {
	n, err := d.uvarint()
	if err != nil {
		return "", err
	}
	if n > uint64(len(d.data)) {
		return "", errBinaryTruncated
	}
	return d.bytes(int(n))
}

func decodeBinary(b []byte) (*metric, telegraf.TrackingID, error) {
	if len(b) < 2 || b[0] != binaryMagic {
		return nil, 0, errors.New("not a binary metric")
	}
	if b[1] != binaryVersion {
		return nil, 0, fmt.Errorf("unsupported binary metric version %d", b[1])
	}
	d := &binaryDecoder{data: string(b), pos: 2}

	tid, err := d.uvarint()
	if err != nil {
		return nil, 0, err
	}
	tp, err := d.byte()
	if err != nil {
		return nil, 0, err
	}
	name, err := d.string()
	if err != nil {
		return nil, 0, err
	}

	m := &metric{MetricName: name, MetricType: telegraf.ValueType(tp)}

	tlen, err := d.byte()
	if err != nil {
		return nil, 0, err
	}
	tbuf, err := d.bytes(int(tlen))
	if err != nil {
		return nil, 0, err
	}
	if err := m.MetricTime.UnmarshalBinary([]byte(tbuf)); err != nil {
		return nil, 0, fmt.Errorf("decoding time failed: %w", err)
	}

	ntags, err := d.uvarint()
	if err != nil {
		return nil, 0, err
	}
	if ntags > uint64(len(d.data)) {
		return nil, 0, errBinaryTruncated
	}
	if ntags > 0 {
		tags := make([]telegraf.Tag, ntags)
		m.MetricTags = make([]*telegraf.Tag, ntags)
		for i := range tags {
			if tags[i].Key, err = d.string(); err != nil {
				return nil, 0, err
			}
			if tags[i].Value, err = d.string(); err != nil {
				return nil, 0, err
			}
			m.MetricTags[i] = &tags[i]
		}
	}

	nfields, err := d.uvarint()
	if err != nil {
		return nil, 0, err
	}
	if nfields > uint64(len(d.data)) {
		return nil, 0, errBinaryTruncated
	}
	if nfields > 0 {
		fields := make([]telegraf.Field, nfields)
		m.MetricFields = make([]*telegraf.Field, nfields)
		for i := range fields {
			if fields[i].Key, err = d.string(); err != nil {
				return nil, 0, err
			}
			ft, err := d.byte()
			if err != nil {
				return nil, 0, err
			}
			switch ft {
			case fieldTypeFloat:
				raw, err := d.bytes(8)
				if err != nil {
					return nil, 0, err
				}
				var bits uint64
				for j := 7; j >= 0; j-- {
					bits = bits<<8 | uint64(raw[j])
				}
				fields[i].Value = math.Float64frombits(bits)
			case fieldTypeInt:
				v, err := d.varint()
				if err != nil {
					return nil, 0, err
				}
				fields[i].Value = v
			case fieldTypeUint:
				v, err := d.uvarint()
				if err != nil {
					return nil, 0, err
				}
				fields[i].Value = v
			case fieldTypeString:
				v, err := d.string()
				if err != nil {
					return nil, 0, err
				}
				fields[i].Value = v
			case fieldTypeFalse:
				fields[i].Value = false
			case fieldTypeTrue:
				fields[i].Value = true
			default:
				return nil, 0, fmt.Errorf("unknown field type %d", ft)
			}
			m.MetricFields[i] = &fields[i]
		}
	}

	if d.pos != len(d.data) {
		return nil, 0, errors.New("trailing data after binary metric")
	}

	return m, telegraf.TrackingID(tid), nil
}
