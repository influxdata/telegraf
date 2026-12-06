package avro_test

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/linkedin/goavro/v2"
	"github.com/stretchr/testify/require"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/config"
	"github.com/influxdata/telegraf/metric"
	"github.com/influxdata/telegraf/plugins/common/tls"
	_ "github.com/influxdata/telegraf/plugins/outputs/file"
	_ "github.com/influxdata/telegraf/plugins/outputs/kafka"
	"github.com/influxdata/telegraf/plugins/serializers/avro"
)

const valueSchema = `{"type":"record","name":"Metric","fields":[{"name":"value","type":"long"}]}`
const keySchema = `{"type":"record","name":"Key","fields":[{"name":"host","type":"string"}]}`

func decode(t *testing.T, schema string, data []byte) map[string]any {
	t.Helper()
	codec, err := goavro.NewCodec(schema)
	require.NoError(t, err)
	native, remaining, err := codec.NativeFromBinary(data)
	require.NoError(t, err)
	require.Empty(t, remaining)
	return native.(map[string]any)
}

func TestSerialize(t *testing.T) {
	tests := []struct {
		name     string
		schema   string
		fields   map[string]any
		tags     map[string]string
		expected map[string]any
	}{
		{
			name:     "long preserves integers above the JSON float range",
			schema:   valueSchema,
			fields:   map[string]any{"value": int64(9007199254740993)},
			expected: map[string]any{"value": int64(9007199254740993)},
		},
		{
			name:     "int and double schema types",
			schema:   `{"type":"record","name":"Metric","fields":[{"name":"count","type":"int"},{"name":"value","type":"double"}]}`,
			fields:   map[string]any{"count": int64(42), "value": int64(23)},
			expected: map[string]any{"count": int32(42), "value": float64(23)},
		},
		{
			name: "nullable values and defaults",
			schema: `{"type":"record","name":"Metric","fields":[
        {"name":"host","type":["null","string"]},
        {"name":"other","type":["null","long"],"default":null}]}`,
			tags:     map[string]string{"host": "node"},
			expected: map[string]any{"host": map[string]any{"string": "node"}, "other": nil},
		},
		{
			name: "enum and schema default",
			schema: `{"type":"record","name":"Metric","fields":[
        {"name":"state","type":{"type":"enum","name":"State","symbols":["ON","OFF"]}},
        {"name":"value","type":"long","default":7}]}`,
			tags:     map[string]string{"state": "ON"},
			expected: map[string]any{"state": "ON", "value": int64(7)},
		},
		{
			name:     "fields win over matching tags and extra values are ignored",
			schema:   valueSchema,
			tags:     map[string]string{"value": "tag", "unused": "ignored"},
			fields:   map[string]any{"value": uint64(42), "other": math.NaN()},
			expected: map[string]any{"value": int64(42)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &avro.Serializer{Schema: tt.schema}
			require.NoError(t, s.Init())
			m := metric.New("test", tt.tags, tt.fields, time.Unix(1, 0))
			data, err := s.Serialize(m)
			require.NoError(t, err)
			require.Equal(t, tt.expected, decode(t, tt.schema, data))
			key, err := s.SerializeKey(m)
			require.NoError(t, err)
			require.Nil(t, key)
		})
	}
}

func TestMetadata(t *testing.T) {
	schema := `{"type":"record","name":"Metric","fields":[{"name":"name","type":"string"},{"name":"time","type":"long"}]}`
	stamp := time.Unix(-1, 123456789)
	for _, tt := range []struct {
		format   string
		expected int64
	}{
		{"", -1}, {"unix", -1}, {"unix_ms", -877}, {"unix_us", -876544}, {"unix_ns", -876543211},
	} {
		t.Run(tt.format, func(t *testing.T) {
			s := &avro.Serializer{Schema: schema, MeasurementField: "name", Timestamp: "time", TimestampFormat: tt.format}
			require.NoError(t, s.Init())
			data, err := s.Serialize(metric.New("cpu", nil, map[string]any{"name": "field"}, stamp))
			require.NoError(t, err)
			require.Equal(t, map[string]any{"name": "cpu", "time": tt.expected}, decode(t, schema, data))
		})
	}
	s := &avro.Serializer{Schema: schema, MeasurementField: "name", Timestamp: "time"}
	require.NoError(t, s.Init())
	stamp = time.Date(2500, time.January, 1, 0, 0, 0, 0, time.UTC)
	data, err := s.Serialize(metric.New("cpu", nil, nil, stamp))
	require.NoError(t, err)
	require.Equal(t, stamp.Unix(), decode(t, schema, data)["time"])
}

func TestConfluentKeysAndValues(t *testing.T) {
	s := &avro.Serializer{Schema: valueSchema, SchemaID: 17, KeySchema: keySchema, KeySchemaID: 23}
	require.NoError(t, s.Init())
	m := metric.New("test", map[string]string{"host": "node"}, map[string]any{"value": int64(42)}, time.Unix(1, 0))
	value, err := s.Serialize(m)
	require.NoError(t, err)
	// Avro long 42 is zig-zag encoded as 84, after magic byte and schema ID.
	require.Equal(t, []byte{0, 0, 0, 0, 17, 84}, value)
	key, err := s.SerializeKey(m)
	require.NoError(t, err)
	require.Equal(t, []byte{0, 0, 0, 0, 23, 8, 'n', 'o', 'd', 'e'}, key)
}

func TestSerializeBatch(t *testing.T) {
	s := &avro.Serializer{Schema: valueSchema}
	require.NoError(t, s.Init())
	metrics := []telegraf.Metric{
		metric.New("test", nil, map[string]any{"value": int64(42)}, time.Unix(1, 0)),
		metric.New("test", nil, map[string]any{"value": int64(23)}, time.Unix(2, 0)),
	}
	data, err := s.SerializeBatch(metrics)
	require.NoError(t, err)
	require.Equal(t, []byte{84, 46}, data)
	s.SchemaID = 17
	data, err = s.SerializeBatch(metrics)
	require.ErrorContains(t, err, "one metric per message")
	require.Nil(t, data)
	data, err = s.SerializeBatch(metrics[:1])
	require.NoError(t, err)
	require.Equal(t, []byte{0, 0, 0, 0, 17, 84}, data)
	data, err = s.SerializeBatch(nil)
	require.NoError(t, err)
	require.Empty(t, data)
}

func TestInvalidMetric(t *testing.T) {
	s := &avro.Serializer{Schema: valueSchema}
	require.NoError(t, s.Init())
	for _, fields := range []map[string]any{
		{}, {"value": "wrong type"}, {"value": uint64(math.MaxUint64)}, {"value": 1.5}, {"value": math.NaN()},
	} {
		m := metric.New("test", nil, fields, time.Unix(1, 0))
		data, err := s.Serialize(m)
		require.Error(t, err)
		require.Nil(t, data)
	}
	valid := metric.New("test", nil, map[string]any{"value": int64(42)}, time.Unix(1, 0))
	invalid := metric.New("test", nil, map[string]any{"value": "wrong"}, time.Unix(1, 0))
	data, err := s.SerializeBatch([]telegraf.Metric{valid, invalid})
	require.Error(t, err)
	require.Nil(t, data)
}

func TestInvalidConfig(t *testing.T) {
	for _, tt := range []struct {
		name       string
		serializer avro.Serializer
	}{
		{"missing schema", avro.Serializer{}},
		{"invalid schema", avro.Serializer{Schema: "invalid"}},
		{"non-record schema", avro.Serializer{Schema: `"long"`}},
		{"bad key schema", avro.Serializer{Schema: valueSchema, KeySchema: "invalid"}},
		{"missing key schema", avro.Serializer{Schema: valueSchema, KeySchemaID: 1}},
		{"conflicting sources", avro.Serializer{Schema: valueSchema, SchemaRegistry: "http://localhost", SchemaID: 1}},
		{"missing ID", avro.Serializer{SchemaRegistry: "http://localhost"}},
		{"invalid timestamp", avro.Serializer{Schema: valueSchema, TimestampFormat: "invalid"}},
		{"matching metadata", avro.Serializer{Schema: valueSchema, Timestamp: "same", MeasurementField: "same"}},
		{"invalid URL", avro.Serializer{SchemaRegistry: "://invalid", SchemaID: 1}},
		{"unsupported URL", avro.Serializer{SchemaRegistry: "file:///tmp/schema", SchemaID: 1}},
		{"URL query", avro.Serializer{SchemaRegistry: "https://registry.test/?query=yes", SchemaID: 1}},
		{"negative timeout", avro.Serializer{SchemaRegistry: "http://localhost", SchemaID: 1, SchemaRegistryTimeout: -1}},
		{"bad CA", avro.Serializer{SchemaRegistry: "http://localhost", SchemaID: 1, SchemaRegistryTLS: tls.ClientConfig{TLSCA: "missing-cert.pem"}}},
	} {
		t.Run(tt.name, func(t *testing.T) { require.Error(t, tt.serializer.Init()) })
	}
}

func TestRegistry(t *testing.T) {
	requests := make(map[string]int)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, password, ok := r.BasicAuth()
		if !ok || user != "user" || password != "password" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		requests[r.URL.Path]++
		schema := valueSchema
		if r.URL.Path == "/registry/schemas/ids/23" {
			schema = keySchema
		}
		if err := json.NewEncoder(w).Encode(map[string]string{"schema": schema, "schemaType": "AVRO"}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600))
	s := &avro.Serializer{
		SchemaRegistry: "https://user:password@" + server.Listener.Addr().String() + "/registry/",
		SchemaID:       17, KeySchemaID: 23, SchemaRegistryTLS: tls.ClientConfig{TLSCA: ca},
	}
	require.NoError(t, s.Init())
	require.Equal(t, map[string]int{"/registry/schemas/ids/17": 1, "/registry/schemas/ids/23": 1}, requests)
	c := config.NewConfig()
	text := fmt.Sprintf(`[[outputs.kafka]]
brokers = ["localhost:9092"]
topic = "metrics"
data_format = "avro"
avro_schema_registry = %q
avro_schema_id = 17
avro_key_schema_id = 23
[outputs.kafka.avro_schema_registry_tls]
tls_ca = %q
`, s.SchemaRegistry, ca)
	require.NoError(t, c.LoadConfigData([]byte(text), ""))
	require.Equal(t, map[string]int{"/registry/schemas/ids/17": 2, "/registry/schemas/ids/23": 2}, requests)
	server.Close()
	m := metric.New("test", map[string]string{"host": "node"}, map[string]any{"value": int64(42)}, time.Unix(1, 0))
	for range 3 {
		data, err := s.Serialize(m)
		require.NoError(t, err)
		require.Equal(t, uint32(17), binary.BigEndian.Uint32(data[1:5]))
		require.Equal(t, int64(42), decode(t, valueSchema, data[5:])["value"])
		key, err := s.SerializeKey(m)
		require.NoError(t, err)
		require.Equal(t, uint32(23), binary.BigEndian.Uint32(key[1:5]))
		require.Equal(t, "node", decode(t, keySchema, key[5:])["host"])
	}
}

func TestRegistryTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer server.Close()
	s := &avro.Serializer{SchemaRegistry: server.URL, SchemaID: 1, SchemaRegistryTimeout: config.Duration(20 * time.Millisecond)}
	require.ErrorIs(t, s.Init(), context.DeadlineExceeded)
}

func TestRegistrySameSchema(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if err := json.NewEncoder(w).Encode(map[string]string{"schema": valueSchema}); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	s := &avro.Serializer{SchemaRegistry: server.URL, SchemaID: 17, KeySchemaID: 17}
	require.NoError(t, s.Init())
	require.Equal(t, 1, calls)
}

func TestRegistryErrors(t *testing.T) {
	for _, tt := range []struct {
		name   string
		status int
		body   string
	}{
		{"missing", http.StatusNotFound, `{"error_code":40403}`},
		{"bad JSON", http.StatusOK, "invalid"},
		{"empty schema", http.StatusOK, `{}`},
		{"wrong schema type", http.StatusOK, `{"schemaType":"PROTOBUF","schema":"invalid"}`},
		{"bad schema", http.StatusOK, `{"schema":"invalid"}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				_, err := fmt.Fprint(w, tt.body)
				if err != nil {
					t.Error(err)
				}
			}))
			defer server.Close()
			s := &avro.Serializer{SchemaRegistry: server.URL, SchemaID: 1}
			require.Error(t, s.Init())
		})
	}
}

func TestConcurrentSerialization(t *testing.T) {
	s := &avro.Serializer{Schema: valueSchema}
	require.NoError(t, s.Init())
	m := metric.New("test", nil, map[string]any{"value": int64(42)}, time.Unix(1, 0))
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			data, err := s.Serialize(m)
			if err != nil {
				t.Error(err)
				return
			}
			if string(data) != "\x54" {
				t.Errorf("wrong bytes: %x", data)
			}
		})
	}
	wg.Wait()
}

func TestConfig(t *testing.T) {
	for _, output := range []string{
		`[[outputs.file]]` + "\n" + `files = ["stdout"]`,
		`[[outputs.kafka]]` + "\n" + `brokers = ["localhost:9092"]` + "\n" + `topic = "metrics"`,
	} {
		c := config.NewConfig()
		text := output + "\n" + `data_format = "avro"` + "\n" + `avro_schema = '` + valueSchema + "'\n" +
			`avro_key_schema = '` + keySchema + "'\n" + `avro_schema_id = 17` + "\n" + `avro_key_schema_id = 23`
		require.NoError(t, c.LoadConfigData([]byte(text), ""))
		require.Len(t, c.Outputs, 1)
	}
}

func TestConfigInvalidSchemaIDs(t *testing.T) {
	for _, name := range []string{"avro_schema_id", "avro_key_schema_id"} {
		for _, id := range []string{"-1", "4294967296"} {
			c := config.NewConfig()
			text := `[[outputs.file]]` + "\n" + `files = ["stdout"]` + "\n" +
				`data_format = "avro"` + "\n" + `avro_schema = '` + valueSchema + "'\n" +
				`avro_key_schema = '` + keySchema + "'\n" + name + " = " + id
			require.Error(t, c.LoadConfigData([]byte(text), ""), "%s = %s", name, id)
		}
	}
}

func BenchmarkSerialize(b *testing.B) {
	s := &avro.Serializer{Schema: valueSchema}
	if err := s.Init(); err != nil {
		b.Fatal(err)
	}
	m := metric.New("test", nil, map[string]any{"value": int64(42)}, time.Unix(1, 0))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := s.Serialize(m); err != nil {
			b.Fatal(err)
		}
	}
}
