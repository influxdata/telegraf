//go:generate ../../../tools/readme_config_includer/generator
package time_field

import (
	_ "embed"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/filter"
	"github.com/influxdata/telegraf/internal"
	"github.com/influxdata/telegraf/plugins/processors"
)

// hasGlobMeta reports whether s contains one of the glob metacharacters
// recognized here: *, ?, or [.
func hasGlobMeta(s string) bool { return strings.ContainsAny(s, "*?[") }

//go:embed sample.conf
var sampleConfig string

const (
	onErrorDropField  = "drop_field"  // Remove the field on a parse error.
	onErrorDropMetric = "drop_metric" // Drop the metric on a parse error.
	onErrorKeep       = "keep"        // Keep the original value on a parse error.
)

// Mapping selects the fields to convert to time.Time for matching metrics.
// See sample.conf for the configuration options.
type Mapping struct {
	Name     string   `toml:"name"`            // Metric name or glob. Empty matches every metric.
	Fields   []string `toml:"fields"`          // Field names or globs to convert.
	Format   string   `toml:"source_format"`   // Unix timestamp format or Go time layout.
	Timezone string   `toml:"source_timezone"` // Zone for timestamps without an offset. Defaults to UTC.

	// Init compiles these values from the configuration above.
	nameMatcher  filter.Filter // A nil matcher accepts every metric name.
	fieldMatcher filter.Filter
	location     *time.Location
}

// TimeField converts selected metric fields to time.Time.
//
// Mappings take precedence over the top-level rule for fields they match.
// The top-level rule handles the remaining fields on every metric.
type TimeField struct {
	Mappings []Mapping `toml:"mapping"` // Rules selected by metric name.

	Fields   []string `toml:"fields"`          // Field names or globs for the fallback rule.
	Format   string   `toml:"source_format"`   // Source format for the fallback rule.
	Timezone string   `toml:"source_timezone"` // Time zone for the fallback rule.

	OnError string `toml:"on_error"` // Parse error policy for all rules.

	Log telegraf.Logger `toml:"-"`

	// Init indexes the compiled mappings for lookup by metric name.
	byName       map[string][]*Mapping // Mappings indexed by exact metric name.
	globMappings []*Mapping            // Glob mappings in configuration order.
	catchAll     []*Mapping            // Mappings with an empty name.
	fallback     *Mapping              // Compiled top-level rule.
}

func (*TimeField) SampleConfig() string {
	return sampleConfig
}

// Init validates the configuration and compiles mappings for lookup.
func (t *TimeField) Init() error {
	switch t.OnError {
	case "":
		t.OnError = onErrorDropField
	case onErrorDropField, onErrorDropMetric, onErrorKeep:
	default:
		return fmt.Errorf("invalid on_error %q", t.OnError)
	}

	// Compile the top-level rule if fallback settings are present.
	if len(t.Fields) > 0 || t.Format != "" || t.Timezone != "" {
		fb, err := compileMapping(Mapping{
			Fields:   t.Fields,
			Format:   t.Format,
			Timezone: t.Timezone,
		}, "top-level")
		if err != nil {
			return err
		}
		t.fallback = &fb
	}

	hasAny := false
	for i, m := range t.Mappings {
		compiled, err := compileMapping(m, fmt.Sprintf("mapping %d", i))
		if err != nil {
			return err
		}
		hasAny = true

		switch {
		case m.Name == "":
			t.catchAll = append(t.catchAll, &compiled)
		case hasGlobMeta(m.Name):
			t.globMappings = append(t.globMappings, &compiled)
		default:
			if t.byName == nil {
				t.byName = make(map[string][]*Mapping)
			}
			t.byName[m.Name] = append(t.byName[m.Name], &compiled)
		}
	}

	if t.fallback == nil && !hasAny {
		return errors.New("at least one of top-level fields/source_format or [[mapping]] must be configured")
	}
	return nil
}

// compileMapping validates a rule, loads its time zone, and compiles its filters.
func compileMapping(m Mapping, label string) (Mapping, error) {
	if len(m.Fields) == 0 {
		return m, fmt.Errorf("%s: fields must not be empty", label)
	}
	if m.Format == "" {
		return m, fmt.Errorf("%s: source_format must be set", label)
	}

	tz := m.Timezone
	if tz == "" {
		tz = "UTC"
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return m, fmt.Errorf("%s: invalid source_timezone %q: %w", label, m.Timezone, err)
	}
	m.location = loc

	fm, err := filter.Compile(m.Fields)
	if err != nil {
		return m, fmt.Errorf("%s: compiling field filter failed: %w", label, err)
	}
	m.fieldMatcher = fm

	if m.Name != "" {
		nm, err := filter.Compile([]string{m.Name})
		if err != nil {
			return m, fmt.Errorf("%s: compiling name filter failed: %w", label, err)
		}
		m.nameMatcher = nm
	}
	return m, nil
}

// Apply converts each metric and returns the metrics retained by the rules.
func (t *TimeField) Apply(in ...telegraf.Metric) []telegraf.Metric {
	out := make([]telegraf.Metric, 0, len(in))
	for _, m := range in {
		if t.convert(m) {
			out = append(out, m)
		} else {
			m.Drop()
		}
	}
	return out
}

// resolve returns the matching rules in precedence order. A map lookup finds
// exact matches first, followed by matching globs and then catch-all rules.
//
// Callers must treat the returned mappings as read-only.
func (t *TimeField) resolve(name string) []*Mapping {
	var out []*Mapping

	if t.byName != nil {
		out = append(out, t.byName[name]...)
	}

	for _, r := range t.globMappings {
		if r.nameMatcher.Match(name) {
			out = append(out, r)
		}
	}

	out = append(out, t.catchAll...)
	return out
}

// convert applies the matching mappings followed by the top-level fallback.
// It returns false when a parse error triggers the drop_metric policy.
func (t *TimeField) convert(m telegraf.Metric) bool {
	matched := t.resolve(m.Name())

	for _, r := range matched {
		if !t.applyRule(m, r, nil) {
			return false // drop_metric
		}
	}

	if t.fallback != nil {
		// Exclude fields selected by a matching mapping, even if the keep
		// policy preserved the original value after a parse error.
		var excluded map[string]struct{}
		if len(matched) > 0 {
			excluded = make(map[string]struct{})
			for _, f := range m.FieldList() {
				for _, r := range matched {
					if r.fieldMatcher.Match(f.Key) {
						excluded[f.Key] = struct{}{}
						break
					}
				}
			}
		}
		if !t.applyRule(m, t.fallback, excluded) {
			return false
		}
	}
	return true
}

// applyRule converts fields selected by a mapping. It skips excluded fields
// and fields already converted to time.Time.
func (t *TimeField) applyRule(m telegraf.Metric, r *Mapping, excluded map[string]struct{}) bool {
	type kv struct {
		key   string
		value interface{}
	}

	// Collect candidates before writing to the metric because removing or
	// adding fields can change the slice returned by FieldList.
	var pending []kv
	for _, f := range m.FieldList() {
		if _, skip := excluded[f.Key]; skip {
			continue
		}
		if !r.fieldMatcher.Match(f.Key) {
			continue
		}
		if _, ok := f.Value.(time.Time); ok {
			continue
		}
		pending = append(pending, kv{f.Key, f.Value})
	}

	for _, f := range pending {
		ts, err := internal.ParseTimestamp(r.Format, f.value, r.location)
		if err != nil {
			t.Log.Debugf("metric %q field %q parse failed: %v", m.Name(), f.key, err)
			switch t.OnError {
			case onErrorDropMetric:
				return false
			case onErrorKeep:
				// Leave the original field value in place.
			default:
				m.RemoveField(f.key)
			}
			continue
		}
		m.AddField(f.key, ts)
	}
	return true
}

func init() {
	processors.Add("time_field", func() telegraf.Processor {
		return &TimeField{}
	})
}
