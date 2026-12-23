//go:generate ../../../tools/readme_config_includer/generator
package opentelemetry

import (
	"context"
	_ "embed"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/influxdata/influxdb-observability/common"
	"github.com/influxdata/influxdb-observability/influx2otel"
	"go.opentelemetry.io/collector/pdata/pmetric/pmetricotlp"
	_ "google.golang.org/grpc/encoding/gzip" // Blank import to allow gzip encoding
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/resolver"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/config"
	"github.com/influxdata/telegraf/internal"
	"github.com/influxdata/telegraf/plugins/common/proxy"
	"github.com/influxdata/telegraf/plugins/common/tls"
	"github.com/influxdata/telegraf/plugins/outputs"
	"github.com/influxdata/telegraf/plugins/serializers/prometheus"
)

var userAgent = internal.ProductToken()

//go:embed sample.conf
var sampleConfig string

type OpenTelemetry struct {
	ServiceAddress string `toml:"service_address"`
	EncodingType   string `toml:"encoding_type"`

	tls.ClientConfig
	Timeout       config.Duration        `toml:"timeout"`
	Compression   string                 `toml:"compression"`
	Token         config.Secret          `toml:"token"`
	Headers       map[string]string      `toml:"headers"`
	Attributes    map[string]string      `toml:"attributes"`
	Coralogix     *CoralogixConfig       `toml:"coralogix"`
	MetricsExpiry config.Duration        `toml:"metrics_expiry"`
	TypeMappings  prometheus.MetricTypes `toml:"metric_types"`
	proxy.HTTPProxy
	proxy.TCPProxy
	Log telegraf.Logger `toml:"-"`

	metricsConverter *influx2otel.LineProtocolToOtelMetrics
	otlpMetricClient otlpMetricClient
}

type clientConfig struct {
	ServiceAddress  string
	TLSConfig       *tls.ClientConfig
	Compression     string
	CoralogixConfig *CoralogixConfig
	HTTPProxy       *proxy.HTTPProxy  // only for HTTP client
	TCPProxy        *proxy.TCPProxy   // only for gRPC client
	Encoding        string            // only for HTTP client
	Token           *config.Secret    // only for HTTP client, gRPC client uses metadata
	Headers         map[string]string // only for HTTP client, gRPC client uses metadata
}

type otlpMetricClient interface {
	Connect(cfg *clientConfig) error
	Export(ctx context.Context, request pmetricotlp.ExportRequest) (pmetricotlp.ExportResponse, error)
	Close() error
}

type CoralogixConfig struct {
	AppName    string `toml:"application"`
	SubSystem  string `toml:"subsystem"`
	PrivateKey string `toml:"private_key"`
}

func (*OpenTelemetry) SampleConfig() string {
	return sampleConfig
}

func (o *OpenTelemetry) Init() error {
	return o.TypeMappings.Init()
}

func (o *OpenTelemetry) Connect() error {
	logger := &otelLogger{o.Log}
	if o.ServiceAddress == "" {
		o.ServiceAddress = defaultServiceAddress
	}
	switch o.EncodingType {
	case "":
		o.EncodingType = "protobuf"
	case "protobuf", "json":
		// Do nothing, those are valid
	default:
		return fmt.Errorf("invalid encoding %q", o.EncodingType)
	}
	if o.Timeout <= 0 {
		o.Timeout = defaultTimeout
	}
	if o.Compression == "" {
		o.Compression = defaultCompression
	}
	if o.Coralogix != nil {
		if o.Headers == nil {
			o.Headers = make(map[string]string)
		}
		o.Headers["ApplicationName"] = o.Coralogix.AppName
		o.Headers["ApiName"] = o.Coralogix.SubSystem
		o.Headers["Authorization"] = "Bearer " + o.Coralogix.PrivateKey
	}

	metricsConverter, err := influx2otel.NewLineProtocolToOtelMetrics(logger)
	if err != nil {
		return err
	}
	o.metricsConverter = metricsConverter

	// An address without a scheme is a gRPC host:port
	address := o.ServiceAddress
	if !strings.Contains(address, "://") {
		address = "grpc://" + address
	}
	u, err := url.Parse(address)
	if err != nil {
		return fmt.Errorf("parsing service address failed: %w", err)
	}
	switch u.Scheme {
	case "grpc":
		o.otlpMetricClient = &gRPCClient{}
		address = u.Host
	case "http", "https":
		o.otlpMetricClient = &httpClient{}
	default:
		// Keep gRPC resolver targets such as dns:/// or unix:// working
		if resolver.Get(u.Scheme) == nil {
			return fmt.Errorf("invalid scheme %q in service address", u.Scheme)
		}
		o.otlpMetricClient = &gRPCClient{}
	}
	clientCfg := &clientConfig{
		ServiceAddress:  address,
		TLSConfig:       &o.ClientConfig,
		Compression:     o.Compression,
		CoralogixConfig: o.Coralogix,
		HTTPProxy:       &o.HTTPProxy,
		TCPProxy:        &o.TCPProxy,
		Encoding:        o.EncodingType,
		Token:           &o.Token,
		Headers:         o.Headers,
	}
	err = o.otlpMetricClient.Connect(clientCfg)
	if err != nil {
		return err
	}

	return nil
}

func (o *OpenTelemetry) Close() error {
	return o.otlpMetricClient.Close()
}

func (o *OpenTelemetry) Write(metrics []telegraf.Metric) error {
	metricBatch := make(map[int64][]telegraf.Metric)
	indexBatch := make(map[int64][]int)
	timestamps := make([]int64, 0, len(metrics))
	expiry := time.Now().Add(-time.Duration(o.MetricsExpiry))

	writeErr := &internal.PartialWriteError{
		MetricsAccept: make([]int, 0, len(metrics)),
	}

	for i, m := range metrics {
		// Skip metrics that are past the expiry
		timestamp := m.Time().UnixNano()
		if o.MetricsExpiry > 0 && m.Time().Before(expiry) {
			o.Log.Tracef("Metric outside acceptable time window: %v", m)
			writeErr.MetricsReject = append(writeErr.MetricsReject, i)
		} else {
			indexBatch[timestamp] = append(indexBatch[timestamp], i)
			if existingSlice, ok := metricBatch[timestamp]; ok {
				metricBatch[timestamp] = append(existingSlice, m)
			} else {
				metricBatch[timestamp] = []telegraf.Metric{m}
				timestamps = append(timestamps, timestamp)
			}
		}
	}

	// sort the timestamps we collected
	slices.Sort(timestamps)

	o.Log.Debugf("Received %d metrics and split into %d groups by timestamp", len(metrics), len(metricBatch))
	for _, timestamp := range timestamps {
		if err := o.sendBatch(metricBatch[timestamp]); err != nil {
			if len(writeErr.MetricsReject) > 0 || len(writeErr.MetricsAccept) > 0 {
				writeErr.Err = err
				return writeErr
			}
			return err
		}
		writeErr.MetricsAccept = append(writeErr.MetricsAccept, indexBatch[timestamp]...)
	}

	if len(writeErr.MetricsReject) > 0 {
		writeErr.Err = fmt.Errorf("dropped %d metrics older than %s", len(writeErr.MetricsReject), time.Duration(o.MetricsExpiry))
		return writeErr
	}

	return nil
}

func (o *OpenTelemetry) sendBatch(metrics []telegraf.Metric) error {
	batch := o.metricsConverter.NewBatch()
	for _, metric := range metrics {
		// Keep structured metrics intact even if a wildcard matches their name.
		metricType := metric.Type()
		switch metricType {
		case telegraf.Untyped, telegraf.Gauge, telegraf.Counter:
			metricType = o.TypeMappings.DetermineType(metric.Name(), metric)
		}

		var vType common.InfluxMetricValueType
		switch metricType {
		case telegraf.Gauge:
			vType = common.InfluxMetricValueTypeGauge
		case telegraf.Untyped:
			vType = common.InfluxMetricValueTypeUntyped
		case telegraf.Counter:
			vType = common.InfluxMetricValueTypeSum
		case telegraf.Histogram:
			vType = common.InfluxMetricValueTypeHistogram
		case telegraf.Summary:
			vType = common.InfluxMetricValueTypeSummary
		default:
			o.Log.Warnf("Unrecognized metric type %v", metric.Type())
			continue
		}
		tags, fields := metric.Tags(), metric.Fields()
		if metricType != metric.Type() && metric.Name() != common.MeasurementPrometheus && tags["metric_type"] != "timing" {
			fields = remapScalarField(fields, metricType)
		}
		err := batch.AddPoint(metric.Name(), tags, fields, metric.Time(), vType)
		if err != nil {
			o.Log.Warnf("Failed to add point: %v", err)
			continue
		}
	}

	md := pmetricotlp.NewExportRequestFromMetrics(batch.GetMetrics())
	if md.Metrics().ResourceMetrics().Len() == 0 {
		return nil
	}

	if len(o.Attributes) > 0 {
		for i := 0; i < md.Metrics().ResourceMetrics().Len(); i++ {
			for k, v := range o.Attributes {
				md.Metrics().ResourceMetrics().At(i).Resource().Attributes().PutStr(k, v)
			}
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(o.Timeout))
	defer cancel()

	headers := maps.Clone(o.Headers)
	if !o.Token.Empty() {
		token, err := o.Token.Get()
		if err != nil {
			return fmt.Errorf("getting token secret failed: %w", err)
		}
		if headers == nil {
			headers = make(map[string]string, 1)
		}
		headers["authorization"] = "Bearer " + token.String()
		token.Destroy()
	}
	if len(headers) > 0 {
		ctx = metadata.NewOutgoingContext(ctx, metadata.New(headers))
	}
	_, err := o.otlpMetricClient.Export(ctx, md)
	return err
}

// A Prometheus v1 scalar uses a type-specific field key. Leaving the old
// key in place would append it to the exported metric name as a suffix.
func remapScalarField(fields map[string]any, target telegraf.ValueType) map[string]any {
	start, hasStart := fields[common.AttributeStartTimeStatsd]
	if len(fields) != 1 && !(len(fields) == 2 && hasStart) {
		return fields
	}

	from, to := common.MetricGaugeFieldKey, common.MetricCounterFieldKey
	if target == telegraf.Gauge {
		from, to = to, from
	}
	value, ok := fields[from]
	if !ok {
		return fields
	}

	mapped := map[string]any{to: value}
	if hasStart {
		mapped[common.AttributeStartTimeStatsd] = start
	}
	return mapped
}

const (
	defaultServiceAddress = "localhost:4317"
	defaultTimeout        = config.Duration(5 * time.Second)
	defaultCompression    = "gzip"
)

func init() {
	outputs.Add("opentelemetry", func() telegraf.Output {
		return &OpenTelemetry{
			ServiceAddress: defaultServiceAddress,
			Timeout:        defaultTimeout,
			Compression:    defaultCompression,
		}
	})
}
