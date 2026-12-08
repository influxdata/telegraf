package avro_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/influxdata/telegraf/plugins/common/avro"
)

func TestConcurrentSchemaLookup(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/schemas/ids/4294967295" {
			t.Errorf("unexpected schema path: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		calls.Add(1)
		if err := json.NewEncoder(w).Encode(map[string]string{"schema": `"long"`}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	registry, err := avro.NewSchemaRegistry(server.URL, "", 0)
	require.NoError(t, err)
	require.Zero(t, calls.Load())
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			value, err := registry.GetSchemaAndCodec(^uint32(0))
			if err != nil {
				t.Error(err)
				return
			}
			if value.Schema != `"long"` || value.Codec == nil {
				t.Errorf("unexpected schema and codec: %+v", value)
			}
		})
	}
	wg.Wait()
	require.EqualValues(t, 1, calls.Load())
}

func TestSchemaCompilationCanBeRetried(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		schema := "invalid"
		if calls.Add(1) > 1 {
			schema = `"long"`
		}
		if err := json.NewEncoder(w).Encode(map[string]string{"schema": schema}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	registry, err := avro.NewSchemaRegistry(server.URL, "", 0)
	require.NoError(t, err)
	_, err = registry.GetSchemaAndCodec(1)
	require.Error(t, err)
	value, err := registry.GetSchemaAndCodec(1)
	require.NoError(t, err)
	require.Equal(t, `"long"`, value.Schema)
	_, err = registry.GetSchemaAndCodec(1)
	require.NoError(t, err)
	require.EqualValues(t, 2, calls.Load())
}
