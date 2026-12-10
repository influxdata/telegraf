package postgresql

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/influxdata/telegraf/filter"
	"github.com/influxdata/telegraf/internal"
)

type timestampFieldPattern struct {
	pattern string
	format  string
	filter  filter.Filter
}

func (p *Postgresql) initTimestampFields() error {
	if len(p.TimestampFields) > 0 && p.FieldsAsJsonb {
		return errors.New("timestamp_fields cannot be used with fields_as_jsonb")
	}

	p.timestampFieldPatterns = nil
	for _, pattern := range slices.Sorted(maps.Keys(p.TimestampFields)) {
		format := p.TimestampFields[pattern]
		if pattern == "" || format == "" {
			return fmt.Errorf("timestamp_fields entry %q requires a non-empty field name and format", pattern)
		}
		if pattern == "*" || !strings.ContainsAny(pattern, filter.WildcardCharacters) {
			continue
		}
		matcher, err := filter.Compile([]string{pattern})
		if err != nil {
			return fmt.Errorf("invalid timestamp_fields pattern %q: %w", pattern, err)
		}
		p.timestampFieldPatterns = append(p.timestampFieldPatterns, timestampFieldPattern{pattern, format, matcher})
	}
	return nil
}

func (p *Postgresql) timestampFieldFormat(name string) (string, error) {
	if format := p.TimestampFields[name]; format != "" && !strings.ContainsAny(name, filter.WildcardCharacters) {
		return format, nil
	}

	var match timestampFieldPattern
	for _, candidate := range p.timestampFieldPatterns {
		if !candidate.filter.Match(name) {
			continue
		}
		if match.format == "" {
			match = candidate
		} else if match.format != candidate.format {
			return "", fmt.Errorf("conflicting timestamp_fields patterns %q and %q", match.pattern, candidate.pattern)
		}
	}
	if match.format != "" {
		return match.format, nil
	}
	return p.TimestampFields["*"], nil
}

func parseTimestampField(format string, value any) (time.Time, error) {
	var scale int64
	switch format {
	case "unix", "timestamp_tz":
		scale = int64(time.Second)
	case "unix_ms", "timestamp_tz_ms":
		scale = int64(time.Millisecond)
	case "unix_us", "timestamp_tz_us":
		scale = int64(time.Microsecond)
	case "unix_ns", "timestamp_tz_ns":
		scale = 1
	}
	if scale != 0 {
		switch value.(type) {
		case int64, uint64:
		default:
			return time.Time{}, fmt.Errorf("format %q requires an integer, got %T", format, value)
		}
		// ParseTimestamp scales integer epochs to nanoseconds in an int64.
		epoch, err := internal.ToInt64(value)
		if err != nil || epoch < math.MinInt64/scale || epoch > math.MaxInt64/scale {
			return time.Time{}, fmt.Errorf("timestamp is out of range for format %q", format)
		}
	}
	timestamp, err := internal.ParseTimestamp(format, value, time.UTC)
	return timestamp.UTC(), err
}
