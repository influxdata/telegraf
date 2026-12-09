package prometheus

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/fields"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/metric"
	"github.com/influxdata/telegraf/selfstat"
	"github.com/influxdata/telegraf/testutil"
)

const sampleTextFormat = `# HELP go_gc_duration_seconds A summary of the GC invocation durations.
# TYPE go_gc_duration_seconds summary
go_gc_duration_seconds{quantile="0"} 0.00010425500000000001
go_gc_duration_seconds{quantile="0.25"} 0.000139108
go_gc_duration_seconds{quantile="0.5"} 0.00015749400000000002
go_gc_duration_seconds{quantile="0.75"} 0.000331463
go_gc_duration_seconds{quantile="1"} 0.000667154
go_gc_duration_seconds_sum 0.0018183950000000002
go_gc_duration_seconds_count 7
# HELP go_goroutines Number of goroutines that currently exist.
# TYPE go_goroutines gauge
go_goroutines 15
# HELP test_metric An untyped metric with a timestamp
# TYPE test_metric untyped
test_metric{label="value"} 1.0 1490802350000`

const sampleSummaryTextFormat = `# HELP go_gc_duration_seconds A summary of the GC invocation durations.
# TYPE go_gc_duration_seconds summary
go_gc_duration_seconds{quantile="0"} 0.00010425500000000001
go_gc_duration_seconds{quantile="0.25"} 0.000139108
go_gc_duration_seconds{quantile="0.5"} 0.00015749400000000002
go_gc_duration_seconds{quantile="0.75"} 0.000331463
go_gc_duration_seconds{quantile="1"} 0.000667154
go_gc_duration_seconds_sum 0.0018183950000000002
go_gc_duration_seconds_count 7`

const sampleGaugeTextFormat = `
# HELP go_goroutines Number of goroutines that currently exist.
# TYPE go_goroutines gauge
go_goroutines 15 1490802350000`

const sampleBenchmarkTextFormat = `# HELP requests_total Requests.
# TYPE requests_total counter
requests_total{job="node",instance="host-1:9100",region="eu-west-1",code="200"} 0
requests_total{job="node",instance="host-1:9100",region="eu-west-1",code="201"} 10
requests_total{job="node",instance="host-1:9100",region="eu-west-1",code="301"} 20
requests_total{job="node",instance="host-1:9100",region="eu-west-1",code="404"} 30
requests_total{job="node",instance="host-1:9100",region="eu-west-1",code="500"} 40
# HELP temperature Temperature.
# TYPE temperature gauge
temperature{job="node",instance="host-1:9100",region="eu-west-1",sensor="s0"} 20.5
temperature{job="node",instance="host-1:9100",region="eu-west-1",sensor="s1"} 21.5
temperature{job="node",instance="host-1:9100",region="eu-west-1",sensor="s2"} 22.5
temperature{job="node",instance="host-1:9100",region="eu-west-1",sensor="s3"} 23.5
temperature{job="node",instance="host-1:9100",region="eu-west-1",sensor="s4"} 24.5
# HELP queue_depth Queue depth.
# TYPE queue_depth untyped
queue_depth{job="node",instance="host-1:9100",region="eu-west-1",queue="q0"} 0
queue_depth{job="node",instance="host-1:9100",region="eu-west-1",queue="q1"} 1
queue_depth{job="node",instance="host-1:9100",region="eu-west-1",queue="q2"} 2
queue_depth{job="node",instance="host-1:9100",region="eu-west-1",queue="q3"} 3
queue_depth{job="node",instance="host-1:9100",region="eu-west-1",queue="q4"} 4
# HELP rpc_duration_seconds RPC latency.
# TYPE rpc_duration_seconds summary
rpc_duration_seconds{job="node",instance="host-1:9100",region="eu-west-1",method="get",quantile="0.5"} 0.01
rpc_duration_seconds{job="node",instance="host-1:9100",region="eu-west-1",method="get",quantile="0.9"} 0.02
rpc_duration_seconds{job="node",instance="host-1:9100",region="eu-west-1",method="get",quantile="0.99"} 0.03
rpc_duration_seconds_sum{job="node",instance="host-1:9100",region="eu-west-1",method="get"} 12.5
rpc_duration_seconds_count{job="node",instance="host-1:9100",region="eu-west-1",method="get"} 100
rpc_duration_seconds{job="node",instance="host-1:9100",region="eu-west-1",method="put",quantile="0.5"} 0.01
rpc_duration_seconds{job="node",instance="host-1:9100",region="eu-west-1",method="put",quantile="0.9"} 0.02
rpc_duration_seconds{job="node",instance="host-1:9100",region="eu-west-1",method="put",quantile="0.99"} 0.03
rpc_duration_seconds_sum{job="node",instance="host-1:9100",region="eu-west-1",method="put"} 12.5
rpc_duration_seconds_count{job="node",instance="host-1:9100",region="eu-west-1",method="put"} 100
# HELP http_request_duration_seconds Request latency.
# TYPE http_request_duration_seconds histogram
http_request_duration_seconds_bucket{job="node",instance="host-1:9100",region="eu-west-1",method="get",le="0.1"} 0
http_request_duration_seconds_bucket{job="node",instance="host-1:9100",region="eu-west-1",method="get",le="1"} 10
http_request_duration_seconds_bucket{job="node",instance="host-1:9100",region="eu-west-1",method="get",le="10"} 20
http_request_duration_seconds_bucket{job="node",instance="host-1:9100",region="eu-west-1",method="get",le="+Inf"} 30
http_request_duration_seconds_sum{job="node",instance="host-1:9100",region="eu-west-1",method="get"} 42.5
http_request_duration_seconds_count{job="node",instance="host-1:9100",region="eu-west-1",method="get"} 30
http_request_duration_seconds_bucket{job="node",instance="host-1:9100",region="eu-west-1",method="put",le="0.1"} 0
http_request_duration_seconds_bucket{job="node",instance="host-1:9100",region="eu-west-1",method="put",le="1"} 10
http_request_duration_seconds_bucket{job="node",instance="host-1:9100",region="eu-west-1",method="put",le="10"} 20
http_request_duration_seconds_bucket{job="node",instance="host-1:9100",region="eu-west-1",method="put",le="+Inf"} 30
http_request_duration_seconds_sum{job="node",instance="host-1:9100",region="eu-west-1",method="put"} 42.5
http_request_duration_seconds_count{job="node",instance="host-1:9100",region="eu-west-1",method="put"} 30`

func TestPrometheusGeneratesMetrics(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := fmt.Fprintln(w, sampleTextFormat); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			t.Error(err)
			return
		}
	}))
	defer ts.Close()

	p := &Prometheus{
		Log:        testutil.Logger{},
		URLs:       []string{ts.URL},
		Statistics: selfstat.NewCollector(nil),
		URLTag:     "url",
	}
	err := p.Init()
	require.NoError(t, err)

	var acc testutil.Accumulator

	err = acc.GatherError(p.Gather)
	require.NoError(t, err)

	require.True(t, acc.HasFloatField("go_gc_duration_seconds", "count"))
	require.True(t, acc.HasFloatField("go_goroutines", "gauge"))
	require.True(t, acc.HasFloatField("test_metric", "value"))
	require.True(t, acc.HasTimestamp("test_metric", time.Unix(1490802350, 0)))
	require.False(t, acc.HasTag("test_metric", "address"))
	require.Equal(t, ts.URL+"/metrics", acc.TagValue("test_metric", "url"))
}

func TestPrometheusCustomHeader(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("accept") {
		case "application/vnd.google.protobuf;proto=io.prometheus.client.MetricFamily;encoding=delimited;q=0.7,text/plain;version=0.0.4;q=0.3":
			if _, err := fmt.Fprintln(w, "proto 15 1490802540000"); err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				t.Error(err)
				return
			}
		case "text/plain":
			if _, err := fmt.Fprintln(w, "plain 42 1490802380000"); err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				t.Error(err)
				return
			}
		default:
			if _, err := fmt.Fprintln(w, "other 44 1490802420000"); err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				t.Error(err)
				return
			}
		}
	}))
	defer ts.Close()

	tests := []struct {
		name                    string
		headers                 map[string]string
		expectedMeasurementName string
	}{
		{
			"default",
			map[string]string{},
			"proto",
		},
		{
			"plain text",
			map[string]string{
				"accept": "text/plain",
			},
			"plain",
		},
		{
			"other",
			map[string]string{
				"accept": "fakeACCEPTitem",
			},
			"other",
		},
	}

	for _, test := range tests {
		p := &Prometheus{
			Log:         testutil.Logger{},
			URLs:        []string{ts.URL},
			URLTag:      "url",
			HTTPHeaders: test.headers,
			Statistics:  selfstat.NewCollector(nil),
		}
		err := p.Init()
		require.NoError(t, err)

		var acc testutil.Accumulator
		require.NoError(t, acc.GatherError(p.Gather))
		require.Equal(t, test.expectedMeasurementName, acc.Metrics[0].Measurement)
	}
}

func TestPrometheusGeneratesMetricsWithHostNameTag(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := fmt.Fprintln(w, sampleTextFormat); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			t.Error(err)
			return
		}
	}))
	defer ts.Close()

	p := &Prometheus{
		Log:                testutil.Logger{},
		KubernetesServices: []string{ts.URL},
		Statistics:         selfstat.NewCollector(nil),
		URLTag:             "url",
	}
	err := p.Init()
	require.NoError(t, err)

	u, err := url.Parse(ts.URL)
	require.NoError(t, err)
	tsAddress := u.Hostname()

	var acc testutil.Accumulator

	err = acc.GatherError(p.Gather)
	require.NoError(t, err)

	require.True(t, acc.HasFloatField("go_gc_duration_seconds", "count"))
	require.True(t, acc.HasFloatField("go_goroutines", "gauge"))
	require.True(t, acc.HasFloatField("test_metric", "value"))
	require.True(t, acc.HasTimestamp("test_metric", time.Unix(1490802350, 0)))
	require.Equal(t, tsAddress, acc.TagValue("test_metric", "address"))
	require.Equal(t, ts.URL, acc.TagValue("test_metric", "url"))
}

func TestPrometheusWithTimestamp(t *testing.T) {
	prommetric := `# HELP test_counter A sample test counter.
# TYPE test_counter counter
test_counter{label="test",address="spoofed"} 1 1685443805885`
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := fmt.Fprintln(w, prommetric); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			t.Error(err)
			return
		}
	}))
	defer ts.Close()

	p := &Prometheus{
		Log:                testutil.Logger{},
		KubernetesServices: []string{ts.URL},
		Statistics:         selfstat.NewCollector(nil),
	}
	require.NoError(t, p.Init())

	u, err := url.Parse(ts.URL)
	require.NoError(t, err)
	tsAddress := u.Hostname()

	expected := []telegraf.Metric{
		metric.New(
			"test_counter",
			map[string]string{"address": tsAddress, "label": "test"},
			map[string]any{"counter": float64(1.0)},
			time.UnixMilli(1685443805885),
			telegraf.Counter,
		),
	}

	var acc testutil.Accumulator
	require.NoError(t, acc.GatherError(p.Gather))
	testutil.RequireMetricsSubset(t, expected, acc.GetTelegrafMetrics())
}

func TestPrometheusGeneratesMetricsAlthoughFirstDNSFailsIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := fmt.Fprintln(w, sampleTextFormat); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			t.Error(err)
			return
		}
	}))
	defer ts.Close()

	p := &Prometheus{
		Log:                testutil.Logger{},
		URLs:               []string{ts.URL},
		KubernetesServices: []string{"http://random.telegraf.local:88/metrics"},
		Statistics:         selfstat.NewCollector(nil),
	}
	err := p.Init()
	require.NoError(t, err)

	var acc testutil.Accumulator

	err = acc.GatherError(p.Gather)
	require.NoError(t, err)

	require.True(t, acc.HasFloatField("go_gc_duration_seconds", "count"))
	require.True(t, acc.HasFloatField("go_goroutines", "gauge"))
	require.True(t, acc.HasFloatField("test_metric", "value"))
	require.True(t, acc.HasTimestamp("test_metric", time.Unix(1490802350, 0)))
}

func TestPrometheusGeneratesMetricsSlowEndpoint(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(4 * time.Second)
		if _, err := fmt.Fprintln(w, sampleTextFormat); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			t.Error(err)
			return
		}
	}))
	defer ts.Close()

	p := &Prometheus{
		Log:    testutil.Logger{},
		URLs:   []string{ts.URL},
		URLTag: "url",
		client: &http.Client{
			Timeout: time.Second * 5,
		},
		Statistics: selfstat.NewCollector(nil),
	}
	err := p.Init()
	require.NoError(t, err)

	var acc testutil.Accumulator

	err = acc.GatherError(p.Gather)
	require.NoError(t, err)

	require.True(t, acc.HasFloatField("go_gc_duration_seconds", "count"))
	require.True(t, acc.HasFloatField("go_goroutines", "gauge"))
	require.True(t, acc.HasFloatField("test_metric", "value"))
	require.True(t, acc.HasTimestamp("test_metric", time.Unix(1490802350, 0)))
	require.False(t, acc.HasTag("test_metric", "address"))
	require.Equal(t, acc.TagValue("test_metric", "url"), ts.URL+"/metrics")
}

func TestPrometheusGeneratesMetricsSlowEndpointHitTheTimeout(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(6 * time.Second)
		if _, err := fmt.Fprintln(w, sampleTextFormat); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			t.Error(err)
			return
		}
	}))
	defer ts.Close()

	p := &Prometheus{
		Log:    testutil.Logger{},
		URLs:   []string{ts.URL},
		URLTag: "url",
		client: &http.Client{
			Timeout: time.Second * 5,
		},
		Statistics: selfstat.NewCollector(nil),
	}
	err := p.Init()
	require.NoError(t, err)

	var acc testutil.Accumulator

	err = acc.GatherError(p.Gather)
	errMessage := fmt.Sprintf("error making HTTP request to \"%s/metrics\": Get \"%s/metrics\": "+
		"context deadline exceeded (Client.Timeout exceeded while awaiting headers)", ts.URL, ts.URL)
	errExpected := errors.New(errMessage)
	require.Error(t, err)
	require.Equal(t, errExpected.Error(), err.Error())
}

func TestPrometheusGeneratesMetricsSlowEndpointNewConfigParameter(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(4 * time.Second)
		if _, err := fmt.Fprintln(w, sampleTextFormat); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			t.Error(err)
			return
		}
	}))
	defer ts.Close()

	p := &Prometheus{
		Log:        testutil.Logger{},
		URLs:       []string{ts.URL},
		URLTag:     "url",
		Statistics: selfstat.NewCollector(nil),
	}
	err := p.Init()
	require.NoError(t, err)
	p.client.Timeout = time.Second * 5

	var acc testutil.Accumulator

	err = acc.GatherError(p.Gather)
	require.NoError(t, err)

	require.True(t, acc.HasFloatField("go_gc_duration_seconds", "count"))
	require.True(t, acc.HasFloatField("go_goroutines", "gauge"))
	require.True(t, acc.HasFloatField("test_metric", "value"))
	require.True(t, acc.HasTimestamp("test_metric", time.Unix(1490802350, 0)))
	require.False(t, acc.HasTag("test_metric", "address"))
	require.Equal(t, acc.TagValue("test_metric", "url"), ts.URL+"/metrics")
}

func TestPrometheusGeneratesMetricsSlowEndpointHitTheTimeoutNewConfigParameter(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(6 * time.Second)
		if _, err := fmt.Fprintln(w, sampleTextFormat); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			t.Error(err)
			return
		}
	}))
	defer ts.Close()

	p := &Prometheus{
		Log:        testutil.Logger{},
		URLs:       []string{ts.URL},
		URLTag:     "url",
		Statistics: selfstat.NewCollector(nil),
	}
	err := p.Init()
	require.NoError(t, err)
	p.client.Timeout = time.Second * 5

	var acc testutil.Accumulator

	err = acc.GatherError(p.Gather)
	require.ErrorContains(t, err, "error making HTTP request to \""+ts.URL+"/metrics\"")
}

func TestPrometheusContentLengthLimit(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := fmt.Fprintln(w, sampleTextFormat); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			t.Error(err)
			return
		}
	}))
	defer ts.Close()

	p := &Prometheus{
		Log:                testutil.Logger{},
		URLs:               []string{ts.URL},
		URLTag:             "url",
		ContentLengthLimit: 1,
		Statistics:         selfstat.NewCollector(nil),
	}
	require.NoError(t, p.Init())

	var acc testutil.Accumulator
	require.NoError(t, acc.GatherError(p.Gather))
	require.Empty(t, acc.Metrics)
}

func TestPrometheusGeneratesSummaryMetricsV2(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := fmt.Fprintln(w, sampleSummaryTextFormat); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			t.Error(err)
			return
		}
	}))
	defer ts.Close()

	p := &Prometheus{
		Log:           &testutil.Logger{},
		URLs:          []string{ts.URL},
		URLTag:        "url",
		MetricVersion: 2,
		Statistics:    selfstat.NewCollector(nil),
	}
	err := p.Init()
	require.NoError(t, err)

	var acc testutil.Accumulator

	err = acc.GatherError(p.Gather)
	require.NoError(t, err)

	require.Equal(t, "0", acc.TagSetValue("prometheus", "quantile"))
	require.True(t, acc.HasFloatField("prometheus", "go_gc_duration_seconds_sum"))
	require.True(t, acc.HasFloatField("prometheus", "go_gc_duration_seconds_count"))
	require.Equal(t, acc.TagValue("prometheus", "url"), ts.URL+"/metrics")
}

func TestSummaryMayContainNaN(t *testing.T) {
	const data = `# HELP go_gc_duration_seconds A summary of the GC invocation durations.
# TYPE go_gc_duration_seconds summary
go_gc_duration_seconds{quantile="0"} NaN
go_gc_duration_seconds{quantile="1"} NaN
go_gc_duration_seconds_sum 42.0
go_gc_duration_seconds_count 42`

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := fmt.Fprintln(w, data); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			t.Error(err)
			return
		}
	}))
	defer ts.Close()

	p := &Prometheus{
		Log:                  &testutil.Logger{},
		URLs:                 []string{ts.URL},
		URLTag:               "",
		MetricVersion:        2,
		EnableRequestMetrics: true,
		Statistics:           selfstat.NewCollector(nil),
	}
	err := p.Init()
	require.NoError(t, err)

	var acc testutil.Accumulator

	err = p.Gather(&acc)
	require.NoError(t, err)

	expected := []telegraf.Metric{
		metric.New(
			"prometheus",
			map[string]string{
				"quantile": "0",
			},
			map[string]any{
				"go_gc_duration_seconds": math.NaN(),
			},
			time.Unix(0, 0),
			telegraf.Summary,
		),
		metric.New(
			"prometheus",
			map[string]string{
				"quantile": "1",
			},
			map[string]any{
				"go_gc_duration_seconds": math.NaN(),
			},
			time.Unix(0, 0),
			telegraf.Summary,
		),
		metric.New(
			"prometheus",
			map[string]string{},
			map[string]any{
				"go_gc_duration_seconds_sum":   float64(42.0),
				"go_gc_duration_seconds_count": float64(42),
			},
			time.Unix(0, 0),
			telegraf.Summary,
		),
		metric.New(
			"prometheus_request",
			map[string]string{},
			map[string]any{
				"content_length": int64(1),
				"response_time":  float64(0),
			},
			time.Unix(0, 0),
			telegraf.Untyped,
		),
	}

	testutil.RequireMetricsEqual(t, expected, acc.GetTelegrafMetrics(),
		testutil.IgnoreTime(), testutil.SortMetrics(), testutil.IgnoreFields("content_length", "response_time"))
}

func TestPrometheusGeneratesGaugeMetricsV2(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := fmt.Fprintln(w, sampleGaugeTextFormat); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			t.Error(err)
			return
		}
	}))
	defer ts.Close()

	p := &Prometheus{
		Log:           &testutil.Logger{},
		URLs:          []string{ts.URL},
		URLTag:        "url",
		MetricVersion: 2,
		Statistics:    selfstat.NewCollector(nil),
	}
	err := p.Init()
	require.NoError(t, err)

	var acc testutil.Accumulator

	err = acc.GatherError(p.Gather)
	require.NoError(t, err)

	require.True(t, acc.HasFloatField("prometheus", "go_goroutines"))
	require.Equal(t, acc.TagValue("prometheus", "url"), ts.URL+"/metrics")
	require.True(t, acc.HasTimestamp("prometheus", time.Unix(1490802350, 0)))
}

func TestPrometheusGeneratesMetricsWithIgnoreTimestamp(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := fmt.Fprintln(w, sampleTextFormat); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			t.Error(err)
			return
		}
	}))
	defer ts.Close()

	p := &Prometheus{
		Log:             testutil.Logger{},
		URLs:            []string{ts.URL},
		URLTag:          "url",
		IgnoreTimestamp: true,
		Statistics:      selfstat.NewCollector(nil),
	}
	require.NoError(t, p.Init())

	var acc testutil.Accumulator
	require.NoError(t, acc.GatherError(p.Gather))

	m, found := acc.Get("test_metric")
	require.True(t, found)
	require.NotNil(t, m)
	require.WithinDuration(t, time.Now(), m.Time, 5*time.Second)
}

func TestUnsupportedFieldSelector(t *testing.T) {
	fieldSelectorString := "spec.containerName=container"
	prom := &Prometheus{Log: testutil.Logger{}, KubernetesFieldSelector: fieldSelectorString, Statistics: selfstat.NewCollector(nil)}

	fieldSelector, err := fields.ParseSelector(prom.KubernetesFieldSelector)
	require.NoError(t, err)
	isValid, invalidSelector := fieldSelectorIsSupported(fieldSelector)
	require.False(t, isValid)
	require.Equal(t, "spec.containerName", invalidSelector)
}

func TestInitConfigErrors(t *testing.T) {
	p := &Prometheus{
		MetricVersion:     2,
		Log:               testutil.Logger{},
		URLs:              nil,
		URLTag:            "url",
		MonitorPods:       true,
		PodScrapeScope:    "node",
		PodScrapeInterval: 60,
		Statistics:        selfstat.NewCollector(nil),
	}

	// Both invalid IP addresses
	t.Run("Both invalid IP addresses", func(t *testing.T) {
		p.NodeIP = "10.240.0.0.0"
		t.Setenv("NODE_IP", "10.000.0.0.0")
		err := p.Init()
		require.Error(t, err)
		expectedMessage := "the node_ip config and the environment variable NODE_IP are not set or invalid; " +
			"cannot get pod list for monitor_kubernetes_pods using node scrape scope"
		require.Equal(t, expectedMessage, err.Error())
	})

	t.Run("Valid IP address", func(t *testing.T) {
		t.Setenv("NODE_IP", "10.000.0.0")

		p.KubernetesLabelSelector = "label0==label0, label0 in (=)"
		err := p.Init()
		expectedMessage := "error parsing the specified label selector(s): unable to parse requirement: found '=', expected: ',', ')' or identifier"
		require.Error(t, err, expectedMessage)
		p.KubernetesLabelSelector = "label0==label"

		p.KubernetesFieldSelector = "field,"
		err = p.Init()
		expectedMessage = "error parsing the specified field selector(s): invalid selector: 'field,'; can't understand 'field'"
		require.Error(t, err, expectedMessage)

		p.KubernetesFieldSelector = "spec.containerNames=containerNames"
		err = p.Init()
		expectedMessage = "the field selector spec.containerNames is not supported for pods"
		require.Error(t, err, expectedMessage)
	})
}

func TestInitConfigSelectors(t *testing.T) {
	p := &Prometheus{
		MetricVersion:               2,
		Log:                         testutil.Logger{},
		URLs:                        nil,
		URLTag:                      "url",
		MonitorPods:                 true,
		MonitorKubernetesPodsMethod: monitorMethodSettings,
		PodScrapeInterval:           60,
		KubernetesLabelSelector:     "app=test",
		KubernetesFieldSelector:     "spec.nodeName=node-0",
		Statistics:                  selfstat.NewCollector(nil),
	}
	err := p.Init()
	require.NoError(t, err)

	require.NotNil(t, p.podLabelSelector)
	require.NotNil(t, p.podFieldSelector)
}

func TestPrometheusInternalOk(t *testing.T) {
	prommetric := `# HELP test_counter A sample test counter.
# TYPE test_counter counter
test_counter{label="test"} 1 1685443805885`
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := fmt.Fprintln(w, prommetric); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			t.Error(err)
			return
		}
	}))
	defer ts.Close()

	p := &Prometheus{
		Log:                  testutil.Logger{},
		KubernetesServices:   []string{ts.URL},
		EnableRequestMetrics: true,
		Statistics:           selfstat.NewCollector(nil),
	}
	require.NoError(t, p.Init())

	u, err := url.Parse(ts.URL)
	require.NoError(t, err)
	tsAddress := u.Hostname()

	expected := []telegraf.Metric{
		metric.New(
			"prometheus_request",
			map[string]string{
				"address": tsAddress,
			},
			map[string]any{
				"content_length": int64(1),
				"response_time":  float64(0),
			},
			time.UnixMilli(0),
			telegraf.Untyped,
		),
	}

	var acc testutil.Accumulator
	testutil.PrintMetrics(acc.GetTelegrafMetrics())

	require.NoError(t, acc.GatherError(p.Gather))
	testutil.RequireMetricsSubset(t, expected, acc.GetTelegrafMetrics(), testutil.IgnoreFields("content_length", "response_time"), testutil.IgnoreTime())
}

func TestPrometheusInternalContentBadFormat(t *testing.T) {
	prommetric := `# HELP test_counter A sample test counter.
# TYPE test_counter counter
<body>Flag test</body>`
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := fmt.Fprintln(w, prommetric); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			t.Error(err)
			return
		}
	}))
	defer ts.Close()

	p := &Prometheus{
		Log:                  testutil.Logger{},
		KubernetesServices:   []string{ts.URL},
		EnableRequestMetrics: true,
		Statistics:           selfstat.NewCollector(nil),
	}
	require.NoError(t, p.Init())

	u, err := url.Parse(ts.URL)
	require.NoError(t, err)
	tsAddress := u.Hostname()

	expected := []telegraf.Metric{
		metric.New(
			"prometheus_request",
			map[string]string{
				"address": tsAddress,
			},
			map[string]any{
				"content_length": int64(94),
				"response_time":  float64(0),
			},
			time.UnixMilli(0),
			telegraf.Untyped,
		),
	}

	var acc testutil.Accumulator
	require.Error(t, acc.GatherError(p.Gather))
	testutil.RequireMetricsSubset(t, expected, acc.GetTelegrafMetrics(), testutil.IgnoreFields("content_length", "response_time"), testutil.IgnoreTime())
}

func TestPrometheusInternalNoWeb(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(404)
	}))
	defer ts.Close()

	p := &Prometheus{
		Log:                  testutil.Logger{},
		KubernetesServices:   []string{ts.URL},
		EnableRequestMetrics: true,
		Statistics:           selfstat.NewCollector(nil),
	}
	require.NoError(t, p.Init())

	u, err := url.Parse(ts.URL)
	require.NoError(t, err)
	tsAddress := u.Hostname()

	expected := []telegraf.Metric{
		metric.New(
			"prometheus_request",
			map[string]string{
				"address": tsAddress,
			},
			map[string]any{
				"content_length": int64(94),
				"response_time":  float64(0),
			},
			time.UnixMilli(0),
			telegraf.Untyped,
		),
	}

	var acc testutil.Accumulator
	testutil.PrintMetrics(acc.GetTelegrafMetrics())

	require.Error(t, acc.GatherError(p.Gather))
	testutil.RequireMetricsSubset(t, expected, acc.GetTelegrafMetrics(), testutil.IgnoreFields("content_length", "response_time"), testutil.IgnoreTime())
}

func TestOpenmetricsText(t *testing.T) {
	const data = `
# HELP go_memstats_gc_cpu_fraction The fraction of this program's available CPU time used by the GC since the program started.
# TYPE go_memstats_gc_cpu_fraction gauge
go_memstats_gc_cpu_fraction -0.00014404354379774563
# HELP go_memstats_gc_sys_bytes Number of bytes used for garbage collection system metadata.
# TYPE go_memstats_gc_sys_bytes gauge
go_memstats_gc_sys_bytes 6.0936192e+07
# HELP go_memstats_heap_alloc_bytes Number of heap bytes allocated and still in use.
# TYPE go_memstats_heap_alloc_bytes gauge
go_memstats_heap_alloc_bytes 1.581062048e+09
# EOF
`
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Add("Content-Type", "application/openmetrics-text;version=1.0.0")
		if _, err := w.Write([]byte(data)); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			t.Error(err)
			return
		}
	}))
	defer ts.Close()

	p := &Prometheus{
		Log:           &testutil.Logger{},
		URLs:          []string{ts.URL},
		URLTag:        "",
		MetricVersion: 2,
		Statistics:    selfstat.NewCollector(nil),
	}
	require.NoError(t, p.Init())

	var acc testutil.Accumulator
	require.NoError(t, p.Gather(&acc))

	expected := []telegraf.Metric{
		metric.New(
			"openmetric",
			map[string]string{},
			map[string]any{"go_memstats_gc_cpu_fraction": float64(-0.00014404354379774563)},
			time.Unix(0, 0),
			telegraf.Gauge,
		),
		metric.New(
			"openmetric",
			map[string]string{},
			map[string]any{"go_memstats_gc_sys_bytes": 6.0936192e+07},
			time.Unix(0, 0),
			telegraf.Gauge,
		),
		metric.New(
			"openmetric",
			map[string]string{},
			map[string]any{"go_memstats_heap_alloc_bytes": 1.581062048e+09},
			time.Unix(0, 0),
			telegraf.Gauge,
		),
	}

	testutil.RequireMetricsEqual(t, expected, acc.GetTelegrafMetrics(), testutil.IgnoreTime(), testutil.SortMetrics())
}

func TestOpenmetricsProtobuf(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "openmetric-proto.bin"))
	require.NoError(t, err)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Add("Content-Type", "application/openmetrics-protobuf;version=1.0.0")
		if _, err := w.Write(data); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			t.Error(err)
			return
		}
	}))
	defer ts.Close()

	p := &Prometheus{
		Log:           &testutil.Logger{},
		URLs:          []string{ts.URL},
		URLTag:        "",
		MetricVersion: 2,
		Statistics:    selfstat.NewCollector(nil),
	}
	require.NoError(t, p.Init())

	var acc testutil.Accumulator
	require.NoError(t, p.Gather(&acc))

	expected := []telegraf.Metric{
		metric.New(
			"openmetric",
			map[string]string{},
			map[string]any{"go_memstats_gc_cpu_fraction": float64(-0.00014404354379774563)},
			time.Unix(0, 0),
			telegraf.Gauge,
		),
		metric.New(
			"openmetric",
			map[string]string{},
			map[string]any{"go_memstats_gc_sys_bytes": 6.0936192e+07},
			time.Unix(0, 0),
			telegraf.Gauge,
		),
		metric.New(
			"openmetric",
			map[string]string{},
			map[string]any{"go_memstats_heap_alloc_bytes": 1.581062048e+09},
			time.Unix(0, 0),
			telegraf.Gauge,
		),
	}

	testutil.RequireMetricsEqual(t, expected, acc.GetTelegrafMetrics(), testutil.IgnoreTime(), testutil.SortMetrics())
}

func TestContentTypeOverride(t *testing.T) {
	const data = `
# HELP go_memstats_gc_cpu_fraction The fraction of this program's available CPU time used by the GC since the program started.
# TYPE go_memstats_gc_cpu_fraction gauge
go_memstats_gc_cpu_fraction -0.00014404354379774563
# HELP go_memstats_gc_sys_bytes Number of bytes used for garbage collection system metadata.
# TYPE go_memstats_gc_sys_bytes gauge
go_memstats_gc_sys_bytes 6.0936192e+07
# HELP go_memstats_heap_alloc_bytes Number of heap bytes allocated and still in use.
# TYPE go_memstats_heap_alloc_bytes gauge
go_memstats_heap_alloc_bytes 1.581062048e+09
# EOF
`
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Provide a wrong version
		w.Header().Add("Content-Type", "application/vnd.google.protobuf; proto=io.prometheus.client.MetricFamily; encoding=delimited")
		if _, err := w.Write([]byte(data)); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			t.Error(err)
			return
		}
	}))
	defer ts.Close()

	p := &Prometheus{
		Log:                 &testutil.Logger{},
		URLs:                []string{ts.URL},
		URLTag:              "",
		MetricVersion:       2,
		ContentTypeOverride: "openmetrics-text",
		Statistics:          selfstat.NewCollector(nil),
	}
	require.NoError(t, p.Init())

	var acc testutil.Accumulator
	require.NoError(t, p.Gather(&acc))

	expected := []telegraf.Metric{
		metric.New(
			"openmetric",
			map[string]string{},
			map[string]any{"go_memstats_gc_cpu_fraction": float64(-0.00014404354379774563)},
			time.Unix(0, 0),
			telegraf.Gauge,
		),
		metric.New(
			"openmetric",
			map[string]string{},
			map[string]any{"go_memstats_gc_sys_bytes": 6.0936192e+07},
			time.Unix(0, 0),
			telegraf.Gauge,
		),
		metric.New(
			"openmetric",
			map[string]string{},
			map[string]any{"go_memstats_heap_alloc_bytes": 1.581062048e+09},
			time.Unix(0, 0),
			telegraf.Gauge,
		),
	}

	testutil.RequireMetricsEqual(t, expected, acc.GetTelegrafMetrics(), testutil.IgnoreTime(), testutil.SortMetrics())
}

func TestPrometheusGatherStatsSuccess(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := fmt.Fprintln(w, sampleTextFormat); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			t.Error(err)
			return
		}
	}))
	defer ts.Close()

	p := &Prometheus{
		Log:        testutil.Logger{},
		URLs:       []string{ts.URL},
		Statistics: selfstat.NewCollector(nil),
		URLTag:     "url",
	}
	require.NoError(t, p.Init())

	var acc testutil.Accumulator
	require.NoError(t, acc.GatherError(p.Gather))

	testURL := ts.URL
	require.EqualValues(t, 1, p.Statistics.Get("prometheus", "connection_status", map[string]string{"url": testURL}).Get())
	require.EqualValues(t, 1, p.Statistics.Get("prometheus", "gathers_total",
		map[string]string{"url": testURL, "status": "success"}).Get())
	require.EqualValues(t, 0, p.Statistics.Get("prometheus", "gathers_total",
		map[string]string{"url": testURL, "status": "failure"}).Get())
}

func TestPrometheusGatherStatsFailure(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer ts.Close()

	p := &Prometheus{
		Log:        testutil.Logger{},
		URLs:       []string{ts.URL},
		Statistics: selfstat.NewCollector(nil),
		URLTag:     "url",
	}
	require.NoError(t, p.Init())

	var acc testutil.Accumulator
	// Gather surfaces the per-URL error, so expect one.
	require.Error(t, acc.GatherError(p.Gather))

	testURL := ts.URL
	require.EqualValues(t, 0, p.Statistics.Get("prometheus", "connection_status", map[string]string{"url": testURL}).Get())
	require.EqualValues(t, 1, p.Statistics.Get("prometheus", "gathers_total",
		map[string]string{"url": testURL, "status": "failure"}).Get())
	require.EqualValues(t, 0, p.Statistics.Get("prometheus", "gathers_total",
		map[string]string{"url": testURL, "status": "success"}).Get())
}

func TestPrometheusGatherStatsRecovery(t *testing.T) {
	var healthy bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !healthy {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if _, err := fmt.Fprintln(w, sampleTextFormat); err != nil {
			t.Error(err)
		}
	}))
	defer ts.Close()

	p := &Prometheus{
		Log:        testutil.Logger{},
		URLs:       []string{ts.URL},
		Statistics: selfstat.NewCollector(nil),
		URLTag:     "url",
	}
	require.NoError(t, p.Init())

	testURL := ts.URL
	connect := func() int64 {
		return p.Statistics.Get("prometheus", "connection_status", map[string]string{"url": testURL}).Get()
	}
	total := func(status string) int64 {
		return p.Statistics.Get("prometheus", "gathers_total",
			map[string]string{"url": testURL, "status": status}).Get()
	}

	// First gather fails.
	var failAcc testutil.Accumulator
	require.Error(t, failAcc.GatherError(p.Gather))
	require.EqualValues(t, 0, connect())
	require.EqualValues(t, 1, total("failure"))

	// Server recovers; gauge flips to 1, success counter increments, failure unchanged.
	healthy = true
	var okAcc testutil.Accumulator
	require.NoError(t, okAcc.GatherError(p.Gather))
	require.EqualValues(t, 1, connect())
	require.EqualValues(t, 1, total("success"))
	require.EqualValues(t, 1, total("failure"))
}

func TestPrometheusGatherStatsUnregistersStaleURL(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := fmt.Fprintln(w, sampleTextFormat); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			t.Error(err)
			return
		}
	})
	ts1 := httptest.NewServer(handler)
	defer ts1.Close()
	ts2 := httptest.NewServer(handler)
	defer ts2.Close()

	p := &Prometheus{
		Log:        testutil.Logger{},
		URLs:       []string{ts1.URL, ts2.URL},
		Statistics: selfstat.NewCollector(nil),
		URLTag:     "url",
	}
	require.NoError(t, p.Init())

	// First gather scrapes both targets, registering stats for each.
	var acc1 testutil.Accumulator
	require.NoError(t, acc1.GatherError(p.Gather))
	require.NotNil(t, p.Statistics.Get("prometheus", "connection_status", map[string]string{"url": ts1.URL}))
	require.NotNil(t, p.Statistics.Get("prometheus", "connection_status", map[string]string{"url": ts2.URL}))

	// Drop the second target from discovery and gather again.
	p.URLs = []string{ts1.URL}
	var acc2 testutil.Accumulator
	require.NoError(t, acc2.GatherError(p.Gather))

	// The surviving target keeps its stats; the dropped one is unregistered.
	require.NotNil(t, p.Statistics.Get("prometheus", "connection_status", map[string]string{"url": ts1.URL}))
	require.Nil(t, p.Statistics.Get("prometheus", "connection_status", map[string]string{"url": ts2.URL}))
	require.Nil(t, p.Statistics.Get("prometheus", "gathers_total",
		map[string]string{"url": ts2.URL, "status": "success"}))
	require.Nil(t, p.Statistics.Get("prometheus", "gathers_total",
		map[string]string{"url": ts2.URL, "status": "failure"}))
}

func TestMaxParallelScrapes(t *testing.T) {
	tests := []struct {
		name     string
		limit    uint16
		expected int64
	}{
		{
			name:     "limit 1",
			limit:    1,
			expected: 1,
		},
		{
			name:     "limit 3",
			limit:    3,
			expected: 3,
		},
		{
			name:     "no limit",
			limit:    0,
			expected: 6,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Each request waits until the expected number of scrapes is in
			// flight, so the test only finishes quickly if that number is
			// actually reached, and records the peak concurrency.
			var inFlight, peak atomic.Int64
			var once sync.Once
			reached := make(chan struct{})
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				current := inFlight.Add(1)
				defer inFlight.Add(-1)
				for {
					p := peak.Load()
					if current <= p || peak.CompareAndSwap(p, current) {
						break
					}
				}
				if current >= tt.expected {
					once.Do(func() { close(reached) })
				}
				select {
				case <-reached:
				case <-time.After(2 * time.Second):
				}
				if _, err := fmt.Fprintln(w, "up 1"); err != nil {
					w.WriteHeader(http.StatusInternalServerError)
					t.Error(err)
				}
			}))
			defer ts.Close()

			p := &Prometheus{
				URLs: []string{
					ts.URL + "/metrics0",
					ts.URL + "/metrics1",
					ts.URL + "/metrics2",
					ts.URL + "/metrics3",
					ts.URL + "/metrics4",
					ts.URL + "/metrics5",
				},
				MaxParallelScrapes: tt.limit,
				Statistics:         selfstat.NewCollector(nil),
				Log:                testutil.Logger{},
			}
			require.NoError(t, p.Init())

			var acc testutil.Accumulator
			require.NoError(t, p.Gather(&acc))
			require.Empty(t, acc.Errors)
			require.EqualValues(t, 6, acc.NMetrics())
			require.Equal(t, tt.expected, peak.Load())
		})
	}
}

func TestMaxParallelScrapesOrder(t *testing.T) {
	var mu sync.Mutex
	var order []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		order = append(order, r.URL.Path)
		mu.Unlock()
		if _, err := fmt.Fprintln(w, "up 1"); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			t.Error(err)
		}
	}))
	defer ts.Close()

	p := &Prometheus{
		URLs: []string{
			ts.URL + "/metrics3",
			ts.URL + "/metrics1",
			ts.URL + "/metrics2",
			ts.URL + "/metrics0",
		},
		MaxParallelScrapes: 1,
		Statistics:         selfstat.NewCollector(nil),
		Log:                testutil.Logger{},
	}
	require.NoError(t, p.Init())

	// The targets are scraped in sorted order in every collection
	for range 2 {
		var acc testutil.Accumulator
		require.NoError(t, p.Gather(&acc))
		require.Empty(t, acc.Errors)
	}
	expected := []string{
		"/metrics0", "/metrics1", "/metrics2", "/metrics3",
		"/metrics0", "/metrics1", "/metrics2", "/metrics3",
	}
	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, expected, order)
}

func BenchmarkGatherV1(b *testing.B) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		if _, err := fmt.Fprintln(w, sampleBenchmarkTextFormat); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			b.Error(err)
		}
	}))
	defer ts.Close()

	p := &Prometheus{
		URLs:          []string{ts.URL},
		URLTag:        "url",
		MetricVersion: 1,
		Statistics:    selfstat.NewCollector(nil),
		Log:           testutil.Logger{},
	}
	require.NoError(b, p.Init())

	var acc testutil.Accumulator
	for b.Loop() {
		require.NoError(b, p.Gather(&acc))
	}
}

func BenchmarkGatherV2(b *testing.B) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		if _, err := fmt.Fprintln(w, sampleBenchmarkTextFormat); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			b.Error(err)
		}
	}))
	defer ts.Close()

	p := &Prometheus{
		URLs:          []string{ts.URL},
		URLTag:        "url",
		MetricVersion: 2,
		Statistics:    selfstat.NewCollector(nil),
		Log:           testutil.Logger{},
	}
	require.NoError(b, p.Init())

	var acc testutil.Accumulator
	for b.Loop() {
		require.NoError(b, p.Gather(&acc))
	}
}
