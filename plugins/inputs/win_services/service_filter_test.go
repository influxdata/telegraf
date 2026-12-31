package win_services

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/influxdata/telegraf/filter"
)

func TestServiceFilterMatch(t *testing.T) {
	tests := []struct {
		name         string
		includes     []string
		excludes     []string
		serviceName  string
		displayName  string
		expectedBool bool
	}{
		{
			name:         "no filters",
			serviceName:  "Spooler",
			displayName:  "Print Spooler",
			expectedBool: true,
		},
		{
			name:         "exact display name",
			includes:     []string{"TS_XML_SE"},
			serviceName:  "157BC8F6-E78B-AE40-AD85-75D25D5E0E2A",
			displayName:  "TS_XML_SE",
			expectedBool: true,
		},
		{
			name:         "display name glob",
			includes:     []string{"M3OUT_*"},
			serviceName:  "M3OUT Runtime",
			displayName:  "M3OUT_Dispatcher",
			expectedBool: true,
		},
		{
			name:         "case insensitive display name",
			includes:     []string{"streamserve management gateway 16.6"},
			serviceName:  "StreamServeBackend",
			displayName:  "StreamServe Management Gateway 16.6",
			expectedBool: true,
		},
		{
			name:         "existing exact service name",
			includes:     []string{"lanmanserver"},
			serviceName:  "LanmanServer",
			displayName:  "Server",
			expectedBool: true,
		},
		{
			name:         "existing service name glob",
			includes:     []string{"spool*"},
			serviceName:  "Spooler",
			displayName:  "Print Spooler",
			expectedBool: true,
		},
		{
			name:        "no service or display name match",
			includes:    []string{"TS_MISSING_*"},
			serviceName: "Spooler",
			displayName: "Print Spooler",
		},
		{
			name:        "service name exclusion overrides display name inclusion",
			includes:    []string{"TS_*"},
			excludes:    []string{"157BC8F6-*"},
			serviceName: "157BC8F6-E78B-AE40-AD85-75D25D5E0E2A",
			displayName: "TS_XML_SE",
		},
		{
			name:         "display name does not trigger service name exclusion",
			excludes:     []string{"TS_*"},
			serviceName:  "157BC8F6-E78B-AE40-AD85-75D25D5E0E2A",
			displayName:  "TS_XML_SE",
			expectedBool: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			serviceFilter, err := newServiceFilter(tt.includes, tt.excludes)
			require.NoError(t, err)
			require.Equal(t, tt.expectedBool, serviceFilter.match(tt.serviceName, tt.displayName))
		})
	}
}

func TestServiceFilterErrors(t *testing.T) {
	tests := []struct {
		name     string
		includes []string
		excludes []string
	}{
		{name: "invalid include", includes: []string{"["}},
		{name: "invalid exclude", excludes: []string{"["}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, expectedErr := filter.NewIncludeExcludeFilter(tt.includes, tt.excludes)
			require.Error(t, expectedErr)

			_, err := newServiceFilter(tt.includes, tt.excludes)
			require.EqualError(t, err, expectedErr.Error())
		})
	}
}
