package influxdb_v3

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/internal"
	"github.com/influxdata/telegraf/metric"
	"github.com/influxdata/telegraf/testutil"
)

func TestExponentialBackoffCalculation(t *testing.T) {
	c := &client{}
	tests := []struct {
		retryCount int
		expected   time.Duration
	}{
		{retryCount: 0, expected: 0},
		{retryCount: 1, expected: 25 * time.Millisecond},
		{retryCount: 5, expected: 625 * time.Millisecond},
		{retryCount: 10, expected: 2500 * time.Millisecond},
		{retryCount: 30, expected: 22500 * time.Millisecond},
		{retryCount: 40, expected: 40 * time.Second},
		{retryCount: 50, expected: 60 * time.Second}, // max hit
		{retryCount: 100, expected: 60 * time.Second},
		{retryCount: 1000, expected: 60 * time.Second},
	}
	for _, test := range tests {
		t.Run(fmt.Sprintf("%d_retries", test.retryCount), func(t *testing.T) {
			c.retryCount = test.retryCount
			require.EqualValues(t, test.expected, c.getRetryDuration(http.Header{}))
		})
	}
}

func TestExponentialBackoffCalculationWithRetryAfter(t *testing.T) {
	c := &client{}
	tests := []struct {
		retryCount int
		retryAfter string
		expected   time.Duration
	}{
		{retryCount: 0, retryAfter: "0", expected: 0},
		{retryCount: 0, retryAfter: "10", expected: 10 * time.Second},
		{retryCount: 0, retryAfter: "60", expected: 60 * time.Second},
		{retryCount: 0, retryAfter: "600", expected: 600 * time.Second},
		{retryCount: 0, retryAfter: "601", expected: 600 * time.Second}, // max hit
		{retryCount: 40, retryAfter: "39", expected: 40 * time.Second},  // retryCount wins
		{retryCount: 40, retryAfter: "41", expected: 41 * time.Second},  // retryAfter wins
		{retryCount: 100, retryAfter: "100", expected: 100 * time.Second},
	}
	for _, test := range tests {
		t.Run(fmt.Sprintf("%d_retries", test.retryCount), func(t *testing.T) {
			c.retryCount = test.retryCount
			hdr := http.Header{}
			hdr.Add("Retry-After", test.retryAfter)
			require.EqualValues(t, test.expected, c.getRetryDuration(hdr))
		})
	}
}

func TestClientCloseBeforeConnect(t *testing.T) {
	c := &client{}
	require.NotPanics(t, c.close)
}

func TestClientWriteReturnsPartialWriteErrorAfterContinue(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer ts.Close()

	cfg := &clientConfig{
		Database:        "default",
		DatabaseTag:     "db",
		ContentEncoding: "identity",
	}
	c, err := newClient(ts.URL, cfg, testutil.Logger{})
	require.NoError(t, err)
	require.NoError(t, c.connect())
	defer c.close()

	invalid := metric.New("", map[string]string{"db": "db1"}, map[string]any{"v": 1}, time.Unix(0, 1))
	valid1 := metric.New("cpu", map[string]string{"db": "db1"}, map[string]any{"v": 2}, time.Unix(0, 2))
	valid2 := metric.New("cpu", map[string]string{"db": "db2"}, map[string]any{"v": 3}, time.Unix(0, 3))

	err = c.write(t.Context(), []telegraf.Metric{invalid, valid1, valid2})
	var writeErr *internal.PartialWriteError
	require.ErrorAs(t, err, &writeErr)
	require.ElementsMatch(t, []int{0}, writeErr.MetricsReject)
	require.ElementsMatch(t, []int{1, 2}, writeErr.MetricsAccept)
}

func TestClientWrite413SplitContinuesAndAcceptsAll(t *testing.T) {
	var db2Writes int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			t.Error(err)
			return
		}
		if strings.Count(strings.TrimSpace(string(body)), "\n") >= 1 {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		if r.URL.Query().Get("db") == "db2" {
			db2Writes++
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer ts.Close()

	cfg := &clientConfig{
		Database:        "default",
		DatabaseTag:     "db",
		ContentEncoding: "identity",
	}
	c, err := newClient(ts.URL, cfg, testutil.Logger{})
	require.NoError(t, err)
	require.NoError(t, c.connect())
	defer c.close()

	metrics := []telegraf.Metric{
		metric.New("cpu", map[string]string{"db": "db1"}, map[string]any{"v": 1}, time.Unix(0, 1)),
		metric.New("cpu", map[string]string{"db": "db1"}, map[string]any{"v": 2}, time.Unix(0, 2)),
		metric.New("cpu", map[string]string{"db": "db2"}, map[string]any{"v": 3}, time.Unix(0, 3)),
	}
	require.NoError(t, c.write(t.Context(), metrics))
	require.Equal(t, 1, db2Writes)
}
