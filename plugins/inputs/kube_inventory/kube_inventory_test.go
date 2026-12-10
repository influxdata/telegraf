package kube_inventory

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/influxdata/telegraf/testutil"
)

const podListResponse = `{"kind":"PodList","apiVersion":"v1","metadata":{},` +
	`"items":[{"metadata":{"name":"test-pod","namespace":"default",` +
	`"creationTimestamp":"2026-12-09T09:00:00Z"},"spec":{"containers":` +
	`[{"name":"app","image":"nginx:latest"}]},"status":{"phase":"Running"}}]}`

func TestGatherWithZeroResponseTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintln(w, podListResponse)
	}))
	defer server.Close()

	tokenFile := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(tokenFile, []byte("test-token"), 0o600))

	plugin := &KubernetesInventory{
		URL:             server.URL,
		Namespace:       "default",
		BearerToken:     tokenFile,
		ResourceInclude: []string{"pods"},
		ResponseTimeout: 0,
		Log:             testutil.Logger{},
	}

	require.NoError(t, plugin.Init())

	var acc testutil.Accumulator
	require.NoError(t, plugin.Gather(&acc))
	require.Empty(t, acc.Errors)
	require.NotEmpty(t, acc.GetTelegrafMetrics())
}
