package iggy

import (
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/apache/iggy/foreign/go/client/reader"
	iggcon "github.com/apache/iggy/foreign/go/contracts"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/config"
	"github.com/influxdata/telegraf/internal"
	"github.com/influxdata/telegraf/metric"
	common "github.com/influxdata/telegraf/plugins/common/iggy"
	"github.com/influxdata/telegraf/plugins/serializers/influx"
	"github.com/influxdata/telegraf/testutil"
)

// startServer runs an Iggy server. The server tells clients its own port, so the
// port must be the same inside and outside the container.
func startServer(t *testing.T, tls bool) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	_, port, err := net.SplitHostPort(listener.Addr().String())
	require.NoError(t, err)
	require.NoError(t, listener.Close())

	server := testutil.Container{
		Image:        "apache/iggy:0.10.0",
		ExposedPorts: []string{port},
		Env: map[string]string{
			"IGGY_ROOT_USERNAME":           "iggy",
			"IGGY_ROOT_PASSWORD":           "iggy",
			"IGGY_TCP_ADDRESS":             "0.0.0.0:" + port,
			"IGGY_NODE_ADVERTISED_ADDRESS": "localhost",
			"IGGY_SHARDING_CPU_ALLOCATION": "2",
			"IGGY_TCP_TLS_ENABLED":         strconv.FormatBool(tls),
			"IGGY_TCP_TLS_SELF_SIGNED":     strconv.FormatBool(tls),
		},
		HostConfigModifier: func(hc *container.HostConfig) {
			hc.PortBindings = network.PortMap{network.MustParsePort(port + "/tcp"): {{HostPort: port}}}
			// Iggy uses io_uring, which the default profile of Docker blocks.
			hc.SecurityOpt = []string{"seccomp=unconfined"}
			hc.CapAdd = []string{"SYS_NICE"}
			hc.Ulimits = []*container.Ulimit{{Name: "memlock", Soft: -1, Hard: -1}}
		},
		WaitingFor: wait.ForLog("server client listeners started"),
	}
	require.NoError(t, server.Start(), "failed to start container")
	t.Cleanup(server.Terminate)
	return "localhost:" + port
}

func newPlugin(t *testing.T, address string) *Iggy {
	t.Helper()
	serializer := &influx.Serializer{}
	require.NoError(t, serializer.Init())
	plugin := &Iggy{
		Config:     common.DefaultConfig(),
		Topic:      "metrics",
		TopicTag:   "topic",
		RoutingTag: "host",
		Timeout:    config.Duration(5 * time.Second),
		Log:        testutil.Logger{},
		serializer: serializer,
	}
	plugin.Address = address
	plugin.Username = config.NewSecret([]byte("iggy"))
	plugin.Password = config.NewSecret([]byte("iggy"))
	plugin.Partitions = 4
	return plugin
}

func newMetric(value int, tags map[string]string) telegraf.Metric {
	return metric.New("m", tags, map[string]any{"value": value}, time.Unix(0, 0))
}

// read returns the payloads of a topic by partition.
func read(t *testing.T, plugin *Iggy, topic string, count int) map[uint32][]string {
	t.Helper()
	ids, err := common.EnsureTopic(t.Context(), plugin.client, &plugin.Config, topic)
	require.NoError(t, err)
	id, err := iggcon.NewIdentifier("test")
	require.NoError(t, err)
	consumer, err := reader.NewIggyConsumer(t.Context(), plugin.client, ids.Stream, ids.Topic, iggcon.NewSingleConsumer(id), reader.WithPartitions(0, 1, 2, 3))
	require.NoError(t, err)
	defer consumer.Shutdown(t.Context()) //nolint:errcheck // The test is over.
	result := make(map[uint32][]string)
	for range count {
		m, err := consumer.Next(t.Context())
		require.NoError(t, err)
		result[m.PartitionID] = append(result[m.PartitionID], string(m.Message.Payload))
	}
	return result
}

func TestInitFail(t *testing.T) {
	plugin := newPlugin(t, "localhost:8090")
	plugin.Topic = ""
	require.ErrorContains(t, plugin.Init(), "topic must not be empty")
	plugin = newPlugin(t, "localhost:8090")
	plugin.Timeout = 0
	require.ErrorContains(t, plugin.Init(), "timeout must be positive")
}

func TestConnectFailIsRetriable(t *testing.T) {
	plugin := newPlugin(t, "localhost:1")
	plugin.Timeout = config.Duration(200 * time.Millisecond)
	require.NoError(t, plugin.Init())
	var startupErr *internal.StartupError
	require.ErrorAs(t, plugin.Connect(), &startupErr)
	require.True(t, startupErr.Retry)
	require.NoError(t, plugin.Close())
}

func TestWriteIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	plugin := newPlugin(t, startServer(t, false))
	require.NoError(t, plugin.Init())
	require.NoError(t, plugin.Connect())
	defer plugin.Close()

	// The metrics of a host stay in order in one partition, and a tag chooses
	// another topic.
	metrics := make([]telegraf.Metric, 0, 41)
	for n := range 40 {
		metrics = append(metrics, newMetric(n, map[string]string{"host": strconv.Itoa(n % 4)}))
	}
	metrics = append(metrics, newMetric(99, map[string]string{"topic": "other"}))
	require.NoError(t, plugin.Write(metrics))
	next := map[string]int{"0": 0, "1": 1, "2": 2, "3": 3}
	where := make(map[string]uint32)
	for partition, payloads := range read(t, plugin, "metrics", 40) {
		for _, payload := range payloads {
			host := payload[len("m,host=") : len("m,host=")+1]
			require.Equal(t, "m,host="+host+" value="+strconv.Itoa(next[host])+"i 0\n", payload)
			next[host] += 4
			if known, found := where[host]; found {
				require.Equal(t, known, partition)
			}
			where[host] = partition
		}
	}
	for _, payloads := range read(t, plugin, "other", 1) {
		require.Equal(t, []string{"m,topic=other value=99i 0\n"}, payloads)
	}

	// A metric that can never be sent is rejected and the others are sent.
	err := plugin.Write([]telegraf.Metric{
		newMetric(0, map[string]string{"topic": "partial"}),
		newMetric(1, map[string]string{"topic": "partial", "host": strings.Repeat("x", 256)}),
	})
	var partial *internal.PartialWriteError
	require.ErrorAs(t, err, &partial)
	require.Equal(t, []int{0}, partial.MetricsAccept)
	require.Equal(t, []int{1}, partial.MetricsReject)

	// A deleted topic fails one write, which keeps the metric, and comes back.
	ids := plugin.topics["other"]
	require.NoError(t, plugin.client.DeleteTopic(t.Context(), ids.Stream, ids.Topic))
	m := []telegraf.Metric{newMetric(1, map[string]string{"topic": "other"})}
	require.ErrorAs(t, plugin.Write(m), &partial)
	require.Empty(t, partial.MetricsAccept)
	require.Empty(t, partial.MetricsReject)
	require.NoError(t, plugin.Write(m))
}

func TestTLSAndTokenIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	plugin := newPlugin(t, startServer(t, true))
	plugin.TLSEnable = true
	require.NoError(t, plugin.Init())
	require.ErrorContains(t, plugin.Connect(), "certificate")
	plugin.InsecureSkipVerify = true
	require.NoError(t, plugin.Connect())
	token, err := plugin.client.CreatePersonalAccessToken(t.Context(), "telegraf", 0)
	require.NoError(t, err)
	require.NoError(t, plugin.Close())

	plugin.Username, plugin.Password = config.Secret{}, config.Secret{}
	plugin.Token = config.NewSecret([]byte(token.Token))
	require.NoError(t, plugin.Init())
	require.NoError(t, plugin.Connect())
	defer plugin.Close()
	require.NoError(t, plugin.Write([]telegraf.Metric{newMetric(1, nil)}))
}
