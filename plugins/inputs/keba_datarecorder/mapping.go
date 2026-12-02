package keba_datarecorder

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

type selectedColumn struct {
	index  int
	field  string
	typ    string
	signed bool
	bits   int
}

type layout struct {
	count     int
	timestamp int
	recording int
	values    []selectedColumn
	invalid   error
}

func reservedField(name string) bool {
	return name == "sample_rec_no" || name == "timestamp_us"
}

func compileLayout(columns []column, profile Profile) (*layout, error) {
	result := &layout{count: len(columns), timestamp: -1, recording: -1}
	names := make(map[string]bool, len(columns))
	for index, col := range columns {
		if names[col.name] {
			return nil, fmt.Errorf("duplicate column %q", col.name)
		}
		names[col.name] = true
		switch col.name {
		case "timestamp_us":
			if col.typ != "uint64" {
				return nil, errors.New("timestamp_us column must have type uint64")
			}
			result.timestamp = index
			continue
		case "sample_rec_no":
			if col.typ != "uint32" {
				return nil, errors.New("sample_rec_no column must have type uint32")
			}
			result.recording = index
		}
	}
	if result.timestamp < 0 {
		return nil, errors.New("columns do not contain timestamp_us")
	}
	result.values, result.invalid = selectColumns(columns, profile)
	return result, nil
}

func selectColumns(columns []column, profile Profile) ([]selectedColumn, error) {
	names := make(map[string]bool, len(columns))
	fields := make(map[string]bool, len(columns))
	selection := make(map[string]bool, len(profile.Variables))
	selected := make([]selectedColumn, 0, len(columns))
	for _, name := range profile.Variables {
		selection[name] = true
	}
	for index, col := range columns {
		if names[col.name] {
			return nil, fmt.Errorf("duplicate variable %q", col.name)
		}
		names[col.name] = true
		if reservedField(col.name) {
			continue
		}
		if len(selection) > 0 && !selection[col.name] {
			continue
		}
		field := col.name
		if alias, found := profile.FieldNames[col.name]; found {
			field = alias
		}
		if reservedField(field) || fields[field] {
			return nil, fmt.Errorf("field alias collision for %q", field)
		}
		fields[field] = true
		if !supportedType(col.typ) {
			return nil, fmt.Errorf("unsupported type for variable %q", col.name)
		}
		signed, bits := integerType(col.typ)
		selected = append(selected, selectedColumn{index: index, field: field, typ: col.typ, signed: signed, bits: bits})
	}
	for name := range selection {
		if !names[name] || reservedField(name) {
			return nil, fmt.Errorf("selected variable %q is absent", name)
		}
	}
	for name := range profile.FieldNames {
		if !names[name] || reservedField(name) {
			return nil, fmt.Errorf("aliased variable %q is absent", name)
		}
	}
	return selected, nil
}

func (l *layout) metricFields(row []any) (map[string]any, time.Time, error) {
	if l.invalid != nil {
		return nil, time.Time{}, l.invalid
	}
	if len(row) != l.count {
		return nil, time.Time{}, errors.New("sample width does not match its columns")
	}
	microseconds, err := unsignedValue(row[l.timestamp])
	if err != nil || microseconds > math.MaxInt64/1000 {
		return nil, time.Time{}, errors.New("invalid source sample timestamp")
	}
	timestamp := time.UnixMicro(int64(microseconds)).UTC()
	var recording uint64
	if l.recording >= 0 {
		recording, err = unsignedValue(row[l.recording])
		if err != nil || recording > math.MaxUint32 {
			return nil, time.Time{}, errors.New("invalid sample recording number")
		}
	}
	fields := make(map[string]any, len(l.values)+1)
	for _, col := range l.values {
		value := row[col.index]
		if value == nil {
			continue
		}
		converted, err := convertValue(value, col.typ)
		if err != nil {
			return nil, time.Time{}, fmt.Errorf("invalid recorded value for %q: %w", col.field, err)
		}
		fields[col.field] = converted
	}
	if len(fields) == 0 {
		return nil, timestamp, nil
	}
	if l.recording >= 0 {
		fields["sample_rec_no"] = int64(recording)
	}
	return fields, timestamp, nil
}

func integerType(typ string) (signed bool, bits int) {
	typ = strings.TrimPrefix(typ, "enum_")
	switch typ {
	case "sint8":
		return true, 8
	case "sint16":
		return true, 16
	case "sint32", "enum":
		return true, 32
	case "sint64":
		return true, 64
	case "uint8", "byte":
		return false, 8
	case "uint16", "word":
		return false, 16
	case "uint32", "dword":
		return false, 32
	case "uint64", "lword", "date64us", "time64us", "tod64us", "dt64us":
		return false, 64
	default:
		return false, 0
	}
}

func supportedType(typ string) bool {
	if _, bits := integerType(typ); bits != 0 {
		return true
	}
	switch typ {
	case "bool", "real", "lreal", "date", "time", "tod", "dt", "none":
		return true
	default:
		return false
	}
}

func convertValue(value any, typ string) (any, error) {
	if signed, bits := integerType(typ); bits != 0 {
		if signed {
			number, err := signedValue(value)
			if err != nil || (bits < 64 && (number < -(int64(1)<<(bits-1)) || number >= int64(1)<<(bits-1))) {
				return nil, errors.New("expected an in-range signed integer")
			}
			return number, nil
		}
		if number, ok := value.(int64); ok && number < 0 &&
			(typ == "uint64" || typ == "lword" || typ == "enum_uint64") {
			// BSON represents the device's unsigned 64-bit bit patterns as int64.
			return uint64(number), nil
		}
		number, err := unsignedValue(value)
		if err != nil || (bits < 64 && number >= uint64(1)<<bits) {
			return nil, errors.New("expected an in-range unsigned integer")
		}
		return number, nil
	}
	switch typ {
	case "bool":
		number, ok := value.(bool)
		if !ok {
			return nil, errors.New("expected a boolean")
		}
		return number, nil
	case "real", "lreal":
		var number float64
		switch value := value.(type) {
		case json.Number:
			parsed, err := strconv.ParseFloat(string(value), 64)
			if err != nil {
				return nil, errors.New("expected a real number")
			}
			number = parsed
		case float64:
			number = value
		case int32:
			number = float64(value)
		case int64:
			number = float64(value)
		default:
			return nil, errors.New("expected a real number")
		}
		if math.IsNaN(number) || math.IsInf(number, 0) {
			return nil, errors.New("non-finite real number")
		}
		return number, nil
	case "date", "time", "tod", "dt":
		text, ok := value.(string)
		if !ok {
			return nil, errors.New("expected sec.nsec string")
		}
		parts := strings.Split(text, ".")
		if len(parts) != 2 {
			return nil, errors.New("invalid sec.nsec string")
		}
		if _, err := strconv.ParseUint(parts[0], 10, 32); err != nil {
			return nil, errors.New("invalid temporal seconds")
		}
		nanoseconds, err := strconv.ParseUint(parts[1], 10, 32)
		if err != nil || nanoseconds >= 1000000000 {
			return nil, errors.New("invalid temporal nanoseconds")
		}
		return text, nil
	default:
		return nil, errors.New("unsupported non-null recorded value")
	}
}

func unsignedValue(value any) (uint64, error) {
	switch value := value.(type) {
	case json.Number:
		number, err := strconv.ParseUint(string(value), 10, 64)
		if err != nil {
			return 0, errors.New("expected unsigned integer")
		}
		return number, nil
	case int32:
		if value >= 0 {
			return uint64(value), nil
		}
	case int64:
		if value >= 0 {
			return uint64(value), nil
		}
	case uint64:
		return value, nil
	default:
	}
	return 0, errors.New("expected unsigned integer")
}

func signedValue(value any) (int64, error) {
	switch value := value.(type) {
	case json.Number:
		number, err := strconv.ParseInt(string(value), 10, 64)
		if err != nil {
			return 0, errors.New("expected signed integer")
		}
		return number, nil
	case int32:
		return int64(value), nil
	case int64:
		return value, nil
	case uint64:
		if value <= math.MaxInt64 {
			return int64(value), nil
		}
	default:
	}
	return 0, errors.New("expected signed integer")
}
