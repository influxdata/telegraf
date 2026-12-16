package postgresql

import "github.com/influxdata/telegraf/filter"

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
