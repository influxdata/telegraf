package postgresql

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/influxdata/toml"
	"github.com/influxdata/toml/ast"

	"github.com/influxdata/telegraf/filter"
)

type timestampFieldRule struct {
	Format   string
	Patterns []string
}

type timestampFieldRules []timestampFieldRule

type timestampFieldTOML string

func (source *timestampFieldTOML) UnmarshalTOML(input []byte) error {
	*source = timestampFieldTOML(input)
	return nil
}

func (rules *timestampFieldRules) UnmarshalTOML(decode func(any) error) error {
	var formats map[string][]string
	if err := decode(&formats); err != nil {
		return err
	}
	if len(formats) == 0 {
		*rules = nil
		return nil
	}

	// Use the source for positions and the decoded values for environment substitution.
	var source timestampFieldTOML
	if err := decode(&source); err != nil {
		return err
	}
	_, entries, ok := strings.Cut(string(source), "\n")
	if !ok {
		return errors.New("timestamp_fields must be declared as a TOML table to preserve format order")
	}
	table, err := toml.Parse([]byte(entries))
	if err != nil {
		return err
	}

	type positionedFormat struct {
		format string
		start  int
	}
	ordered := make([]positionedFormat, 0, len(formats))
	for format := range formats {
		entry, ok := table.Fields[format].(*ast.KeyValue)
		if !ok {
			return fmt.Errorf("cannot determine the configuration order of timestamp_fields format %q", format)
		}
		ordered = append(ordered, positionedFormat{format: format, start: entry.Value.Pos()})
	}
	slices.SortFunc(ordered, func(left, right positionedFormat) int {
		return cmp.Compare(left.start, right.start)
	})
	parsed := make(timestampFieldRules, 0, len(ordered))
	for _, entry := range ordered {
		parsed = append(parsed, timestampFieldRule{Format: entry.format, Patterns: formats[entry.format]})
	}
	*rules = parsed
	return nil
}

type timestampFieldPattern struct {
	format string
	filter filter.Filter
}

func (p *Postgresql) timestampFieldFormat(name string) string {
	for _, candidate := range p.timestampFieldPatterns {
		if candidate.filter.Match(name) {
			return candidate.format
		}
	}
	return ""
}
