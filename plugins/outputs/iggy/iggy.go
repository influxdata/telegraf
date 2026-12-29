// Package iggy sends metrics to Apache Iggy topics.
//
//go:generate ../../../tools/readme_config_includer/generator
package iggy

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"time"

	iggcon "github.com/apache/iggy/foreign/go/contracts"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/config"
	"github.com/influxdata/telegraf/internal"
	common "github.com/influxdata/telegraf/plugins/common/iggy"
	"github.com/influxdata/telegraf/plugins/outputs"
)

//go:embed sample.conf
var sampleConfig string

// maxNameLength is the limit of Iggy for a topic name and a partition key.
const maxNameLength = 255

type Iggy struct {
	common.Config
	Topic      string          `toml:"topic"`
	TopicTag   string          `toml:"topic_tag"`
	RoutingTag string          `toml:"routing_tag"`
	Timeout    config.Duration `toml:"timeout"`
	Log        telegraf.Logger `toml:"-"`

	serializer telegraf.Serializer
	client     iggcon.Client
	topics     map[string]common.TopicIDs
}

func (*Iggy) SampleConfig() string {
	return sampleConfig
}

func (i *Iggy) SetSerializer(serializer telegraf.Serializer) {
	i.serializer = serializer
}

func (i *Iggy) Init() error {
	if err := i.Check(); err != nil {
		return err
	}
	if i.Topic == "" {
		return errors.New("topic must not be empty")
	}
	if i.Timeout <= 0 {
		return errors.New("timeout must be positive")
	}
	return nil
}

func (i *Iggy) Connect() error {
	if i.client != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(i.Timeout))
	defer cancel()
	client, err := common.Connect(ctx, &i.Config)
	if err != nil {
		return &internal.StartupError{Err: err, Retry: true}
	}
	i.client = client
	i.topics = make(map[string]common.TopicIDs)
	return nil
}

func (i *Iggy) Close() error {
	if i.client == nil {
		return nil
	}
	client := i.client
	i.client = nil
	return client.Close()
}

type target struct{ topic, key string }

type group struct {
	indexes  []int
	messages []iggcon.IggyMessage
}

// Write sends one message for each metric. The metrics of the same topic and
// partition key go together. Telegraf keeps the metrics of a failed group and
// writes them again.
func (i *Iggy) Write(metrics []telegraf.Metric) error {
	if i.client == nil {
		return internal.ErrNotConnected
	}
	var (
		result internal.PartialWriteError
		order  []target
		groups = make(map[target]*group)
		errs   []error
	)
	// Telegraf drops a rejected metric, because it can never be sent.
	reject := func(n int, err error) {
		result.MetricsReject = append(result.MetricsReject, n)
		result.MetricsRejectErrors = append(result.MetricsRejectErrors, err)
		errs = append(errs, err)
	}
	for n, m := range metrics {
		message, err := i.message(m)
		if err != nil {
			reject(n, err)
			continue
		}
		to := target{topic: i.Topic}
		if topic, found := m.GetTag(i.TopicTag); found && topic != "" {
			to.topic = topic
		}
		to.key, _ = m.GetTag(i.RoutingTag)
		if len(to.topic) > maxNameLength || len(to.key) > maxNameLength {
			reject(n, fmt.Errorf("the topic or partition key of the metric %q has more than %d bytes", m.Name(), maxNameLength))
			continue
		}
		g := groups[to]
		if g == nil {
			g = &group{}
			groups[to] = g
			order = append(order, to)
		}
		g.indexes = append(g.indexes, n)
		g.messages = append(g.messages, message)
	}
	for _, to := range order {
		g := groups[to]
		if err := i.send(to, g.messages); err != nil {
			errs = append(errs, err)
			continue
		}
		result.MetricsAccept = append(result.MetricsAccept, g.indexes...)
	}
	if len(errs) == 0 {
		return nil
	}
	result.Err = errors.Join(errs...)
	return &result
}

func (i *Iggy) message(m telegraf.Metric) (iggcon.IggyMessage, error) {
	payload, err := i.serializer.Serialize(m)
	if err != nil {
		return iggcon.IggyMessage{}, fmt.Errorf("cannot serialize the metric %q: %w", m.Name(), err)
	}
	message, err := iggcon.NewIggyMessage(payload)
	if err != nil {
		return iggcon.IggyMessage{}, fmt.Errorf("cannot make an Iggy message of %d bytes from the metric %q: %w", len(payload), m.Name(), err)
	}
	return message, nil
}

func (i *Iggy) send(to target, messages []iggcon.IggyMessage) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(i.Timeout))
	defer cancel()
	partitioning := iggcon.None()
	if to.key != "" {
		var err error
		if partitioning, err = iggcon.EntityIdString(to.key); err != nil {
			return fmt.Errorf("invalid partition key %q: %w", to.key, err)
		}
	}
	ids, known := i.topics[to.topic]
	if !known {
		var err error
		if ids, err = common.EnsureTopic(ctx, i.client, &i.Config, to.topic); err != nil {
			return err
		}
		i.topics[to.topic] = ids
	}
	_, err := i.client.SendMessages(ctx, ids.Stream, ids.Topic, partitioning, messages)
	if err = common.Settle(i.client, err); err != nil {
		if common.IsNotFound(err) {
			// The topic was deleted. The next write makes it again.
			delete(i.topics, to.topic)
		}
		return fmt.Errorf("cannot send to topic %q: %w", to.topic, err)
	}
	return nil
}

func init() {
	outputs.Add("iggy", func() telegraf.Output {
		return &Iggy{Config: common.DefaultConfig(), Timeout: config.Duration(5 * time.Second)}
	})
}
