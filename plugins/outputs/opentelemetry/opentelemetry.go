//go:generate ../../../tools/readme_config_includer/generator
package opentelemetry

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/influxdata/influxdb-observability/common"
	"github.com/influxdata/influxdb-observability/influx2otel"
	"go.opentelemetry.io/collector/pdata/pmetric/pmetricotlp"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
	_ "google.golang.org/grpc/encoding/gzip" // Blank import to allow gzip encoding
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/resolver"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/config"
	"github.com/influxdata/telegraf/internal"
	"github.com/influxdata/telegraf/plugins/common/proxy"
	"github.com/influxdata/telegraf/plugins/common/tls"
	"github.com/influxdata/telegraf/plugins/outputs"
)

var userAgent = internal.ProductToken()

//go:embed sample.conf
var sampleConfig string

type OpenTelemetry struct {
	ServiceAddress string `toml:"service_address"`
	EncodingType   string `toml:"encoding_type"`

	tls.ClientConfig
	Timeout       config.Duration   `toml:"timeout"`
	Compression   string            `toml:"compression"`
	Token         config.Secret     `toml:"token"`
	Headers       map[string]string `toml:"headers"`
	Attributes    map[string]string `toml:"attributes"`
	Coralogix     *CoralogixConfig  `toml:"coralogix"`
	MetricsExpiry config.Duration   `toml:"metrics_expiry"`
	proxy.HTTPProxy
	proxy.TCPProxy
	Log telegraf.Logger `toml:"-"`

	metricsConverter *influx2otel.LineProtocolToOtelMetrics
	otlpClient       otlpClient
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

type otlpClient interface {
	Connect(cfg *clientConfig) error
	ExportMetrics(ctx context.Context, request pmetricotlp.ExportRequest) (pmetricotlp.ExportResponse, error)
	ExportTraces(ctx context.Context, request ptraceotlp.ExportRequest) (ptraceotlp.ExportResponse, error)
	Close() error
}

type batchWriteResult struct {
	accept       []int
	reject       []int
	rejectErrors []error
	err          error
}

type CoralogixConfig struct {
	AppName    string `toml:"application"`
	SubSystem  string `toml:"subsystem"`
	PrivateKey string `toml:"private_key"`
}

func (*OpenTelemetry) SampleConfig() string {
	return sampleConfig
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
		o.otlpClient = &gRPCClient{}
		address = u.Host
	case "http", "https":
		o.otlpClient = &httpClient{}
	default:
		// Keep gRPC resolver targets such as dns:/// or unix:// working
		if resolver.Get(u.Scheme) == nil {
			return fmt.Errorf("invalid scheme %q in service address", u.Scheme)
		}
		o.otlpClient = &gRPCClient{}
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
	err = o.otlpClient.Connect(clientCfg)
	if err != nil {
		return err
	}

	return nil
}

func (o *OpenTelemetry) Close() error {
	return o.otlpClient.Close()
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
		result := o.sendBatch(metricBatch[timestamp])
		indices := indexBatch[timestamp]
		for _, i := range result.accept {
			writeErr.MetricsAccept = append(writeErr.MetricsAccept, indices[i])
		}
		for i, rejected := range result.reject {
			writeErr.MetricsReject = append(writeErr.MetricsReject, indices[rejected])
			writeErr.MetricsRejectErrors = append(writeErr.MetricsRejectErrors, result.rejectErrors[i])
		}
		if result.err != nil {
			writeErr.Err = result.err
			if len(writeErr.MetricsReject) > 0 || len(writeErr.MetricsAccept) > 0 {
				return writeErr
			}
			return result.err
		}
	}

	if len(writeErr.MetricsReject) > 0 {
		writeErr.Err = fmt.Errorf("dropped %d metrics older than %s", len(writeErr.MetricsReject), time.Duration(o.MetricsExpiry))
		return writeErr
	}

	return nil
}

func (o *OpenTelemetry) sendBatch(metrics []telegraf.Metric) batchWriteResult {
	result := batchWriteResult{accept: make([]int, 0, len(metrics))}
	batch := o.metricsConverter.NewBatch()
	td := ptrace.NewTraces()
	metricIndices := make([]int, 0, len(metrics))
	spanIndices := make([]int, 0, len(metrics))
	reject := func(index int, err error) {
		result.reject = append(result.reject, index)
		result.rejectErrors = append(result.rejectErrors, err)
		result.err = errors.Join(result.err, err)
	}

	for i, metric := range metrics {
		if isFlattenedSpan(metric) {
			resource, span, err := spanFromMetric(metric)
			if err != nil {
				// Reject only the malformed point. Other spans and ordinary
				// metrics must not be retried indefinitely behind it.
				reject(i, err)
				o.Log.Warnf("Failed to add span point: %v", err)
				continue
			}
			resourceSpans := td.ResourceSpans().AppendEmpty()
			resource.CopyTo(resourceSpans.Resource())
			span.CopyTo(resourceSpans.ScopeSpans().AppendEmpty().Spans().AppendEmpty())
			spanIndices = append(spanIndices, i)
			continue
		}
		var vType common.InfluxMetricValueType
		switch metric.Type() {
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
			err := fmt.Errorf("unrecognized metric type %v", metric.Type())
			reject(i, err)
			o.Log.Warn(err)
			continue
		}
		err := batch.AddPoint(metric.Name(), metric.Tags(), metric.Fields(), metric.Time(), vType)
		if err != nil {
			reject(i, err)
			o.Log.Warnf("Failed to add point: %v", err)
			continue
		}
		metricIndices = append(metricIndices, i)
	}

	md := pmetricotlp.NewExportRequestFromMetrics(batch.GetMetrics())
	if len(o.Attributes) > 0 {
		for i := 0; i < md.Metrics().ResourceMetrics().Len(); i++ {
			for k, v := range o.Attributes {
				md.Metrics().ResourceMetrics().At(i).Resource().Attributes().PutStr(k, v)
			}
		}
	}
	for i := 0; i < td.ResourceSpans().Len(); i++ {
		for k, v := range o.Attributes {
			td.ResourceSpans().At(i).Resource().Attributes().PutStr(k, v)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(o.Timeout))
	defer cancel()

	headers := maps.Clone(o.Headers)
	if !o.Token.Empty() {
		token, err := o.Token.Get()
		if err != nil {
			result.err = errors.Join(result.err, fmt.Errorf("getting token secret failed: %w", err))
			return result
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

	if md.Metrics().ResourceMetrics().Len() > 0 {
		if _, err := o.otlpClient.ExportMetrics(ctx, md); err != nil {
			result.err = errors.Join(result.err, err)
		} else {
			// A trace error must not cause these already-exported metrics to
			// be buffered and delivered a second time.
			result.accept = append(result.accept, metricIndices...)
		}
	}
	if td.SpanCount() > 0 {
		traceCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Duration(o.Timeout))
		_, err := o.otlpClient.ExportTraces(traceCtx, ptraceotlp.NewExportRequestFromTraces(td))
		cancel()
		if err != nil {
			result.err = errors.Join(result.err, err)
		} else {
			// Conversely, a metric error does not invalidate delivered spans.
			result.accept = append(result.accept, spanIndices...)
		}
	}
	slices.Sort(result.accept)
	return result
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
