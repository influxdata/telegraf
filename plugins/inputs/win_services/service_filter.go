package win_services

import (
	"strings"

	"github.com/influxdata/telegraf/filter"
)

type serviceFilter struct {
	include filter.Filter
	exclude filter.Filter
}

func newServiceFilter(servicesInclude, servicesExclude []string) (*serviceFilter, error) {
	// For case insensitive comparison (see issue #8796) we need to transform the
	// services to lowercase.
	includes := make([]string, 0, len(servicesInclude))
	for _, service := range servicesInclude {
		includes = append(includes, strings.ToLower(service))
	}
	excludes := make([]string, 0, len(servicesExclude))
	for _, service := range servicesExclude {
		excludes = append(excludes, strings.ToLower(service))
	}

	include, err := filter.Compile(includes)
	if err != nil {
		return nil, err
	}
	exclude, err := filter.Compile(excludes)
	if err != nil {
		return nil, err
	}

	return &serviceFilter{include: include, exclude: exclude}, nil
}

func (f *serviceFilter) match(serviceName, displayName string) bool {
	serviceName = strings.ToLower(serviceName)

	// Keep exclusions tied to the service name and ensure they take precedence
	// over an include matching the display name.
	if f.exclude != nil && f.exclude.Match(serviceName) {
		return false
	}
	if f.include == nil {
		return true
	}

	return f.include.Match(serviceName) || f.include.Match(strings.ToLower(displayName))
}
