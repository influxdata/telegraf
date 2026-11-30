package regex

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/influxdata/telegraf"
)

type switchCase struct {
	Pattern string `toml:"pattern"`
	Value   string `toml:"value"`

	re       *regexp.Regexp
	template bool
}

// switcher maps the value of one tag or field to the value of the first
// case whose pattern matches, like a switch statement.
type switcher struct {
	Field  string       `toml:"field"`
	Tag    string       `toml:"tag"`
	Target string       `toml:"target"`
	Cases  []switchCase `toml:"switch"`

	key   string
	apply func(m telegraf.Metric)
}

func (s *switcher) setup(isTag bool) error {
	if isTag {
		if s.Field != "" {
			return errors.New("'field' is not allowed, use 'tag'")
		}
		s.key = s.Tag
	} else {
		if s.Tag != "" {
			return errors.New("'tag' is not allowed, use 'field'")
		}
		s.key = s.Field
	}
	if s.key == "" {
		if isTag {
			return errors.New("'tag' required")
		}
		return errors.New("'field' required")
	}
	if s.Target == "" {
		s.Target = s.key
	}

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
		if err := checkGroupReferences(re, c.Value); err != nil {
			return fmt.Errorf("case %d: %w", i+1, err)
		}
		c.re = re
		c.template = strings.Contains(c.Value, "$")
	}

	if isTag {
		s.apply = s.applyTag
	} else {
		s.apply = s.applyField
	}
	return nil
}

// checkGroupReferences rejects $name and ${name} references in the value
// that do not exist in the pattern, as they would silently expand to nothing.
// It parses the value like regexp.Regexp.Expand does.
func checkGroupReferences(re *regexp.Regexp, value string) error {
	for {
		i := strings.IndexByte(value, '$')
		if i < 0 {
			return nil
		}
		value = value[i+1:]
		if strings.HasPrefix(value, "$") {
			value = value[1:]
			continue
		}
		name, num, rest := extractGroupReference(value)
		if name == "" {
			// Expand writes a '$' without a valid reference literally
			continue
		}
		value = rest
		if num >= 0 {
			if num > re.NumSubexp() {
				return fmt.Errorf("'value' references group %d but the pattern has %d group(s)", num, re.NumSubexp())
			}
			continue
		}
		if !slices.Contains(re.SubexpNames()[1:], name) {
			return fmt.Errorf("'value' references unknown group %q", name)
		}
	}
}

// extractGroupReference mirrors the unexported extract function of the
// regexp package: it parses a name or {name} following a '$'. The name is
// empty if there is no valid reference. The number is -1 if the name is not a
// group index, which includes zero-padded numbers.
func extractGroupReference(str string) (name string, num int, rest string) {
	if str == "" {
		return "", 0, ""
	}
	brace := false
	if str[0] == '{' {
		brace = true
		str = str[1:]
	}
	i := 0
	for i < len(str) {
		r, size := utf8.DecodeRuneInString(str[i:])
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' {
			break
		}
		i += size
	}
	if i == 0 {
		return "", 0, ""
	}
	name = str[:i]
	if brace {
		if i >= len(str) || str[i] != '}' {
			return "", 0, ""
		}
		i++
	}

	num = 0
	for j := 0; j < len(name); j++ {
		if name[j] < '0' || '9' < name[j] || num >= 1e8 {
			num = -1
			break
		}
		num = num*10 + int(name[j]) - '0'
	}
	if name[0] == '0' && len(name) > 1 {
		num = -1
	}
	return name, num, str[i:]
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
		if !c.template {
			if c.re.MatchString(value) {
				return c.Value, true
			}
			continue
		}
		if idx := c.re.FindStringSubmatchIndex(value); idx != nil {
			result := string(c.re.ExpandString(nil, c.Value, value, idx))
			return result, result != ""
		}
	}
	return "", false
}

func (s *switcher) applyTag(m telegraf.Metric) {
	value, ok := m.GetTag(s.key)
	if !ok {
		return
	}
	if result, ok := s.match(value); ok {
		m.AddTag(s.Target, result)
	}
}

func (s *switcher) applyField(m telegraf.Metric) {
	raw, ok := m.GetField(s.key)
	if !ok {
		return
	}
	value, ok := raw.(string)
	if !ok {
		return
	}
	if result, ok := s.match(value); ok {
		m.AddField(s.Target, result)
	}
}
