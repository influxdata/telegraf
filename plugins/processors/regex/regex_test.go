package regex

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/config"
	"github.com/influxdata/telegraf/metric"
	"github.com/influxdata/telegraf/plugins/processors"
	"github.com/influxdata/telegraf/testutil"
)

func newM1() telegraf.Metric {
	return metric.New(
		"access_log",
		map[string]string{
			"verb":      "GET",
			"resp_code": "200",
		},
		map[string]any{
			"request": "/users/42/",
		},
		time.Now(),
	)
}

func newM2() telegraf.Metric {
	return metric.New(
		"access_log",
		map[string]string{
			"verb":      "GET",
			"resp_code": "200",
		},
		map[string]any{
			"request":       "/api/search/?category=plugins&q=regex&sort=asc",
			"ignore_number": int64(200),
			"ignore_bool":   true,
		},
		time.Now(),
	)
}

func newUUIDTags() telegraf.Metric {
	m1 := metric.New("access_log",
		map[string]string{
			"compound": "other-18cb0b46-73b8-4084-9fc4-5105f32a8a68",
			"simple":   "d60be57c-2f43-4e4f-a68a-4ca8204bae41",
			"control":  "not_uuid",
		},
		map[string]any{
			"request": "/users/42/",
		},
		time.Now(),
	)
	return m1
}

func TestFieldConversions(t *testing.T) {
	tests := []struct {
		message        string
		converter      converter
		expectedFields map[string]any
	}{
		{
			message: "Should change existing field",
			converter: converter{
				Key:         "request",
				Pattern:     "^/users/\\d+/$",
				Replacement: "/users/{id}/",
			},
			expectedFields: map[string]any{
				"request": "/users/{id}/",
			},
		},
		{
			message: "Should add new field",
			converter: converter{
				Key:         "request",
				Pattern:     "^/users/\\d+/$",
				Replacement: "/users/{id}/",
				ResultKey:   "normalized_request",
			},
			expectedFields: map[string]any{
				"request":            "/users/42/",
				"normalized_request": "/users/{id}/",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.message, func(t *testing.T) {
			regex := Regex{
				Fields: []converter{tt.converter},
				Log:    testutil.Logger{},
			}
			require.NoError(t, regex.Init())

			processed := regex.Apply(newM1())

			expectedTags := map[string]string{
				"verb":      "GET",
				"resp_code": "200",
			}

			require.Equal(t, tt.expectedFields, processed[0].Fields(), tt.message)
			require.Equal(t, expectedTags, processed[0].Tags(), "Should not change tags")
			require.Equal(t, "access_log", processed[0].Name(), "Should not change name")
		})
	}
}

func TestTagConversions(t *testing.T) {
	tests := []struct {
		message      string
		converter    converter
		expectedTags map[string]string
	}{
		{
			message: "Should change existing tag",
			converter: converter{
				Key:         "resp_code",
				Pattern:     "^(\\d)\\d\\d$",
				Replacement: "${1}xx",
			},
			expectedTags: map[string]string{
				"verb":      "GET",
				"resp_code": "2xx",
			},
		},
		{
			message: "Should append to existing tag",
			converter: converter{
				Key:         "verb",
				Pattern:     "^(.*)$",
				Replacement: " (${1})",
				ResultKey:   "resp_code",
				Append:      true,
			},
			expectedTags: map[string]string{
				"verb":      "GET",
				"resp_code": "200 (GET)",
			},
		},
		{
			message: "Should add new tag",
			converter: converter{
				Key:         "resp_code",
				Pattern:     "^(\\d)\\d\\d$",
				Replacement: "${1}xx",
				ResultKey:   "resp_code_group",
			},
			expectedTags: map[string]string{
				"verb":            "GET",
				"resp_code":       "200",
				"resp_code_group": "2xx",
			},
		},
	}

	for _, test := range tests {
		regex := Regex{
			Tags: []converter{test.converter},
			Log:  testutil.Logger{},
		}
		require.NoError(t, regex.Init())

		processed := regex.Apply(newM1())

		expectedFields := map[string]any{
			"request": "/users/42/",
		}

		require.Equal(t, expectedFields, processed[0].Fields(), test.message, "Should not change fields")
		require.Equal(t, test.expectedTags, processed[0].Tags(), test.message)
		require.Equal(t, "access_log", processed[0].Name(), "Should not change name")
	}
}

func TestTagConversionsVisitAllTags(t *testing.T) {
	tests := []struct {
		name      string
		converter converter
		expected  map[string]string
	}{
		{
			name: "result key",
			converter: converter{
				Key:         "*_code",
				Pattern:     `^(\d)\d\d$`,
				Replacement: "${1}xx",
				ResultKey:   "a_class",
			},
			expected: map[string]string{"aa": "x", "b_code": "200", "c_code": "404", "a_class": "4xx"},
		},
		{
			name: "named groups",
			converter: converter{
				Key:     "*_code",
				Pattern: `^(?P<a_class>\d)\d\d$`,
			},
			expected: map[string]string{"aa": "x", "b_code": "200", "c_code": "404", "a_class": "4"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plugin := &Regex{Tags: []converter{tt.converter}, Log: testutil.Logger{}}
			require.NoError(t, plugin.Init())

			m := metric.New("app", map[string]string{"b_code": "200", "c_code": "404"}, map[string]any{"value": 1}, time.Unix(0, 0))
			// Adding a tag, as an earlier processor might, leaves spare capacity
			// in the tag list, so tags added by the conversion are inserted in place
			m.AddTag("aa", "x")

			processed := plugin.Apply(m)
			require.Equal(t, tt.expected, processed[0].Tags())
		})
	}
}

func TestMetricNameConversions(t *testing.T) {
	inputTemplate := []telegraf.Metric{
		metric.New(
			"access_log",
			map[string]string{
				"verb":      "GET",
				"resp_code": "200",
			},
			map[string]any{
				"request": "/users/42/",
			},
			time.Unix(1627646243, 0),
		),
		metric.New(
			"access_log",
			map[string]string{
				"verb":      "GET",
				"resp_code": "200",
			},
			map[string]any{
				"request":       "/api/search/?category=plugins&q=regex&sort=asc",
				"ignore_number": int64(200),
				"ignore_bool":   true,
			},
			time.Unix(1627646253, 0),
		),
		metric.New(
			"error_log",
			map[string]string{
				"verb":      "GET",
				"resp_code": "404",
			},
			map[string]any{
				"request":       "/api/search/?category=plugins&q=regex&sort=asc",
				"ignore_number": int64(404),
				"ignore_flag":   true,
				"error_message": "request too silly",
			},
			time.Unix(1627646263, 0),
		),
	}

	tests := []struct {
		name      string
		converter converter
		expected  []telegraf.Metric
	}{
		{
			name: "Should change metric name",
			converter: converter{
				Pattern:     "^(\\w+)_log$",
				Replacement: "${1}",
			},
			expected: []telegraf.Metric{
				metric.New(
					"access",
					map[string]string{
						"verb":      "GET",
						"resp_code": "200",
					},
					map[string]any{
						"request": "/users/42/",
					},
					time.Unix(1627646243, 0),
				),
				metric.New(
					"access",
					map[string]string{
						"verb":      "GET",
						"resp_code": "200",
					},
					map[string]any{
						"request":       "/api/search/?category=plugins&q=regex&sort=asc",
						"ignore_number": int64(200),
						"ignore_bool":   true,
					},
					time.Unix(1627646253, 0),
				),
				metric.New(
					"error",
					map[string]string{
						"verb":      "GET",
						"resp_code": "404",
					},
					map[string]any{
						"request":       "/api/search/?category=plugins&q=regex&sort=asc",
						"ignore_number": int64(404),
						"ignore_flag":   true,
						"error_message": "request too silly",
					},
					time.Unix(1627646263, 0),
				),
			},
		},
	}

	for _, test := range tests {
		// Copy the inputs as they will be modified by the processor
		input := make([]telegraf.Metric, 0, len(inputTemplate))
		for _, m := range inputTemplate {
			input = append(input, m.Copy())
		}

		t.Run(test.name, func(t *testing.T) {
			regex := Regex{
				MetricRename: []converter{test.converter},
				Log:          testutil.Logger{},
			}
			require.NoError(t, regex.Init())

			actual := regex.Apply(input...)
			testutil.RequireMetricsEqual(t, test.expected, actual)
		})
	}
}

func TestFieldRenameConversions(t *testing.T) {
	inputTemplate := []telegraf.Metric{
		metric.New(
			"access_log",
			map[string]string{
				"verb":      "GET",
				"resp_code": "200",
			},
			map[string]any{
				"request": "/users/42/",
			},
			time.Unix(1627646243, 0),
		),
		metric.New(
			"access_log",
			map[string]string{
				"verb":      "GET",
				"resp_code": "200",
			},
			map[string]any{
				"request":       "/api/search/?category=plugins&q=regex&sort=asc",
				"ignore_number": int64(200),
				"ignore_bool":   true,
			},
			time.Unix(1627646253, 0),
		),
		metric.New(
			"error_log",
			map[string]string{
				"verb":      "GET",
				"resp_code": "404",
			},
			map[string]any{
				"request":       "/api/search/?category=plugins&q=regex&sort=asc",
				"ignore_number": int64(404),
				"ignore_flag":   true,
				"error_message": "request too silly",
			},
			time.Unix(1627646263, 0),
		),
	}

	tests := []struct {
		name      string
		converter converter
		expected  []telegraf.Metric
	}{
		{
			name: "Should change field name",
			converter: converter{
				Pattern:     "^(?:ignore|error)_(\\w+)$",
				Replacement: "result_${1}",
			},
			expected: []telegraf.Metric{
				metric.New(
					"access_log",
					map[string]string{
						"verb":      "GET",
						"resp_code": "200",
					},
					map[string]any{
						"request": "/users/42/",
					},
					time.Unix(1627646243, 0),
				),
				metric.New(
					"access_log",
					map[string]string{
						"verb":      "GET",
						"resp_code": "200",
					},
					map[string]any{
						"request":       "/api/search/?category=plugins&q=regex&sort=asc",
						"result_number": int64(200),
						"result_bool":   true,
					},
					time.Unix(1627646253, 0),
				),
				metric.New(
					"error_log",
					map[string]string{
						"verb":      "GET",
						"resp_code": "404",
					},
					map[string]any{
						"request":        "/api/search/?category=plugins&q=regex&sort=asc",
						"result_number":  int64(404),
						"result_flag":    true,
						"result_message": "request too silly",
					},
					time.Unix(1627646263, 0),
				),
			},
		},
		{
			name: "Should keep existing field name",
			converter: converter{
				Pattern:     "^(?:ignore|error)_(\\w+)$",
				Replacement: "request",
			},
			expected: []telegraf.Metric{
				metric.New(
					"access_log",
					map[string]string{
						"verb":      "GET",
						"resp_code": "200",
					},
					map[string]any{
						"request": "/users/42/",
					},
					time.Unix(1627646243, 0),
				),
				metric.New(
					"access_log",
					map[string]string{
						"verb":      "GET",
						"resp_code": "200",
					},
					map[string]any{
						"request":       "/api/search/?category=plugins&q=regex&sort=asc",
						"ignore_number": int64(200),
						"ignore_bool":   true,
					},
					time.Unix(1627646253, 0),
				),
				metric.New(
					"error_log",
					map[string]string{
						"verb":      "GET",
						"resp_code": "404",
					},
					map[string]any{
						"request":       "/api/search/?category=plugins&q=regex&sort=asc",
						"ignore_number": int64(404),
						"ignore_flag":   true,
						"error_message": "request too silly",
					},
					time.Unix(1627646263, 0),
				),
			},
		},
		{
			name: "Should overwrite existing field name",
			converter: converter{
				Pattern:     "^ignore_bool$",
				Replacement: "request",
				ResultKey:   "overwrite",
			},
			expected: []telegraf.Metric{
				metric.New(
					"access_log",
					map[string]string{
						"verb":      "GET",
						"resp_code": "200",
					},
					map[string]any{
						"request": "/users/42/",
					},
					time.Unix(1627646243, 0),
				),
				metric.New(
					"access_log",
					map[string]string{
						"verb":      "GET",
						"resp_code": "200",
					},
					map[string]any{
						"ignore_number": int64(200),
						"request":       true,
					},
					time.Unix(1627646253, 0),
				),
				metric.New(
					"error_log",
					map[string]string{
						"verb":      "GET",
						"resp_code": "404",
					},
					map[string]any{
						"request":       "/api/search/?category=plugins&q=regex&sort=asc",
						"ignore_number": int64(404),
						"ignore_flag":   true,
						"error_message": "request too silly",
					},
					time.Unix(1627646263, 0),
				),
			},
		},
	}

	for _, test := range tests {
		// Copy the inputs as they will be modified by the processor
		input := make([]telegraf.Metric, 0, len(inputTemplate))
		for _, m := range inputTemplate {
			input = append(input, m.Copy())
		}

		t.Run(test.name, func(t *testing.T) {
			regex := Regex{
				FieldRename: []converter{test.converter},
				Log:         testutil.Logger{},
			}
			require.NoError(t, regex.Init())

			actual := regex.Apply(input...)
			testutil.RequireMetricsEqual(t, test.expected, actual)
		})
	}
}

func TestTagRenameConversions(t *testing.T) {
	inputTemplate := []telegraf.Metric{
		metric.New(
			"access_log",
			map[string]string{
				"verb":      "GET",
				"resp_code": "200",
			},
			map[string]any{
				"request": "/users/42/",
			},
			time.Unix(1627646243, 0),
		),
		metric.New(
			"access_log",
			map[string]string{
				"verb":      "GET",
				"resp_code": "200",
			},
			map[string]any{
				"request":       "/api/search/?category=plugins&q=regex&sort=asc",
				"ignore_number": int64(200),
				"ignore_bool":   true,
			},
			time.Unix(1627646253, 0),
		),
		metric.New(
			"error_log",
			map[string]string{
				"verb":      "GET",
				"resp_code": "404",
			},
			map[string]any{
				"request":       "/api/search/?category=plugins&q=regex&sort=asc",
				"ignore_number": int64(404),
				"ignore_flag":   true,
				"error_message": "request too silly",
			},
			time.Unix(1627646263, 0),
		),
	}

	tests := []struct {
		name      string
		converter converter
		expected  []telegraf.Metric
	}{
		{
			name: "Should change tag name",
			converter: converter{
				Pattern:     "^resp_(\\w+)$",
				Replacement: "${1}",
			},
			expected: []telegraf.Metric{
				metric.New(
					"access_log",
					map[string]string{
						"verb": "GET",
						"code": "200",
					},
					map[string]any{
						"request": "/users/42/",
					},
					time.Unix(1627646243, 0),
				),
				metric.New(
					"access_log",
					map[string]string{
						"verb": "GET",
						"code": "200",
					},
					map[string]any{
						"request":       "/api/search/?category=plugins&q=regex&sort=asc",
						"ignore_number": int64(200),
						"ignore_bool":   true,
					},
					time.Unix(1627646253, 0),
				),
				metric.New(
					"error_log",
					map[string]string{
						"verb": "GET",
						"code": "404",
					},
					map[string]any{
						"request":       "/api/search/?category=plugins&q=regex&sort=asc",
						"ignore_number": int64(404),
						"ignore_flag":   true,
						"error_message": "request too silly",
					},
					time.Unix(1627646263, 0),
				),
			},
		},
		{
			name: "Should keep existing tag name",
			converter: converter{
				Pattern:     "^resp_(\\w+)$",
				Replacement: "verb",
			},
			expected: []telegraf.Metric{
				metric.New(
					"access_log",
					map[string]string{
						"verb":      "GET",
						"resp_code": "200",
					},
					map[string]any{
						"request": "/users/42/",
					},
					time.Unix(1627646243, 0),
				),
				metric.New(
					"access_log",
					map[string]string{
						"verb":      "GET",
						"resp_code": "200",
					},
					map[string]any{
						"request":       "/api/search/?category=plugins&q=regex&sort=asc",
						"ignore_number": int64(200),
						"ignore_bool":   true,
					},
					time.Unix(1627646253, 0),
				),
				metric.New(
					"error_log",
					map[string]string{
						"verb":      "GET",
						"resp_code": "404",
					},
					map[string]any{
						"request":       "/api/search/?category=plugins&q=regex&sort=asc",
						"ignore_number": int64(404),
						"ignore_flag":   true,
						"error_message": "request too silly",
					},
					time.Unix(1627646263, 0),
				),
			},
		},
		{
			name: "Should overwrite existing tag name",
			converter: converter{
				Pattern:     "^resp_(\\w+)$",
				Replacement: "verb",
				ResultKey:   "overwrite",
			},
			expected: []telegraf.Metric{
				metric.New(
					"access_log",
					map[string]string{
						"verb": "200",
					},
					map[string]any{
						"request": "/users/42/",
					},
					time.Unix(1627646243, 0),
				),
				metric.New(
					"access_log",
					map[string]string{
						"verb": "200",
					},
					map[string]any{
						"request":       "/api/search/?category=plugins&q=regex&sort=asc",
						"ignore_number": int64(200),
						"ignore_bool":   true,
					},
					time.Unix(1627646253, 0),
				),
				metric.New(
					"error_log",
					map[string]string{
						"verb": "404",
					},
					map[string]any{
						"request":       "/api/search/?category=plugins&q=regex&sort=asc",
						"ignore_number": int64(404),
						"ignore_flag":   true,
						"error_message": "request too silly",
					},
					time.Unix(1627646263, 0),
				),
			},
		},
	}

	for _, test := range tests {
		// Copy the inputs as they will be modified by the processor
		input := make([]telegraf.Metric, 0, len(inputTemplate))
		for _, m := range inputTemplate {
			input = append(input, m.Copy())
		}

		t.Run(test.name, func(t *testing.T) {
			regex := Regex{
				TagRename: []converter{test.converter},
				Log:       testutil.Logger{},
			}
			require.NoError(t, regex.Init())

			actual := regex.Apply(input...)
			testutil.RequireMetricsEqual(t, test.expected, actual)
		})
	}
}

func TestMultipleConversions(t *testing.T) {
	regex := Regex{
		Tags: []converter{
			{
				Key:         "resp_code",
				Pattern:     "^(\\d)\\d\\d$",
				Replacement: "${1}xx",
				ResultKey:   "resp_code_group",
			},
			{
				Key:         "resp_code_group",
				Pattern:     "2xx",
				Replacement: "OK",
				ResultKey:   "resp_code_text",
			},
		},
		Fields: []converter{
			{
				Key:         "request",
				Pattern:     "^/api(?P<method>/[\\w/]+)\\S*",
				Replacement: "${method}",
				ResultKey:   "method",
			},
			{
				Key:         "request",
				Pattern:     ".*category=(\\w+).*",
				Replacement: "${1}",
				ResultKey:   "search_category",
			},
		},
		Log: testutil.Logger{},
	}
	require.NoError(t, regex.Init())

	processed := regex.Apply(newM2())

	expectedFields := map[string]any{
		"request":         "/api/search/?category=plugins&q=regex&sort=asc",
		"method":          "/search/",
		"search_category": "plugins",
		"ignore_number":   int64(200),
		"ignore_bool":     true,
	}
	expectedTags := map[string]string{
		"verb":            "GET",
		"resp_code":       "200",
		"resp_code_group": "2xx",
		"resp_code_text":  "OK",
	}

	require.Equal(t, expectedFields, processed[0].Fields())
	require.Equal(t, expectedTags, processed[0].Tags())
}

func TestNamedGroups(t *testing.T) {
	regex := Regex{
		Tags: []converter{
			{
				Key:     "resp_code",
				Pattern: "^(?P<resp_code_group>\\d)\\d\\d$",
			},
		},
		Fields: []converter{
			{
				Key:     "request",
				Pattern: `^/api/(?P<method>\w+)[/?].*category=(?P<search_category>\w+)&(?:.*)`,
			},
		},
		Log: testutil.Logger{},
	}
	require.NoError(t, regex.Init())

	input := metric.New(
		"access_log",
		map[string]string{
			"verb":      "GET",
			"resp_code": "200",
		},
		map[string]any{
			"request":       "/api/search/?category=plugins&q=regex&sort=asc",
			"ignore_number": int64(200),
			"ignore_bool":   true,
		},
		time.Unix(1695243874, 0),
	)

	expected := []telegraf.Metric{
		metric.New(
			"access_log",
			map[string]string{
				"verb":            "GET",
				"resp_code":       "200",
				"resp_code_group": "2",
			},
			map[string]any{
				"request":         "/api/search/?category=plugins&q=regex&sort=asc",
				"method":          "search",
				"search_category": "plugins",
				"ignore_number":   int64(200),
				"ignore_bool":     true,
			},
			time.Unix(1695243874, 0),
		),
	}
	actual := regex.Apply(input)
	testutil.RequireMetricsEqual(t, expected, actual)
}

func TestNoMatches(t *testing.T) {
	tests := []struct {
		message        string
		converter      converter
		expectedFields map[string]any
	}{
		{
			message: "Should not change anything if there is no field with given key",
			converter: converter{
				Key:         "not_exists",
				Pattern:     "\\.*",
				Replacement: "x",
			},
			expectedFields: map[string]any{
				"request": "/users/42/",
			},
		},
		{
			message: "Should not change anything if regex doesn't match",
			converter: converter{
				Key:         "request",
				Pattern:     "not_match",
				Replacement: "x",
			},
			expectedFields: map[string]any{
				"request": "/users/42/",
			},
		},
		{
			message: "Should not emit new tag/field when result_key given but regex doesn't match",
			converter: converter{
				Key:         "request",
				Pattern:     "not_match",
				Replacement: "x",
				ResultKey:   "new_field",
			},
			expectedFields: map[string]any{
				"request": "/users/42/",
			},
		},
	}

	for _, test := range tests {
		regex := Regex{
			Fields: []converter{test.converter},
			Log:    testutil.Logger{},
		}
		require.NoError(t, regex.Init())

		processed := regex.Apply(newM1())

		require.Equal(t, test.expectedFields, processed[0].Fields(), test.message)
	}
}

func BenchmarkConversions(b *testing.B) {
	regex := Regex{
		Tags: []converter{
			{
				Key:         "resp_code",
				Pattern:     "^(\\d)\\d\\d$",
				Replacement: "${1}xx",
				ResultKey:   "resp_code_group",
			},
		},
		Fields: []converter{
			{
				Key:         "request",
				Pattern:     "^/users/\\d+/$",
				Replacement: "/users/{id}/",
			},
		},
		Log: testutil.Logger{},
	}
	require.NoError(b, regex.Init())

	for n := 0; n < b.N; n++ {
		processed := regex.Apply(newM1())
		_ = processed
	}
}

func TestAnyTagConversion(t *testing.T) {
	tests := []struct {
		message      string
		converter    converter
		expectedTags map[string]string
	}{
		{
			message: "Should change existing tag",
			converter: converter{
				Key:         "*",
				Pattern:     "[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}",
				Replacement: "{UUID}",
			},
			expectedTags: map[string]string{
				"compound": "other-{UUID}",
				"simple":   "{UUID}",
				"control":  "not_uuid",
			},
		},
	}

	for _, test := range tests {
		regex := Regex{
			Tags: []converter{test.converter},
			Log:  testutil.Logger{},
		}
		require.NoError(t, regex.Init())

		processed := regex.Apply(newUUIDTags())

		expectedFields := map[string]any{
			"request": "/users/42/",
		}

		require.Equal(t, expectedFields, processed[0].Fields(), test.message, "Should not change fields")
		require.Equal(t, test.expectedTags, processed[0].Tags(), test.message)
		require.Equal(t, "access_log", processed[0].Name(), "Should not change name")
	}
}

func TestAnyFieldConversion(t *testing.T) {
	tests := []struct {
		message        string
		converter      converter
		expectedFields map[string]any
	}{
		{
			message: "Should change existing fields",
			converter: converter{
				Key:         "*",
				Pattern:     "[0-9]{4}",
				Replacement: "{ID}",
			},
			expectedFields: map[string]any{
				"counter": int64(42),
				"id":      "{ID}",
				"user_id": "{ID}",
				"status":  "1",
				"request": "/users/{ID}/",
			},
		},
	}

	for _, test := range tests {
		regex := Regex{
			Fields: []converter{test.converter},
			Log:    testutil.Logger{},
		}
		require.NoError(t, regex.Init())

		input := metric.New("access_log",
			map[string]string{},
			map[string]any{
				"counter": int64(42),
				"id":      "1234",
				"user_id": "2300",
				"status":  "1",
				"request": "/users/2300/",
			},
			time.Now(),
		)

		processed := regex.Apply(input)

		require.Empty(t, processed[0].Tags(), test.message, "Should not change tags")
		require.Equal(t, test.expectedFields, processed[0].Fields(), test.message)
		require.Equal(t, "access_log", processed[0].Name(), "Should not change name")
	}
}

func TestTrackedMetricNotLost(t *testing.T) {
	now := time.Now()

	// Setup raw input and expected output
	inputRaw := metric.New(
		"access_log",
		map[string]string{
			"verb":      "GET",
			"resp_code": "200",
		},
		map[string]any{
			"request":       "/api/search/?category=plugins&q=regex&sort=asc",
			"ignore_number": int64(200),
			"ignore_bool":   true,
		},
		now,
	)

	expected := []telegraf.Metric{
		metric.New(
			"access_log",
			map[string]string{
				"verb":            "GET",
				"resp_code":       "200",
				"resp_code_group": "2xx",
				"resp_code_text":  "OK",
			},
			map[string]any{
				"request":         "/api/search/?category=plugins&q=regex&sort=asc",
				"method":          "/search/",
				"search_category": "plugins",
				"ignore_number":   int64(200),
				"ignore_bool":     true,
			},
			now,
		),
	}

	// Create fake notification for testing
	var mu sync.Mutex
	delivered := make([]telegraf.DeliveryInfo, 0, 1)
	notify := func(di telegraf.DeliveryInfo) {
		mu.Lock()
		defer mu.Unlock()
		delivered = append(delivered, di)
	}

	// Convert raw input to tracking metric
	input, _ := metric.WithTracking(inputRaw, notify)

	// Prepare and start the plugin
	regex := Regex{
		Tags: []converter{
			{
				Key:         "resp_code",
				Pattern:     "^(\\d)\\d\\d$",
				Replacement: "${1}xx",
				ResultKey:   "resp_code_group",
			},
			{
				Key:         "resp_code_group",
				Pattern:     "2xx",
				Replacement: "OK",
				ResultKey:   "resp_code_text",
			},
		},
		Fields: []converter{
			{
				Key:         "request",
				Pattern:     "^/api(?P<method>/[\\w/]+)\\S*",
				Replacement: "${method}",
				ResultKey:   "method",
			},
			{
				Key:         "request",
				Pattern:     ".*category=(\\w+).*",
				Replacement: "${1}",
				ResultKey:   "search_category",
			},
		},
		Log: testutil.Logger{},
	}
	require.NoError(t, regex.Init())

	// Process expected metrics and compare with resulting metrics
	actual := regex.Apply(input)
	testutil.RequireMetricsEqual(t, expected, actual)

	// Simulate output acknowledging delivery
	for _, m := range actual {
		m.Accept()
	}

	// Check delivery
	require.Eventuallyf(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(delivered) == 1
	}, time.Second, 100*time.Millisecond, "%d delivered but %d expected", len(delivered), len(expected))
}

func TestSwitchConfigParsing(t *testing.T) {
	c := config.NewConfig()
	cfg := []byte(`
[[processors.regex]]
  [[processors.regex.field_switch]]
    key = "message"
    target = "status"
    switch = [
      { pattern = 'DB client connected', value = "ignore" },
      { pattern = 'login of user \w+ failed', value = "warning" },
      { value = "unknown" },
    ]
  [[processors.regex.tag_switch]]
    key = "path"
    switch = [
      { pattern = '^/api/(\w+)', value = "/api/${1}" },
    ]
`)
	require.NoError(t, c.LoadConfigData(cfg, config.EmptySourcePath))
	require.Len(t, c.Processors, 1)

	wrapped, ok := c.Processors[0].Processor.(processors.HasUnwrap)
	require.True(t, ok)
	plugin, ok := wrapped.Unwrap().(*Regex)
	require.True(t, ok)

	require.Equal(t, []switcher{{
		Key:    "message",
		Target: "status",
		Cases: []switchCase{
			{Pattern: "DB client connected", Value: "ignore"},
			{Pattern: `login of user \w+ failed`, Value: "warning"},
			{Value: "unknown"},
		},
	}}, plugin.FieldSwitch)
	require.Equal(t, []switcher{{
		Key:   "path",
		Cases: []switchCase{{Pattern: `^/api/(\w+)`, Value: "/api/${1}"}},
	}}, plugin.TagSwitch)
}

func TestSwitchInitFail(t *testing.T) {
	tests := []struct {
		name     string
		plugin   *Regex
		expected string
	}{
		{
			name:     "switch without key",
			plugin:   &Regex{FieldSwitch: []switcher{{Cases: []switchCase{{Value: "x"}}}}},
			expected: "'field_switch' 1: 'key' required",
		},
		{
			name:     "no cases",
			plugin:   &Regex{FieldSwitch: []switcher{{Key: "a"}}},
			expected: "'field_switch' 1: 'switch' requires at least one case",
		},
		{
			name: "default case not last",
			plugin: &Regex{FieldSwitch: []switcher{{Key: "a", Cases: []switchCase{
				{Value: "default"},
				{Pattern: "x", Value: "x"},
			}}}},
			expected: "'field_switch' 1: case 1: the default case without 'pattern' must be the last one",
		},
		{
			name: "case without value",
			plugin: &Regex{FieldSwitch: []switcher{{Key: "a", Cases: []switchCase{
				{Pattern: "x"},
			}}}},
			expected: "'field_switch' 1: case 1: 'value' required",
		},
		{
			name: "second switch is named in the error",
			plugin: &Regex{TagSwitch: []switcher{
				{Key: "a", Cases: []switchCase{{Value: "x"}}},
				{Key: "b"},
			}},
			expected: "'tag_switch' 2: 'switch' requires at least one case",
		},
		{
			name: "invalid pattern",
			plugin: &Regex{TagSwitch: []switcher{{Key: "a", Cases: []switchCase{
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
			plugin: &Regex{FieldSwitch: []switcher{{Key: "message", Target: "status", Cases: withDefault()}}},
			input: metric.New("syslog", nil,
				map[string]any{"message": "login of user bob failed, intrusion suspected"}, now),
			expected: metric.New("syslog", nil,
				map[string]any{"message": "login of user bob failed, intrusion suspected", "status": "warning"}, now),
		},
		{
			name:     "default when nothing matches",
			plugin:   &Regex{FieldSwitch: []switcher{{Key: "message", Target: "status", Cases: withDefault()}}},
			input:    metric.New("syslog", nil, map[string]any{"message": "something else"}, now),
			expected: metric.New("syslog", nil, map[string]any{"message": "something else", "status": "unknown"}, now),
		},
		{
			name:     "no match without default leaves the metric untouched",
			plugin:   &Regex{FieldSwitch: []switcher{{Key: "message", Target: "status", Cases: logCases()}}},
			input:    metric.New("syslog", nil, map[string]any{"message": "something else"}, now),
			expected: metric.New("syslog", nil, map[string]any{"message": "something else"}, now),
		},
		{
			name:     "missing field leaves the metric untouched",
			plugin:   &Regex{FieldSwitch: []switcher{{Key: "message", Target: "status", Cases: withDefault()}}},
			input:    metric.New("cpu", nil, map[string]any{"usage": 42.0}, now),
			expected: metric.New("cpu", nil, map[string]any{"usage": 42.0}, now),
		},
		{
			name:     "non-string field leaves the metric untouched",
			plugin:   &Regex{FieldSwitch: []switcher{{Key: "message", Target: "status", Cases: withDefault()}}},
			input:    metric.New("syslog", nil, map[string]any{"message": int64(42)}, now),
			expected: metric.New("syslog", nil, map[string]any{"message": int64(42)}, now),
		},
		{
			name:     "target defaults to the source",
			plugin:   &Regex{FieldSwitch: []switcher{{Key: "message", Cases: withDefault()}}},
			input:    metric.New("syslog", nil, map[string]any{"message": "DB client connected"}, now),
			expected: metric.New("syslog", nil, map[string]any{"message": "ignore"}, now),
		},
		{
			name: "numbered group",
			plugin: &Regex{FieldSwitch: []switcher{{Key: "request", Target: "route", Cases: []switchCase{
				{Pattern: `^/api/(\w+)/\d+`, Value: "/api/${1}/:id"},
				{Pattern: `^/(?P<section>\w+)/`, Value: "/${section}"},
			}}}},
			input: metric.New("access_log", nil, map[string]any{"request": "/api/users/42?x=1"}, now),
			expected: metric.New("access_log", nil,
				map[string]any{"request": "/api/users/42?x=1", "route": "/api/users/:id"}, now),
		},
		{
			name: "dollar sign is escaped",
			plugin: &Regex{FieldSwitch: []switcher{{Key: "price", Target: "currency", Cases: []switchCase{
				{Pattern: `^\d+ USD$`, Value: "$$"},
			}}}},
			input:    metric.New("shop", nil, map[string]any{"price": "12 USD"}, now),
			expected: metric.New("shop", nil, map[string]any{"price": "12 USD", "currency": "$"}, now),
		},
		{
			name: "default value is taken literally",
			plugin: &Regex{FieldSwitch: []switcher{{Key: "price", Target: "currency", Cases: []switchCase{
				{Pattern: `^\d+ EUR$`, Value: "EUR"},
				{Value: "${1}"},
			}}}},
			input:    metric.New("shop", nil, map[string]any{"price": "12 USD"}, now),
			expected: metric.New("shop", nil, map[string]any{"price": "12 USD", "currency": "${1}"}, now),
		},
		{
			name: "tag switch",
			plugin: &Regex{TagSwitch: []switcher{{Key: "level", Target: "severity", Cases: []switchCase{
				{Pattern: "(?i)^(err|error|crit)", Value: "error"},
				{Pattern: "(?i)^warn", Value: "warning"},
				{Value: "info"},
			}}}},
			input:    metric.New("app", map[string]string{"level": "ERR"}, map[string]any{"value": 1}, now),
			expected: metric.New("app", map[string]string{"level": "ERR", "severity": "error"}, map[string]any{"value": 1}, now),
		},
		{
			name: "empty field result is not written",
			plugin: &Regex{FieldSwitch: []switcher{{Key: "message", Cases: []switchCase{
				{Pattern: "^(x)?y", Value: "${1}"},
				{Value: "fallback"},
			}}}},
			input:    metric.New("syslog", nil, map[string]any{"message": "y"}, now),
			expected: metric.New("syslog", nil, map[string]any{"message": "y"}, now),
		},
		{
			name: "empty tag result is not written",
			plugin: &Regex{TagSwitch: []switcher{{Key: "level", Cases: []switchCase{
				{Pattern: "^(x)?y", Value: "${1}"},
			}}}},
			input:    metric.New("app", map[string]string{"level": "y"}, map[string]any{"value": 1}, now),
			expected: metric.New("app", map[string]string{"level": "y"}, map[string]any{"value": 1}, now),
		},
		{
			name: "tag target defaults to the source",
			plugin: &Regex{TagSwitch: []switcher{{Key: "level", Cases: []switchCase{
				{Pattern: "(?i)^warn", Value: "warning"},
			}}}},
			input:    metric.New("app", map[string]string{"level": "WARN"}, map[string]any{"value": 1}, now),
			expected: metric.New("app", map[string]string{"level": "warning"}, map[string]any{"value": 1}, now),
		},
		{
			name: "missing tag leaves the metric untouched",
			plugin: &Regex{TagSwitch: []switcher{{Key: "level", Target: "severity", Cases: []switchCase{
				{Value: "info"},
			}}}},
			input:    metric.New("app", nil, map[string]any{"value": 1}, now),
			expected: metric.New("app", nil, map[string]any{"value": 1}, now),
		},
		{
			name: "multiple named groups",
			plugin: &Regex{FieldSwitch: []switcher{{Key: "request", Target: "route", Cases: []switchCase{
				{Pattern: `^(?P<method>[A-Z]+) /(?P<area>\w+)/(?P<item>\w+)`, Value: "${area}/${item} (${method})"},
			}}}},
			input:    metric.New("access_log", nil, map[string]any{"request": "GET /api/users/42"}, now),
			expected: metric.New("access_log", nil, map[string]any{"request": "GET /api/users/42", "route": "api/users (GET)"}, now),
		},
		{
			name: "glob key switches every matching tag",
			plugin: &Regex{TagSwitch: []switcher{{Key: "*_level", Cases: []switchCase{
				{Pattern: "(?i)^warn", Value: "warning"},
				{Value: "info"},
			}}}},
			input: metric.New("app",
				map[string]string{"db_level": "WARN", "web_level": "notice", "host": "a"}, map[string]any{"value": 1}, now),
			expected: metric.New("app",
				map[string]string{"db_level": "warning", "web_level": "info", "host": "a"}, map[string]any{"value": 1}, now),
		},
		{
			name: "glob key with target switches every matching tag",
			plugin: &Regex{TagSwitch: []switcher{{Key: "*_level", Target: "a_level", Cases: []switchCase{
				{Pattern: "^x$", Value: "first"},
				{Pattern: "^y$", Value: "second"},
			}}}},
			input: func() telegraf.Metric {
				m := metric.New("app", map[string]string{"b_level": "x", "c_level": "y"}, map[string]any{"value": 1}, now)
				// Leave spare capacity in the tag list, as an earlier processor might
				m.AddTag("z", "z")
				m.RemoveTag("z")
				return m
			}(),
			expected: metric.New("app",
				map[string]string{"a_level": "second", "b_level": "x", "c_level": "y"}, map[string]any{"value": 1}, now),
		},
		{
			name: "switches see converted values",
			plugin: &Regex{
				Tags: []converter{{Key: "resp_code", Pattern: `^(\d)\d\d$`, Replacement: "${1}xx"}},
				TagSwitch: []switcher{{Key: "resp_code", Target: "result", Cases: []switchCase{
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
