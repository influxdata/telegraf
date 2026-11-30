package regex

import (
	"regexp"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/config"
	"github.com/influxdata/telegraf/metric"
	"github.com/influxdata/telegraf/testutil"
)

func TestSwitchConfigParsing(t *testing.T) {
	c := config.NewConfig()
	cfg := []byte(`
[[processors.regex]]
  [[processors.regex.field_switch]]
    field = "message"
    target = "status"
    switch = [
      { pattern = 'DB client connected', value = "ignore" },
      { pattern = 'login of user \w+ failed', value = "warning" },
      { value = "unknown" },
    ]
  [[processors.regex.tag_switch]]
    tag = "path"
    switch = [
      { pattern = '^/api/(\w+)', value = "/api/${1}" },
    ]
`)
	require.NoError(t, c.LoadConfigData(cfg, config.EmptySourcePath))
	require.Len(t, c.Processors, 1)

	wrapped, ok := c.Processors[0].Processor.(interface{ Unwrap() telegraf.Processor })
	require.True(t, ok)
	plugin, ok := wrapped.Unwrap().(*Regex)
	require.True(t, ok)

	require.Len(t, plugin.FieldSwitch, 1)
	require.Equal(t, "message", plugin.FieldSwitch[0].Field)
	require.Equal(t, "status", plugin.FieldSwitch[0].Target)
	require.Len(t, plugin.FieldSwitch[0].Cases, 3)
	require.Equal(t, `login of user \w+ failed`, plugin.FieldSwitch[0].Cases[1].Pattern)
	require.Equal(t, "warning", plugin.FieldSwitch[0].Cases[1].Value)
	require.Empty(t, plugin.FieldSwitch[0].Cases[2].Pattern)
	require.Equal(t, "unknown", plugin.FieldSwitch[0].Cases[2].Value)

	require.Len(t, plugin.TagSwitch, 1)
	require.Equal(t, "path", plugin.TagSwitch[0].Tag)
	require.Empty(t, plugin.TagSwitch[0].Target)
	require.Equal(t, "/api/${1}", plugin.TagSwitch[0].Cases[0].Value)
}

func TestSwitchInitFail(t *testing.T) {
	tests := []struct {
		name     string
		plugin   *Regex
		expected string
	}{
		{
			name:     "field switch without field",
			plugin:   &Regex{FieldSwitch: []switcher{{Cases: []switchCase{{Value: "x"}}}}},
			expected: "'field_switch' 1: 'field' required",
		},
		{
			name:     "tag switch without tag",
			plugin:   &Regex{TagSwitch: []switcher{{Cases: []switchCase{{Value: "x"}}}}},
			expected: "'tag_switch' 1: 'tag' required",
		},
		{
			name:     "field switch with tag",
			plugin:   &Regex{FieldSwitch: []switcher{{Field: "a", Tag: "b", Cases: []switchCase{{Value: "x"}}}}},
			expected: "'field_switch' 1: 'tag' is not allowed, use 'field'",
		},
		{
			name:     "tag switch with field",
			plugin:   &Regex{TagSwitch: []switcher{{Tag: "a", Field: "b", Cases: []switchCase{{Value: "x"}}}}},
			expected: "'tag_switch' 1: 'field' is not allowed, use 'tag'",
		},
		{
			name:     "no cases",
			plugin:   &Regex{FieldSwitch: []switcher{{Field: "a"}}},
			expected: "'field_switch' 1: 'switch' requires at least one case",
		},
		{
			name: "default case not last",
			plugin: &Regex{FieldSwitch: []switcher{{Field: "a", Cases: []switchCase{
				{Value: "default"},
				{Pattern: "x", Value: "x"},
			}}}},
			expected: "'field_switch' 1: case 1: the default case without 'pattern' must be the last one",
		},
		{
			name: "case without value",
			plugin: &Regex{FieldSwitch: []switcher{{Field: "a", Cases: []switchCase{
				{Pattern: "x"},
			}}}},
			expected: "'field_switch' 1: case 1: 'value' required",
		},
		{
			name: "unknown numbered group",
			plugin: &Regex{FieldSwitch: []switcher{{Field: "a", Cases: []switchCase{
				{Pattern: `^(\w+)`, Value: "${2}"},
			}}}},
			expected: "'field_switch' 1: case 1: 'value' references group 2 but the pattern has 1 group(s)",
		},
		{
			name: "unknown named group",
			plugin: &Regex{FieldSwitch: []switcher{{Field: "a", Cases: []switchCase{
				{Pattern: `^/(?P<section>\w+)/`, Value: "/${sectoin}"},
			}}}},
			expected: "'field_switch' 1: case 1: 'value' references unknown group \"sectoin\"",
		},
		{
			name: "unbraced reference swallows following characters",
			plugin: &Regex{FieldSwitch: []switcher{{Field: "a", Cases: []switchCase{
				{Pattern: `^(\w+)`, Value: "$1x"},
			}}}},
			expected: "'field_switch' 1: case 1: 'value' references unknown group \"1x\"",
		},
		{
			name: "second switch is named in the error",
			plugin: &Regex{TagSwitch: []switcher{
				{Tag: "a", Cases: []switchCase{{Value: "x"}}},
				{Tag: "b"},
			}},
			expected: "'tag_switch' 2: 'switch' requires at least one case",
		},
		{
			name: "invalid pattern",
			plugin: &Regex{TagSwitch: []switcher{{Tag: "a", Cases: []switchCase{
				{Pattern: "x", Value: "x"},
				{Pattern: "(", Value: "y"},
			}}}},
			expected: "'tag_switch' 1: case 2: error parsing regexp",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.plugin.Log = testutil.Logger{}
			require.ErrorContains(t, tt.plugin.Init(), tt.expected)
		})
	}
}

// TestSwitchGroupReferences checks that exactly the values whose group
// references regexp.Expand would turn into nothing are rejected.
func TestSwitchGroupReferences(t *testing.T) {
	tests := []struct {
		value    string
		expanded string
		expected string
	}{
		{value: "${1}-${name}-$1", expanded: "a-a-a"},
		{value: "$$1", expanded: "$1"},
		{value: "cost: $", expanded: "cost: $"},
		{value: "${a b}", expanded: "${a b}"},
		{value: "${+1}", expanded: "${+1}"},
		{value: "${x $1}", expanded: "${x a}"},
		{value: "$2", expected: "references group 2 but the pattern has 1 group(s)"},
		{value: "${x $2}", expected: "references group 2"},
		{value: "$01", expected: `references unknown group "01"`},
		{value: "${01}", expected: `references unknown group "01"`},
		{value: "$1x", expected: `references unknown group "1x"`},
		{value: "$1é", expected: `references unknown group "1é"`},
		{value: "$namé", expected: `references unknown group "namé"`},
		{value: "$1234567890", expected: `references unknown group "1234567890"`},
	}
	re := regexp.MustCompile(`(?P<name>a)`)
	for _, tt := range tests {
		t.Run(tt.value, func(t *testing.T) {
			err := checkGroupReferences(re, tt.value)
			if tt.expected != "" {
				require.ErrorContains(t, err, tt.expected)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.expanded, re.ReplaceAllString("a", tt.value))
		})
	}
}

func TestSwitchApply(t *testing.T) {
	now := time.Unix(1700000000, 0)
	// Init stores the compiled patterns in the cases, so every test gets its own
	logCases := func() []switchCase {
		return []switchCase{
			{Pattern: "DB client connected", Value: "ignore"},
			{Pattern: `login of user \w+ failed`, Value: "warning"},
			{Pattern: "shutting down|intrusion", Value: "critical"},
		}
	}
	withDefault := func() []switchCase {
		return append(logCases(), switchCase{Value: "unknown"})
	}

	tests := []struct {
		name     string
		plugin   *Regex
		input    telegraf.Metric
		expected telegraf.Metric
	}{
		{
			name:   "first match wins",
			plugin: &Regex{FieldSwitch: []switcher{{Field: "message", Target: "status", Cases: withDefault()}}},
			input: metric.New("syslog", nil,
				map[string]any{"message": "login of user bob failed, intrusion suspected"}, now),
			expected: metric.New("syslog", nil,
				map[string]any{"message": "login of user bob failed, intrusion suspected", "status": "warning"}, now),
		},
		{
			name:     "default when nothing matches",
			plugin:   &Regex{FieldSwitch: []switcher{{Field: "message", Target: "status", Cases: withDefault()}}},
			input:    metric.New("syslog", nil, map[string]any{"message": "something else"}, now),
			expected: metric.New("syslog", nil, map[string]any{"message": "something else", "status": "unknown"}, now),
		},
		{
			name:     "no match without default leaves the metric untouched",
			plugin:   &Regex{FieldSwitch: []switcher{{Field: "message", Target: "status", Cases: logCases()}}},
			input:    metric.New("syslog", nil, map[string]any{"message": "something else"}, now),
			expected: metric.New("syslog", nil, map[string]any{"message": "something else"}, now),
		},
		{
			name:     "missing field leaves the metric untouched",
			plugin:   &Regex{FieldSwitch: []switcher{{Field: "message", Target: "status", Cases: withDefault()}}},
			input:    metric.New("cpu", nil, map[string]any{"usage": 42.0}, now),
			expected: metric.New("cpu", nil, map[string]any{"usage": 42.0}, now),
		},
		{
			name:     "non-string field leaves the metric untouched",
			plugin:   &Regex{FieldSwitch: []switcher{{Field: "message", Target: "status", Cases: withDefault()}}},
			input:    metric.New("syslog", nil, map[string]any{"message": int64(42)}, now),
			expected: metric.New("syslog", nil, map[string]any{"message": int64(42)}, now),
		},
		{
			name:     "target defaults to the source",
			plugin:   &Regex{FieldSwitch: []switcher{{Field: "message", Cases: withDefault()}}},
			input:    metric.New("syslog", nil, map[string]any{"message": "DB client connected"}, now),
			expected: metric.New("syslog", nil, map[string]any{"message": "ignore"}, now),
		},
		{
			name: "numbered group",
			plugin: &Regex{FieldSwitch: []switcher{{Field: "request", Target: "route", Cases: []switchCase{
				{Pattern: `^/api/(\w+)/\d+`, Value: "/api/${1}/:id"},
				{Pattern: `^/(?P<section>\w+)/`, Value: "/${section}"},
			}}}},
			input: metric.New("access_log", nil, map[string]any{"request": "/api/users/42?x=1"}, now),
			expected: metric.New("access_log", nil,
				map[string]any{"request": "/api/users/42?x=1", "route": "/api/users/:id"}, now),
		},
		{
			name: "named group",
			plugin: &Regex{FieldSwitch: []switcher{{Field: "request", Target: "route", Cases: []switchCase{
				{Pattern: `^/api/(\w+)/\d+`, Value: "/api/${1}/:id"},
				{Pattern: `^/(?P<section>\w+)/`, Value: "/${section}"},
			}}}},
			input:    metric.New("access_log", nil, map[string]any{"request": "/docs/intro"}, now),
			expected: metric.New("access_log", nil, map[string]any{"request": "/docs/intro", "route": "/docs"}, now),
		},
		{
			name: "dollar sign is escaped",
			plugin: &Regex{FieldSwitch: []switcher{{Field: "price", Target: "currency", Cases: []switchCase{
				{Pattern: `^\d+ USD$`, Value: "$$"},
			}}}},
			input:    metric.New("shop", nil, map[string]any{"price": "12 USD"}, now),
			expected: metric.New("shop", nil, map[string]any{"price": "12 USD", "currency": "$"}, now),
		},
		{
			name: "default value is taken literally",
			plugin: &Regex{FieldSwitch: []switcher{{Field: "price", Target: "currency", Cases: []switchCase{
				{Pattern: `^\d+ EUR$`, Value: "EUR"},
				{Value: "${1}"},
			}}}},
			input:    metric.New("shop", nil, map[string]any{"price": "12 USD"}, now),
			expected: metric.New("shop", nil, map[string]any{"price": "12 USD", "currency": "${1}"}, now),
		},
		{
			name: "tag switch",
			plugin: &Regex{TagSwitch: []switcher{{Tag: "level", Target: "severity", Cases: []switchCase{
				{Pattern: "(?i)^(err|error|crit)", Value: "error"},
				{Pattern: "(?i)^warn", Value: "warning"},
				{Value: "info"},
			}}}},
			input:    metric.New("app", map[string]string{"level": "ERR"}, map[string]any{"value": 1}, now),
			expected: metric.New("app", map[string]string{"level": "ERR", "severity": "error"}, map[string]any{"value": 1}, now),
		},
		{
			name: "empty field result is not written",
			plugin: &Regex{FieldSwitch: []switcher{{Field: "message", Cases: []switchCase{
				{Pattern: "^(x)?y", Value: "${1}"},
				{Value: "fallback"},
			}}}},
			input:    metric.New("syslog", nil, map[string]any{"message": "y"}, now),
			expected: metric.New("syslog", nil, map[string]any{"message": "y"}, now),
		},
		{
			name: "empty tag result is not written",
			plugin: &Regex{TagSwitch: []switcher{{Tag: "level", Cases: []switchCase{
				{Pattern: "^(x)?y", Value: "${1}"},
			}}}},
			input:    metric.New("app", map[string]string{"level": "y"}, map[string]any{"value": 1}, now),
			expected: metric.New("app", map[string]string{"level": "y"}, map[string]any{"value": 1}, now),
		},
		{
			name: "tag target defaults to the source",
			plugin: &Regex{TagSwitch: []switcher{{Tag: "level", Cases: []switchCase{
				{Pattern: "(?i)^warn", Value: "warning"},
			}}}},
			input:    metric.New("app", map[string]string{"level": "WARN"}, map[string]any{"value": 1}, now),
			expected: metric.New("app", map[string]string{"level": "warning"}, map[string]any{"value": 1}, now),
		},
		{
			name: "missing tag leaves the metric untouched",
			plugin: &Regex{TagSwitch: []switcher{{Tag: "level", Target: "severity", Cases: []switchCase{
				{Value: "info"},
			}}}},
			input:    metric.New("app", nil, map[string]any{"value": 1}, now),
			expected: metric.New("app", nil, map[string]any{"value": 1}, now),
		},
		{
			name: "switches see converted values",
			plugin: &Regex{
				Tags: []converter{{Key: "resp_code", Pattern: `^(\d)\d\d$`, Replacement: "${1}xx"}},
				TagSwitch: []switcher{{Tag: "resp_code", Target: "result", Cases: []switchCase{
					{Pattern: "^2xx$", Value: "ok"},
					{Value: "failed"},
				}}},
			},
			input:    metric.New("access_log", map[string]string{"resp_code": "204"}, map[string]any{"value": 1}, now),
			expected: metric.New("access_log", map[string]string{"resp_code": "2xx", "result": "ok"}, map[string]any{"value": 1}, now),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.plugin.Log = testutil.Logger{}
			require.NoError(t, tt.plugin.Init())
			actual := tt.plugin.Apply(tt.input)
			testutil.RequireMetricsEqual(t, []telegraf.Metric{tt.expected}, actual)
		})
	}
}
