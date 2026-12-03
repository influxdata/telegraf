package regex

import (
	"errors"
	"fmt"
	"regexp"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/filter"
)

type switchCase struct {
	Pattern string `toml:"pattern"`
	Value   string `toml:"value"`

	re *regexp.Regexp
}

// switcher maps the value of a tag or field to the value of the first case
// whose pattern matches, like a switch statement.
type switcher struct {
	Key    string       `toml:"key"`
	Target string       `toml:"target"`
	Cases  []switchCase `toml:"switch"`

	filter filter.Filter
}

func (s *switcher) setup() error {
	if s.Key == "" {
		return errors.New("'key' required")
	}
	f, err := filter.Compile([]string{s.Key})
	if err != nil {
		return err
	}
	s.filter = f

	if len(s.Cases) == 0 {
		return errors.New("'switch' requires at least one case")
	}
	for i := range s.Cases {
		c := &s.Cases[i]
		if c.Value == "" {
			return fmt.Errorf("case %d: 'value' required", i+1)
		}
		if c.Pattern == "" {
			if i != len(s.Cases)-1 {
				return fmt.Errorf("case %d: the default case without 'pattern' must be the last one", i+1)
			}
			continue
		}
		re, err := regexp.Compile(c.Pattern)
		if err != nil {
			return fmt.Errorf("case %d: %w", i+1, err)
		}
		c.re = re
	}
	return nil
}

// match returns the value of the first matching case, with regex groups
// expanded, or the default value when no pattern matches. An empty result,
// which groups that did not participate in the match can produce, is not
// returned, so neither an empty tag nor an empty field is written.
func (s *switcher) match(value string) (string, bool) {
	for _, c := range s.Cases {
		if c.re == nil {
			return c.Value, true
		}
		if idx := c.re.FindStringSubmatchIndex(value); idx != nil {
			result := string(c.re.ExpandString(nil, c.Value, value, idx))
			return result, result != ""
		}
	}
	return "", false
}

// applyTags collects the results before writing them, because AddTag inserts
// into the sorted slice returned by TagList and would shift the tags not yet
// visited.
func (s *switcher) applyTags(m telegraf.Metric) {
	var results []telegraf.Tag
	for _, tag := range m.TagList() {
		if !s.filter.Match(tag.Key) {
			continue
		}
		if result, ok := s.match(tag.Value); ok {
			target := s.Target
			if target == "" {
				target = tag.Key
			}
			results = append(results, telegraf.Tag{Key: target, Value: result})
		}
	}
	for _, r := range results {
		m.AddTag(r.Key, r.Value)
	}
}

func (s *switcher) applyFields(m telegraf.Metric) {
	for _, field := range m.FieldList() {
		if !s.filter.Match(field.Key) {
			continue
		}
		value, ok := field.Value.(string)
		if !ok {
			continue
		}
		result, ok := s.match(value)
		if !ok {
			continue
		}

		target := s.Target
		if target == "" {
			target = field.Key
		}
		m.AddField(target, result)
	}
}
