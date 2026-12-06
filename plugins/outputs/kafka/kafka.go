//go:generate ../../../tools/readme_config_includer/generator
package kafka

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"slices"
	"strings"
	"text/template"
	"time"

	"github.com/IBM/sarama"
	"github.com/gofrs/uuid/v5"
	"golang.org/x/net/proxy"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/config"
	"github.com/influxdata/telegraf/internal"
	"github.com/influxdata/telegraf/plugins/common/kafka"
	common_proxy "github.com/influxdata/telegraf/plugins/common/proxy"
	"github.com/influxdata/telegraf/plugins/outputs"
)

//go:embed sample.conf
var sampleConfig string

var zeroTime = time.Unix(0, 0)

type Kafka struct {
	Brokers           []string          `toml:"brokers"`
	LocalAddress      string            `toml:"local_address"`
	Topic             string            `toml:"topic"`
	TopicTag          string            `toml:"topic_tag"`
	ExcludeTopicTag   bool              `toml:"exclude_topic_tag"`
	TopicSuffix       TopicSuffix       `toml:"topic_suffix"`
	RoutingTag        string            `toml:"routing_tag"`
	RoutingKey        string            `toml:"routing_key"`
	ProducerTimestamp string            `toml:"producer_timestamp"`
	MetricNameHeader  string            `toml:"metric_name_header" deprecated:"1.39.0;1.45.0;please use 'headers' instead"`
	Headers           map[string]string `toml:"headers"`
	DeliveryTimeout   config.Duration   `toml:"delivery_timeout"`
	Log               telegraf.Logger   `toml:"-"`
	common_proxy.Socks5ProxyConfig
	kafka.WriteConfig

	saramaConfig *sarama.Config
	producerFunc func(addrs []string, config *sarama.Config) (sarama.SyncProducer, error)
	producer     sarama.SyncProducerContext
	headerTmpl   map[string]*template.Template

	serializer telegraf.Serializer
}

type TopicSuffix struct {
	Method    string   `toml:"method"`
	Keys      []string `toml:"keys"`
	Separator string   `toml:"separator"`
}

func (*Kafka) SampleConfig() string {
	return sampleConfig
}

func (k *Kafka) SetSerializer(serializer telegraf.Serializer) {
	k.serializer = serializer
}

func (k *Kafka) Init() error {
	kafka.SetLogger(k.Log.Level())

	// Validate the topic-suffix method
	switch k.TopicSuffix.Method {
	case "", "measurement", "tags":
		// Do nothing, those are valid
	default:
		return fmt.Errorf("unknown topic suffix method provided: %s", k.TopicSuffix.Method)
	}

	// Legacy support for metric_name_header
	if k.MetricNameHeader != "" {
		if k.Headers == nil {
			k.Headers = make(map[string]string, 1)
		}
		k.Headers[k.MetricNameHeader] = "{{ .Name }}"
	}

	// Create new configuration
	cfg := sarama.NewConfig()
	if err := k.SetConfig(cfg, k.Log); err != nil {
		return err
	}

	if k.LocalAddress != "" && k.Socks5ProxyEnabled {
		return errors.New("local_address cannot be used with socks5_enabled")
	}

	if k.Socks5ProxyEnabled {
		cfg.Net.Proxy.Enable = true

		dialer, err := k.Socks5ProxyConfig.GetDialer(proxy.Direct)
		if err != nil {
			return fmt.Errorf("connecting to proxy server failed: %w", err)
		}
		cfg.Net.Proxy.Dialer = dialer
	}
	k.saramaConfig = cfg

	if k.DeliveryTimeout < 0 {
		return errors.New("delivery_timeout must not be negative")
	}

	switch k.ProducerTimestamp {
	case "":
		k.ProducerTimestamp = "metric"
	case "metric", "now":
	default:
		return fmt.Errorf("unknown producer_timestamp option: %s", k.ProducerTimestamp)
	}

	// Setup header templates
	k.headerTmpl = make(map[string]*template.Template, len(k.Headers))
	for name, expr := range k.Headers {
		tmpl, err := template.New(name).Parse(expr)
		if err != nil {
			return fmt.Errorf("creating template for header %q failed: %w", name, err)
		}
		k.headerTmpl[name] = tmpl
	}

	return nil
}

func (k *Kafka) Connect() error {
	if k.LocalAddress != "" {
		localAddr, err := internal.ResolveLocalTCPAddress(k.LocalAddress)
		if err != nil {
			return &internal.StartupError{Err: err, Retry: true}
		}
		k.saramaConfig.Net.LocalAddr = localAddr
	}

	if err := k.createProducer(); err != nil {
		return &internal.StartupError{Err: err, Retry: true}
	}
	return nil
}

func (k *Kafka) Close() error {
	if k.producer == nil {
		return nil
	}
	return k.producer.Close()
}

func (k *Kafka) Write(metrics []telegraf.Metric) error {
	var writeErr internal.PartialWriteError
	msgs := make([]*sarama.ProducerMessage, 0, len(metrics))
	for i, metric := range metrics {
		metric, topic := k.getTopicName(metric)

		buf, err := k.serializer.Serialize(metric)
		var encodedKey []byte
		if s, ok := k.serializer.(telegraf.KeySerializer); ok && err == nil {
			encodedKey, err = s.SerializeKey(metric)
			if err != nil {
				err = fmt.Errorf("serializing message key failed: %w", err)
			}
		}
		if err != nil {
			k.Log.Debugf("Could not serialize metric: %v", err)
			// Reject only this metric, including when sending the remaining
			// messages fails, so it cannot keep re-entering the buffer.
			writeErr.Err = internal.ErrSerialization
			writeErr.MetricsReject = append(writeErr.MetricsReject, i)
			writeErr.MetricsRejectErrors = append(writeErr.MetricsRejectErrors, err)
			continue
		}

		// PartialWriteError uses batch indices, not positions in msgs: a
		// serialization failure can leave gaps between submitted messages.
		m := &sarama.ProducerMessage{
			Topic:    topic,
			Value:    sarama.ByteEncoder(buf),
			Headers:  make([]sarama.RecordHeader, 0, len(k.headerTmpl)),
			Metadata: i,
		}

		// Set the message headers
		var headerValue bytes.Buffer
		for name, tmpl := range k.headerTmpl {
			headerValue.Reset()
			if err := tmpl.Execute(&headerValue, metric); err != nil {
				k.Log.Errorf("adding header %q failed: %v", name, err)
				continue
			}
			m.Headers = append(m.Headers, sarama.RecordHeader{
				Key:   []byte(name),
				Value: slices.Clone(headerValue.Bytes()),
			})
		}

		// Negative timestamps are not allowed by the Kafka protocol.
		if k.ProducerTimestamp == "metric" && !metric.Time().Before(zeroTime) {
			m.Timestamp = metric.Time()
		}

		// Add the routing key if configured
		if encodedKey != nil {
			m.Key = sarama.ByteEncoder(encodedKey)
		} else {
			key, err := k.routingKey(metric)
			if err != nil {
				return fmt.Errorf("could not generate routing key: %w", err)
			}
			if key != "" {
				m.Key = sarama.StringEncoder(key)
			}
		}

		msgs = append(msgs, m)
	}

	if len(msgs) == 0 {
		if writeErr.Err != nil {
			return &writeErr
		}
		return nil
	}

	if k.producer == nil {
		if err := k.createProducer(); err != nil {
			return fmt.Errorf("creating producer failed: %w", err)
		}
	}

	ctx := context.Background()
	if k.DeliveryTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(k.DeliveryTimeout))
		defer cancel()
	}

	err := k.producer.SendMessagesContext(ctx, msgs)
	if err == nil && writeErr.Err == nil {
		return nil
	}

	// Messages without a result stay buffered and go out on a new producer
	if errors.Is(err, context.DeadlineExceeded) {
		k.Log.Errorf("Delivery timed out after %s, replacing producer", time.Duration(k.DeliveryTimeout))
		k.abandonProducer()
	}

	// Sarama reports only failed messages. Acknowledge the others so that
	// one unavailable topic does not cause successful deliveries to be retried.
	var failures map[*sarama.ProducerMessage]error
	if err != nil {
		writeErr.Err = err
		var errs sarama.ProducerErrors
		if !errors.As(err, &errs) || len(errs) == 0 {
			// Without per-message results no delivery can be acknowledged.
			return &writeErr
		}
		writeErr.Err = errs[0]
		failures = make(map[*sarama.ProducerMessage]error, len(errs))
		for _, failure := range errs {
			failures[failure.Msg] = failure.Err
		}
	}

	for _, msg := range msgs {
		index := msg.Metadata.(int)
		failure, failed := failures[msg]
		if !failed {
			writeErr.MetricsAccept = append(writeErr.MetricsAccept, index)
			continue
		}
		var configErr sarama.ConfigurationError
		switch {
		case errors.As(failure, &configErr):
			// Per-message configuration errors are permanent: Sarama rejects
			// oversized messages and headers unsupported by the broker version.
			k.Log.Errorf("Invalid message configuration: %v; dropping metric", configErr)
		case errors.Is(failure, sarama.ErrMessageSizeTooLarge):
			k.Log.Error("Message too large, consider increasing `max_message_bytes`; dropping metric")
		case errors.Is(failure, sarama.ErrInvalidTimestamp):
			k.Log.Error("Message timestamp out of range, check broker `message.timestamp.difference.max.ms`; dropping metric")
		default:
			// Indices absent from both lists stay buffered for the next flush.
			continue
		}
		writeErr.MetricsReject = append(writeErr.MetricsReject, index)
		writeErr.MetricsRejectErrors = append(writeErr.MetricsRejectErrors, failure)
	}
	return &writeErr
}

func (k *Kafka) createProducer() error {
	producer, err := k.producerFunc(k.Brokers, k.saramaConfig)
	if err != nil {
		return err
	}
	p, ok := producer.(sarama.SyncProducerContext)
	if !ok {
		return errors.Join(errors.New("producer doesn't support delivery timeouts"), producer.Close())
	}
	k.producer = p
	return nil
}

// abandonProducer drops a producer with a stuck delivery so the next write
// creates a new one. Close waits for the stuck delivery, which might never
// finish, so it runs in the background
func (k *Kafka) abandonProducer() {
	producer := k.producer
	k.producer = nil
	go func() {
		if err := producer.Close(); err != nil {
			k.Log.Errorf("Closing abandoned producer failed: %v", err)
		}
	}()
}

func (k *Kafka) getTopicName(metric telegraf.Metric) (telegraf.Metric, string) {
	topic := k.Topic
	if k.TopicTag != "" {
		if t, ok := metric.GetTag(k.TopicTag); ok {
			topic = t

			// If excluding the topic tag, a copy is required to avoid modifying
			// the metric buffer.
			if k.ExcludeTopicTag {
				metric = metric.Copy()
				metric.Accept()
				metric.RemoveTag(k.TopicTag)
			}
		}
	}

	var topicName string
	switch k.TopicSuffix.Method {
	case "measurement":
		topicName = topic + k.TopicSuffix.Separator + metric.Name()
	case "tags":
		topicNameComponents := []string{topic}
		for _, tag := range k.TopicSuffix.Keys {
			tagValue := metric.Tags()[tag]
			if tagValue != "" {
				topicNameComponents = append(topicNameComponents, tagValue)
			}
		}
		topicName = strings.Join(topicNameComponents, k.TopicSuffix.Separator)
	default:
		topicName = topic
	}
	return metric, topicName
}

func (k *Kafka) routingKey(metric telegraf.Metric) (string, error) {
	if k.RoutingTag != "" {
		key, ok := metric.GetTag(k.RoutingTag)
		if ok {
			return key, nil
		}
	}

	if k.RoutingKey == "random" {
		u, err := uuid.NewV4()
		if err != nil {
			return "", err
		}
		return u.String(), nil
	}

	return k.RoutingKey, nil
}

func init() {
	outputs.Add("kafka", func() telegraf.Output {
		return &Kafka{
			MaxRetry:        3,
			RequiredAcks:    -1,
			NetDialTimeout:  config.Duration(30 * time.Second),
			NetReadTimeout:  config.Duration(30 * time.Second),
			NetWriteTimeout: config.Duration(30 * time.Second),
			ProducerTimeout: config.Duration(10 * time.Second),
			DeliveryTimeout: config.Duration(5 * time.Minute),
			producerFunc:    sarama.NewSyncProducer,
		}
	})
}
