package fireboard

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/metric"
	"github.com/influxdata/telegraf/testutil"
)

const (
	fixtureDriveCreated = "2021-07-04T12:00:05Z"
	fixtureDeviceDate   = "2021-07-04 12:00:01 UTC"
)

// newTestServer serves whatever body currently holds, checking the request headers.
func newTestServer(t *testing.T, body *atomic.Value) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ua := r.Header.Get("User-Agent"); ua != "Telegraf" {
			w.WriteHeader(http.StatusBadRequest)
			t.Errorf("unexpected User-Agent %q", ua)
			return
		}
		if auth := r.Header.Get("Authorization"); auth != "Token testtoken" {
			w.WriteHeader(http.StatusForbidden)
			t.Errorf("unexpected Authorization %q", auth)
			return
		}
		w.WriteHeader(http.StatusOK)
		if _, err := w.Write([]byte(body.Load().(string))); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(ts.Close)
	return ts
}

func loadFixture(t *testing.T) string {
	t.Helper()
	buf, err := os.ReadFile("testdata/devices.json")
	require.NoError(t, err)
	return string(buf)
}

func newTestPlugin(url string) *Fireboard {
	plugin := newFireboard()
	plugin.AuthToken = "testtoken"
	plugin.URL = url
	return plugin
}

func filterMetrics(metrics []telegraf.Metric, measurement string) []telegraf.Metric {
	var out []telegraf.Metric
	for _, m := range metrics {
		if m.Name() == measurement {
			out = append(out, m)
		}
	}
	return out
}

func TestFireboard(t *testing.T) {
	var body atomic.Value
	body.Store(loadFixture(t))
	ts := newTestServer(t, &body)

	plugin := newTestPlugin(ts.URL)
	require.NoError(t, plugin.Init())

	var acc testutil.Accumulator
	require.NoError(t, plugin.Gather(&acc))
	require.Empty(t, acc.Errors)

	driveTime := time.Date(2021, 7, 4, 12, 0, 5, 0, time.UTC)
	deviceTime := time.Date(2021, 7, 4, 12, 0, 1, 0, time.UTC)

	expected := []telegraf.Metric{
		// Temperatures: no channel_name tag by default
		metric.New("fireboard",
			map[string]string{
				"title":   "telegraf-FireBoard",
				"uuid":    "b55e766c-b308-49b5-93a4-df89fe31efd0",
				"channel": "1",
				"scale":   "Fahrenheit",
			},
			map[string]any{"temperature": 79.9},
			time.Unix(0, 0),
		),
		metric.New("fireboard",
			map[string]string{
				"title":   "pellet-grill",
				"uuid":    "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa",
				"channel": "7",
				"scale":   "Fahrenheit",
			},
			map[string]any{"temperature": 324.5},
			time.Unix(0, 0),
		),
		metric.New("fireboard",
			map[string]string{
				"title":   "spark",
				"uuid":    "cccccccc-cccc-cccc-cccc-cccccccccccc",
				"channel": "1",
				"scale":   "Fahrenheit",
			},
			map[string]any{"temperature": 225.0},
			time.Unix(0, 0),
		),
		// Drive log: fractions scaled to percent, timestamped with the log's creation time
		metric.New("fireboard_drive",
			map[string]string{
				"title":       "pellet-grill",
				"uuid":        "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa",
				"model":       "FBXPD",
				"pel_state":   "RUNNING",
				"pel_profile": "Standard Default",
			},
			map[string]any{
				"drive_percent":    42.5,
				"setpoint":         325.0,
				"current_temp":     324.5,
				"vbatt":            3.0,
				"power_mode":       0,
				"mode_type":        2,
				"drive_type":       2,
				"tied_channel":     int64(7),
				"fan_speed_target": 42.5,
				"lid_paused":       false,
				"pid_output":       0.425,
				"pid_error_sum":    120.5,
				"pid_kd_output":    0.002,
				"pid_kp_output":    0.005,
				"pid_ki_output":    0.241,
				"pid_last_error":   0.5,
				"pid_kp":           0.01,
				"pid_ki":           0.002,
				"pid_kd":           0.005,
			},
			driveTime,
		),
		// Alerts: only channels present in latest_temps; one metric per alert id
		metric.New("fireboard_alert",
			map[string]string{
				"title":        "telegraf-FireBoard",
				"uuid":         "b55e766c-b308-49b5-93a4-df89fe31efd0",
				"channel":      "1",
				"channel_name": "Instant Probe",
				"scale":        "Fahrenheit",
				"alert_id":     "1001",
			},
			map[string]any{"enabled": true, "temp_max": 205.0},
			time.Unix(0, 0),
		),
		metric.New("fireboard_alert",
			map[string]string{
				"title":        "pellet-grill",
				"uuid":         "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa",
				"channel":      "7",
				"channel_name": "Pit",
				"scale":        "Fahrenheit",
				"alert_id":     "2001",
			},
			map[string]any{"enabled": true, "temp_max": 350.0},
			time.Unix(0, 0),
		),
		metric.New("fireboard_alert",
			map[string]string{
				"title":        "pellet-grill",
				"uuid":         "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa",
				"channel":      "7",
				"channel_name": "Pit",
				"scale":        "Fahrenheit",
				"alert_id":     "2002",
			},
			map[string]any{"enabled": true, "temp_min": 275.0},
			time.Unix(0, 0),
		),
		// Device log: battery fraction scaled to percent, timestamped with the log's date
		metric.New("fireboard_device",
			map[string]string{
				"title": "pellet-grill",
				"uuid":  "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa",
				"model": "FBXPD",
			},
			map[string]any{
				"onboard_temp":  95.0,
				"signal_level":  -65,
				"vbatt":         3.0,
				"vbatt_percent": 85.0,
			},
			deviceTime,
		),
	}

	actual := acc.GetTelegrafMetrics()
	testutil.RequireMetricsEqual(t, expected, actual, testutil.SortMetrics(), testutil.IgnoreTime())

	// Drive and device logs carry the API's timestamps, not the collection time.
	drive := filterMetrics(actual, "fireboard_drive")
	require.Len(t, drive, 1)
	require.Equal(t, driveTime, drive[0].Time().UTC())
	device := filterMetrics(actual, "fireboard_device")
	require.Len(t, device, 1)
	require.Equal(t, deviceTime, device[0].Time().UTC())
}

func TestFireboardIncludeChannelName(t *testing.T) {
	var body atomic.Value
	body.Store(loadFixture(t))
	ts := newTestServer(t, &body)

	plugin := newTestPlugin(ts.URL)
	plugin.IncludeChannelName = true
	require.NoError(t, plugin.Init())

	var acc testutil.Accumulator
	require.NoError(t, plugin.Gather(&acc))

	names := make(map[string]string)
	for _, m := range filterMetrics(acc.GetTelegrafMetrics(), "fireboard") {
		name, ok := m.GetTag("channel_name")
		require.True(t, ok, "missing channel_name tag on %v", m)
		title, _ := m.GetTag("title")
		names[title] = name
	}
	require.Equal(t, map[string]string{
		"telegraf-FireBoard": "Instant Probe",
		"pellet-grill":       "Pit",
		"spark":              "", // no matching channel entry
	}, names)
}

func TestFireboardOnlyNewerLogs(t *testing.T) {
	fixture := loadFixture(t)
	var body atomic.Value
	body.Store(fixture)
	ts := newTestServer(t, &body)

	plugin := newTestPlugin(ts.URL)
	require.NoError(t, plugin.Init())

	gather := func() (drive, device int) {
		t.Helper()
		var acc testutil.Accumulator
		require.NoError(t, plugin.Gather(&acc))
		require.Empty(t, acc.Errors)
		metrics := acc.GetTelegrafMetrics()
		// Temperatures are unaffected by log de-duplication.
		require.Len(t, filterMetrics(metrics, "fireboard"), 3)
		return len(filterMetrics(metrics, "fireboard_drive")), len(filterMetrics(metrics, "fireboard_device"))
	}

	// First collection emits both logs.
	drive, device := gather()
	require.Equal(t, 1, drive)
	require.Equal(t, 1, device)

	// The API keeps returning the same logs (e.g. after the device goes offline);
	// they must not be emitted again.
	drive, device = gather()
	require.Zero(t, drive)
	require.Zero(t, device)

	// A newer drive log arrives while the device log is unchanged.
	body.Store(strings.Replace(fixture, fixtureDriveCreated, "2021-07-04T12:01:05Z", 1))
	drive, device = gather()
	require.Equal(t, 1, drive)
	require.Zero(t, device)

	// An older log than the last one emitted is ignored.
	body.Store(strings.Replace(fixture, fixtureDriveCreated, "2021-07-04T11:59:05Z", 1))
	drive, _ = gather()
	require.Zero(t, drive)

	// A newer device log arrives.
	body.Store(strings.Replace(fixture, fixtureDeviceDate, "2021-07-04 12:05:01 UTC", 1))
	_, device = gather()
	require.Equal(t, 1, device)
}

func TestFireboardInvalidLogTime(t *testing.T) {
	fixture := loadFixture(t)
	fixture = strings.Replace(fixture, fixtureDriveCreated, "not-a-time", 1)
	fixture = strings.Replace(fixture, fixtureDeviceDate, "", 1)
	var body atomic.Value
	body.Store(fixture)
	ts := newTestServer(t, &body)

	plugin := newTestPlugin(ts.URL)
	require.NoError(t, plugin.Init())

	var acc testutil.Accumulator
	require.NoError(t, plugin.Gather(&acc))
	require.Len(t, acc.Errors, 2)

	metrics := acc.GetTelegrafMetrics()
	require.Empty(t, filterMetrics(metrics, "fireboard_drive"))
	require.Empty(t, filterMetrics(metrics, "fireboard_device"))
	require.Len(t, filterMetrics(metrics, "fireboard"), 3)
}

func TestPercent(t *testing.T) {
	// Fractions observed from a live FBXPD whose plain "* 100" result carried
	// float noise, plus the 0-1 bounds.
	tests := []struct {
		in       float64
		expected float64
	}{
		{in: 0.153, expected: 15.3},
		{in: 0.141, expected: 14.1},
		{in: 0.132, expected: 13.2},
		{in: 0.229, expected: 22.9},
		{in: 0.105721, expected: 10.5721},
		{in: 0.162787, expected: 16.2787},
		{in: 0.230753, expected: 23.0753},
		{in: 0.134864, expected: 13.4864},
		{in: 0, expected: 0},
		{in: 1, expected: 100},
	}
	for _, tt := range tests {
		// A zero delta asserts an exact match: the rounding must remove float noise.
		require.InDelta(t, tt.expected, percent(tt.in), 0, "percent(%v)", tt.in)
	}
}
