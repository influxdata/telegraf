package keba_datarecorder

import (
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/gorilla/websocket"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/x/bsonx/bsoncore"
)

type bsonSamples []byte

func decodeStreamingMessage(kind int, payload []byte) (*message, error) {
	if kind != websocket.BinaryMessage {
		return decodeMessage(kind, payload)
	}
	if err := validateBSONDepth(payload); err != nil {
		return nil, err
	}
	elements, err := bsoncore.Document(payload).Elements()
	if err != nil {
		return nil, err
	}
	if len(elements) == 2 {
		var topic string
		var data bsoncore.Document
		for _, element := range elements {
			switch element.Key() {
			case "topic":
				topic, _ = element.Value().StringValueOK()
			case "data":
				data, _ = element.Value().DocumentOK()
			}
		}
		if topic != "" && data != nil {
			fields, err := data.Elements()
			if err != nil {
				return nil, err
			}
			if len(fields) == 1 && fields[0].Key() == "samples" {
				if samples, ok := fields[0].Value().ArrayOK(); ok {
					return &message{topic: topic, data: map[string]any{
						"samples": bsonSamples(samples[4 : len(samples)-1]),
					}}, nil
				}
			}
		}
	}
	// Metadata, column transitions and control envelopes retain the generic path.
	return decodeMessage(kind, payload)
}

func (rows *bsonSamples) next() ([]byte, error) {
	element, remaining, ok := bsoncore.ReadElement(*rows)
	*rows = remaining
	if !ok {
		*rows = nil
		return nil, errors.New("invalid BSON sample element")
	}
	value, err := element.ValueErr()
	if err != nil {
		return nil, err
	}
	row, ok := value.ArrayOK()
	if !ok {
		return nil, errors.New("sample row must be an array")
	}
	return row, nil
}

func (l *layout) metricFieldsBSON(payload []byte, fields map[string]any) (map[string]any, time.Time, error) {
	if l.invalid != nil {
		return nil, time.Time{}, l.invalid
	}
	row, remaining, ok := bsoncore.ReadDocument(payload)
	if !ok || len(remaining) != 0 || len(row) < 5 || row[len(row)-1] != 0 {
		return nil, time.Time{}, errors.New("invalid BSON sample row")
	}
	data := row[4 : len(row)-1]
	var timestampValue, recordingValue bsoncore.Value
	index := 0
	for len(data) > 0 {
		element, rest, ok := bsoncore.ReadElement(data)
		if !ok {
			return nil, time.Time{}, errors.New("invalid BSON sample value")
		}
		data = rest
		if index == l.timestamp || index == l.recording {
			value, err := element.ValueErr()
			if err != nil {
				return nil, time.Time{}, err
			}
			if index == l.timestamp {
				timestampValue = value
			} else {
				recordingValue = value
			}
		}
		index++
	}
	if index != l.count {
		return nil, time.Time{}, errors.New("sample width does not match its columns")
	}
	microseconds, valid := bsonInteger(timestampValue)
	if !valid || microseconds < 0 || microseconds > math.MaxInt64/1000 {
		return nil, time.Time{}, errors.New("invalid source sample timestamp")
	}
	timestamp := time.UnixMicro(microseconds).UTC()
	var recording int64
	if l.recording >= 0 {
		recording, valid = bsonInteger(recordingValue)
		if !valid || recording < 0 || recording > math.MaxUint32 {
			return nil, time.Time{}, errors.New("invalid sample recording number")
		}
	}
	// Check width and administrative fields before allocating the field map.
	if fields == nil {
		fields = make(map[string]any, len(l.values)+1)
	} else {
		clear(fields)
	}
	data = row[4 : len(row)-1]
	index, selected := 0, 0
	for len(data) > 0 {
		element, rest, ok := bsoncore.ReadElement(data)
		if !ok {
			return nil, time.Time{}, errors.New("invalid BSON sample value")
		}
		data = rest
		if selected < len(l.values) && l.values[selected].index == index {
			col := &l.values[selected]
			selected++
			value, err := element.ValueErr()
			if err != nil {
				return nil, time.Time{}, err
			}
			if value.Type != bson.TypeNull {
				converted, err := col.bsonValue(value)
				if err != nil {
					return nil, time.Time{}, fmt.Errorf("invalid recorded value for %q: %w", col.field, err)
				}
				fields[col.field] = converted
			}
		}
		index++
	}
	if len(fields) == 0 {
		return nil, timestamp, nil
	}
	if l.recording >= 0 {
		fields["sample_rec_no"] = recording
	}
	return fields, timestamp, nil
}

func bsonInteger(value bsoncore.Value) (int64, bool) {
	switch value.Type {
	case bson.TypeInt32:
		number, ok := value.Int32OK()
		return int64(number), ok
	case bson.TypeInt64:
		return value.Int64OK()
	default:
		return 0, false
	}
}

func (col *selectedColumn) bsonValue(value bsoncore.Value) (any, error) {
	if col.bits != 0 {
		number, ok := bsonInteger(value)
		if col.signed {
			if !ok || (col.bits < 64 && (number < -(int64(1)<<(col.bits-1)) || number >= int64(1)<<(col.bits-1))) {
				return nil, errors.New("expected an in-range signed integer")
			}
			return number, nil
		}
		highBit := value.Type == bson.TypeInt64 && (col.typ == "uint64" || col.typ == "lword" || col.typ == "enum_uint64")
		if !ok || (number < 0 && !highBit) || (col.bits < 64 && uint64(number) >= uint64(1)<<col.bits) {
			return nil, errors.New("expected an in-range unsigned integer")
		}
		return uint64(number), nil
	}
	switch col.typ {
	case "bool":
		if value.Type != bson.TypeBoolean || len(value.Data) != 1 || value.Data[0] > 1 {
			return nil, errors.New("expected a boolean")
		}
		return value.Data[0] == 1, nil
	case "real", "lreal":
		number, ok := value.DoubleOK()
		if !ok {
			integer, valid := bsonInteger(value)
			if !valid {
				return nil, errors.New("expected a real number")
			}
			number = float64(integer)
		}
		if math.IsNaN(number) || math.IsInf(number, 0) {
			return nil, errors.New("non-finite real number")
		}
		return number, nil
	case "date", "time", "tod", "dt":
		if value.Type != bson.TypeString || !validBSONString(value.Data) {
			return nil, errors.New("expected sec.nsec string")
		}
		return convertValue(string(value.Data[4:len(value.Data)-1]), col.typ)
	default:
		return nil, errors.New("unsupported non-null recorded value")
	}
}
