package opensearch

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/influxdata/telegraf/config"
	"github.com/influxdata/telegraf/testutil"
)

func TestConnectWithEnableSniffer(t *testing.T) {
	var mu sync.Mutex
	var paths []string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if strings.HasPrefix(r.URL.Path, "/_nodes") {
			fmt.Fprint(w, `{"nodes":{"node1":{"http":{"publish_address":"127.0.0.1:9200"}}}}`)
			return
		}
		fmt.Fprint(w, `{}`)
	}))
	defer server.Close()

	plugin := &Opensearch{
		URLs:          []string{server.URL},
		IndexName:     "telegraf",
		TemplateName:  "telegraf",
		Timeout:       config.Duration(5 * time.Second),
		EnableSniffer: true,
		Log:           testutil.Logger{},
	}

	require.NoError(t, plugin.Init())
	require.NoError(t, plugin.Connect())
	t.Cleanup(func() {
		require.NoError(t, plugin.Close())
	})

	mu.Lock()
	defer mu.Unlock()

	var found bool
	for _, path := range paths {
		if strings.HasPrefix(path, "/_nodes") {
			found = true
		}
	}
	require.True(t, found, "expected the sniffer to query the node list, got requests to %v", paths)
}
