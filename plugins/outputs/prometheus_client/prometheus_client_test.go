package prometheus_client

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/require"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/metric"
	"github.com/influxdata/telegraf/plugins/outputs"
	"github.com/influxdata/telegraf/testutil"
)

func TestLandingPage(t *testing.T) {
	output := PrometheusClient{
		Listen:            ":0",
		CollectorsExclude: []string{"process"},
		MetricVersion:     1,
		Log:               &testutil.Logger{Name: "outputs.prometheus_client"},
	}
	expected := "Telegraf Output Plugin: Prometheus Client"

	require.NoError(t, output.Init())
	require.NoError(t, output.Connect())

	u, err := url.Parse(fmt.Sprintf("http://%s/", output.url.Host))
	require.NoError(t, err)

	resp, err := http.Get(u.String())
	require.NoError(t, err)
	defer resp.Body.Close()

	actual, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, expected, strings.TrimSpace(string(actual)))
}

func TestFormatHeader(t *testing.T) {
	tests := []struct {
		name     string
		accept   string
		expected string
	}{
		{
			name:     "invalid accept ",
			accept:   "applications/json",
			expected: "text/plain; version=0.0.4; charset=utf-8; escaping=underscores",
		},
		{
			name:     "no accept header",
			expected: "text/plain; version=0.0.4; charset=utf-8; escaping=underscores",
		},
		{
			name:     "text no version",
			accept:   "text/plain",
			expected: "text/plain; version=0.0.4; charset=utf-8; escaping=underscores",
		},
		{
			name:     "text with version 0.0.4",
			accept:   "text/plain; version=0.0.4",
			expected: "text/plain; version=0.0.4; charset=utf-8; escaping=underscores",
		},
		{
			name:     "protobuf text format",
			accept:   "application/vnd.google.protobuf; proto=io.prometheus.client.MetricFamily; encoding=text",
			expected: "application/vnd.google.protobuf; proto=io.prometheus.client.MetricFamily; encoding=text; escaping=underscores",
		},
		{
			name:     "protobuf compact text format",
			accept:   "application/vnd.google.protobuf; proto=io.prometheus.client.MetricFamily; encoding=compact-text",
			expected: "application/vnd.google.protobuf; proto=io.prometheus.client.MetricFamily; encoding=compact-text; escaping=underscores",
		},
		{
			name:     "protobuf delimited format",
			accept:   "application/vnd.google.protobuf; proto=io.prometheus.client.MetricFamily; encoding=delimited",
			expected: "application/vnd.google.protobuf; proto=io.prometheus.client.MetricFamily; encoding=delimited; escaping=underscores",
		},
		{
			name:     "multiple accept preferring protobuf",
			accept:   "application/vnd.google.protobuf; proto=io.prometheus.client.MetricFamily; encoding=delimited, text/plain",
			expected: "application/vnd.google.protobuf; proto=io.prometheus.client.MetricFamily; encoding=delimited; escaping=underscores",
		},
		{
			name:     "multiple accept preferring text",
			accept:   "text/plain, application/vnd.google.protobuf; proto=io.prometheus.client.MetricFamily; encoding=delimited",
			expected: "text/plain; version=0.0.4; charset=utf-8; escaping=underscores",
		},
	}

	// Setup the plugin
	plugin := PrometheusClient{
		Listen: ":0",
		Log:    testutil.Logger{Name: "outputs.prometheus_client"},
	}
	require.NoError(t, plugin.Init())
	require.NoError(t, plugin.Connect())

	// Get the plugin's address so we can send data to it
	addr := fmt.Sprintf("http://%s/metrics", plugin.url.Host)

	// Run the actual tests
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Construct a request with the given "Accept" header
			req, err := http.NewRequest("GET", addr, nil)
			require.NoError(t, err)
			if tt.accept != "" {
				req.Header.Add("Accept", tt.accept)
			}

			// Get the metrics
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()

			// Test the result
			require.NotEmpty(t, resp.Body)
			require.Equal(t, tt.expected, resp.Header.Get("Content-Type"))
		})
	}
}

func TestNameSanitizationValidation(t *testing.T) {
	tests := []struct {
		name             string
		nameSanitization string
		expected         string
		err              string
	}{
		{
			name:             "legacy",
			nameSanitization: "legacy",
			expected:         "legacy",
		},
		{
			name:             "utf8",
			nameSanitization: "utf8",
			expected:         "utf8",
		},
		{
			name:             "empty value defaults to legacy",
			nameSanitization: "",
			expected:         defaultNameSanitization,
		},
		{
			name:             "invalid value",
			nameSanitization: "gzip",
			err:              "invalid name_sanitization \"gzip\": must be \"legacy\" or \"utf8\"",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plugin := PrometheusClient{
				Listen:            ":0",
				MetricVersion:     1,
				CollectorsExclude: []string{"gocollector", "process"},
				NameSanitization:  tt.nameSanitization,
				Log:               testutil.Logger{Name: "outputs.prometheus_client"},
			}

			err := plugin.Init()
			if tt.err != "" {
				require.EqualError(t, err, tt.err)
				return
			}

			require.NoError(t, err)
			require.Equal(t, tt.expected, plugin.NameSanitization)
		})
	}
}

func TestNameSanitizationDefaultFromConstructor(t *testing.T) {
	creator, found := outputs.Outputs["prometheus_client"]
	require.True(t, found)

	plugin := creator().(*PrometheusClient)
	require.Equal(t, defaultNameSanitization, plugin.NameSanitization)
	require.NoError(t, plugin.Init())
}

func TestGoCollectorMetricCollision(t *testing.T) {
	tests := []struct {
		name          string
		metricVersion int
		input         telegraf.Metric
		expectedName  string
	}{
		{
			name:          "collision metric version 1",
			metricVersion: 1,
			input: metric.New(
				"go_goroutines",
				map[string]string{"source": "application"},
				map[string]any{"gauge": 4273.0},
				time.Unix(0, 0),
				telegraf.Gauge,
			),
			expectedName: "go_goroutines",
		},
		{
			name:          "collision metric version 2",
			metricVersion: 2,
			input: metric.New(
				"prometheus",
				map[string]string{"source": "application"},
				map[string]any{"go_goroutines": 4273.0},
				time.Unix(0, 0),
				telegraf.Gauge,
			),
			expectedName: "go_goroutines",
		},
		{
			name:          "noncollision control",
			metricVersion: 1,
			input: metric.New(
				"application_goroutines",
				map[string]string{"source": "application"},
				map[string]any{"gauge": 4273.0},
				time.Unix(0, 0),
				telegraf.Gauge,
			),
			expectedName: "application_goroutines",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plugin := newPrometheusClientForTest(t)
			plugin.MetricVersion = tt.metricVersion
			require.NoError(t, plugin.Init())
			require.NoError(t, plugin.Write([]telegraf.Metric{tt.input}))
			require.NoError(t, plugin.Connect())
			t.Cleanup(func() { require.NoError(t, plugin.Close()) })

			families := scrapePrometheusFamilies(t, plugin)

			applicationFamily, found := families[tt.expectedName]
			require.True(t, found)
			require.Equal(t, dto.MetricType_GAUGE, applicationFamily.GetType())
			require.Equal(t, "Telegraf collected metric", applicationFamily.GetHelp())
			require.Len(t, applicationFamily.Metric, 1)
			applicationMetric := applicationFamily.Metric[0]
			require.InEpsilon(t, 4273.0, applicationMetric.GetGauge().GetValue(), 1e-9)
			require.Len(t, applicationMetric.Label, 1)
			require.Equal(t, "source", applicationMetric.Label[0].GetName())
			require.Equal(t, "application", applicationMetric.Label[0].GetValue())

			agentName := "go_goroutines"
			if tt.expectedName == "go_goroutines" {
				agentName = "telegraf_agent_go_goroutines"
			}
			agentFamily, found := families[agentName]
			require.True(t, found)
			require.Equal(t, dto.MetricType_GAUGE, agentFamily.GetType())
			require.Equal(t, "Number of goroutines that currently exist.", agentFamily.GetHelp())
			require.Len(t, agentFamily.Metric, 1)
			require.Empty(t, agentFamily.Metric[0].Label)
			require.Positive(t, agentFamily.Metric[0].GetGauge().GetValue())

			for _, name := range []string{"go_memstats_alloc_bytes", "process_cpu_seconds_total"} {
				require.Contains(t, families, name)
				require.NotContains(t, families, "telegraf_agent_"+name)
			}
			if tt.expectedName != "go_goroutines" {
				require.NotContains(t, families, "telegraf_agent_go_goroutines")
			}
		})
	}
}

func TestGoCollectorMetricSuffixCollision(t *testing.T) {
	tests := []struct {
		name              string
		applicationName   string
		expectedAgentName string
		prefixed          bool
	}{
		{
			name:              "summary count collision",
			applicationName:   "go_gc_duration_seconds_count",
			expectedAgentName: "telegraf_agent_go_gc_duration_seconds",
			prefixed:          true,
		},
		{
			name:              "summary bucket coexistence",
			applicationName:   "go_gc_duration_seconds_bucket",
			expectedAgentName: "go_gc_duration_seconds",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plugin := newPrometheusClientForTest(t)
			plugin.MetricVersion = 1
			require.NoError(t, plugin.Init())
			require.NoError(t, plugin.Write([]telegraf.Metric{
				metric.New(
					tt.applicationName,
					map[string]string{"source": "application"},
					map[string]any{"gauge": 4273.0},
					time.Unix(0, 0),
					telegraf.Gauge,
				),
			}))
			require.NoError(t, plugin.Connect())
			t.Cleanup(func() { require.NoError(t, plugin.Close()) })

			families := scrapePrometheusFamilies(t, plugin)
			applicationFamily := families[tt.applicationName]
			require.NotNil(t, applicationFamily)
			require.Equal(t, dto.MetricType_GAUGE, applicationFamily.GetType())
			require.Len(t, applicationFamily.Metric, 1)
			require.InEpsilon(t, 4273.0, applicationFamily.Metric[0].GetGauge().GetValue(), 1e-9)
			require.Equal(t, "source", applicationFamily.Metric[0].Label[0].GetName())
			require.Equal(t, "application", applicationFamily.Metric[0].Label[0].GetValue())

			agentFamily := families[tt.expectedAgentName]
			require.NotNil(t, agentFamily)
			require.Equal(t, dto.MetricType_SUMMARY, agentFamily.GetType())
			require.Len(t, agentFamily.Metric, 1)
			require.NotNil(t, agentFamily.Metric[0].GetSummary())
			if tt.prefixed {
				require.NotContains(t, families, "go_gc_duration_seconds")
			} else {
				require.NotContains(t, families, "telegraf_agent_go_gc_duration_seconds")
			}
		})
	}
}

func TestHasFamilyCollision(t *testing.T) {
	metricFamily := func(name string, metricType dto.MetricType) *dto.MetricFamily {
		return &dto.MetricFamily{Name: &name, Type: &metricType}
	}
	tests := []struct {
		name              string
		goFamily          *dto.MetricFamily
		applicationFamily *dto.MetricFamily
		expected          bool
	}{
		{
			name:              "summary count",
			goFamily:          metricFamily("go_gc_duration_seconds", dto.MetricType_SUMMARY),
			applicationFamily: metricFamily("go_gc_duration_seconds_count", dto.MetricType_GAUGE),
			expected:          true,
		},
		{
			name:              "summary sum",
			goFamily:          metricFamily("go_gc_duration_seconds", dto.MetricType_SUMMARY),
			applicationFamily: metricFamily("go_gc_duration_seconds_sum", dto.MetricType_GAUGE),
			expected:          true,
		},
		{
			name:              "summary allows bucket",
			goFamily:          metricFamily("go_gc_duration_seconds", dto.MetricType_SUMMARY),
			applicationFamily: metricFamily("go_gc_duration_seconds_bucket", dto.MetricType_GAUGE),
		},
		{
			name:              "histogram bucket",
			goFamily:          metricFamily("go_gc_duration_seconds", dto.MetricType_HISTOGRAM),
			applicationFamily: metricFamily("go_gc_duration_seconds_bucket", dto.MetricType_GAUGE),
			expected:          true,
		},
		{
			name:              "derived count with summary",
			goFamily:          metricFamily("go_gc_duration_seconds_count", dto.MetricType_GAUGE),
			applicationFamily: metricFamily("go_gc_duration_seconds", dto.MetricType_SUMMARY),
			expected:          true,
		},
		{
			name:              "derived sum with histogram",
			goFamily:          metricFamily("go_gc_duration_seconds_sum", dto.MetricType_GAUGE),
			applicationFamily: metricFamily("go_gc_duration_seconds", dto.MetricType_HISTOGRAM),
			expected:          true,
		},
		{
			name:              "derived bucket with histogram",
			goFamily:          metricFamily("go_gc_duration_seconds_bucket", dto.MetricType_GAUGE),
			applicationFamily: metricFamily("go_gc_duration_seconds", dto.MetricType_HISTOGRAM),
			expected:          true,
		},
		{
			name:              "derived bucket with summary",
			goFamily:          metricFamily("go_gc_duration_seconds_bucket", dto.MetricType_GAUGE),
			applicationFamily: metricFamily("go_gc_duration_seconds", dto.MetricType_SUMMARY),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			applicationFamilies := map[string]*dto.MetricFamily{
				tt.applicationFamily.GetName(): tt.applicationFamily,
			}
			require.Equal(t, tt.expected, hasFamilyCollision(tt.goFamily, applicationFamilies))
		})
	}
}

func TestGoCollectorNamespaceCollision(t *testing.T) {
	plugin := newPrometheusClientForTest(t)
	require.NoError(t, plugin.Init())
	require.NoError(t, plugin.Write([]telegraf.Metric{
		metric.New(
			"go_goroutines",
			map[string]string{"source": "application"},
			map[string]any{"gauge": 4273.0},
			time.Unix(0, 0),
			telegraf.Gauge,
		),
		metric.New(
			"telegraf_agent_go_goroutines",
			map[string]string{"source": "application"},
			map[string]any{"gauge": 99.0},
			time.Unix(0, 0),
			telegraf.Gauge,
		),
	}))
	require.NoError(t, plugin.Connect())
	t.Cleanup(func() { require.NoError(t, plugin.Close()) })

	families := scrapePrometheusFamilies(t, plugin)
	require.InEpsilon(t, 4273.0, families["go_goroutines"].Metric[0].GetGauge().GetValue(), 1e-9)
	require.InEpsilon(t, 99.0, families["telegraf_agent_go_goroutines"].Metric[0].GetGauge().GetValue(), 1e-9)

	for name, family := range families {
		if family.GetHelp() != "Number of goroutines that currently exist." {
			continue
		}
		require.NotEqual(t, "go_goroutines", name)
		require.NotEqual(t, "telegraf_agent_go_goroutines", name)
		require.Len(t, family.Metric, 1)
		require.Positive(t, family.Metric[0].GetGauge().GetValue())
		return
	}
	t.Fatal("built-in Go goroutine family was dropped during a namespace collision")
}

func TestGoCollectorExcludedMetricCollision(t *testing.T) {
	plugin := newPrometheusClientForTest(t)
	plugin.CollectorsExclude = []string{"gocollector", "process"}
	require.NoError(t, plugin.Init())
	require.NoError(t, plugin.Write([]telegraf.Metric{
		metric.New(
			"go_goroutines",
			map[string]string{"source": "application"},
			map[string]any{"gauge": 4273.0},
			time.Unix(0, 0),
			telegraf.Gauge,
		),
	}))
	require.NoError(t, plugin.Connect())
	t.Cleanup(func() { require.NoError(t, plugin.Close()) })

	families := scrapePrometheusFamilies(t, plugin)
	applicationFamily, found := families["go_goroutines"]
	require.True(t, found)
	require.Len(t, applicationFamily.Metric, 1)
	require.InEpsilon(t, 4273.0, applicationFamily.Metric[0].GetGauge().GetValue(), 1e-9)
	require.NotContains(t, families, "telegraf_agent_go_goroutines")
}

type errorGatherer struct {
	err error
}

func (g errorGatherer) Gather() ([]*dto.MetricFamily, error) {
	return nil, g.err
}

func TestCollisionAwareGathererErrors(t *testing.T) {
	applicationErr := errors.New("application gather error")
	goErr := errors.New("go collector gather error")
	gatherer := &collisionAwareGatherer{
		application: errorGatherer{err: applicationErr},
		goCollector: errorGatherer{err: goErr},
		namespace:   defaultGoCollectorNamespace,
	}

	families, err := gatherer.Gather()
	require.Error(t, err)
	require.ErrorIs(t, err, applicationErr)
	require.ErrorIs(t, err, goErr)
	require.Empty(t, families)
}

func newPrometheusClientForTest(t *testing.T) *PrometheusClient {
	t.Helper()
	creator, found := outputs.Outputs["prometheus_client"]
	require.True(t, found)
	plugin := creator().(*PrometheusClient)
	plugin.Listen = ":0"
	plugin.Log = &testutil.Logger{Name: "outputs.prometheus_client"}
	return plugin
}

func scrapePrometheusFamilies(t *testing.T, plugin *PrometheusClient) map[string]*dto.MetricFamily {
	t.Helper()
	resp, err := http.Get(plugin.URL())
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	parser := expfmt.NewTextParser(model.LegacyValidation)
	families, err := parser.TextToMetricFamilies(resp.Body)
	require.NoError(t, err)
	return families
}
