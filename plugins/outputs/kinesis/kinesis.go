//go:generate ../../../tools/readme_config_includer/generator
package kinesis

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/kinesis"
	"github.com/aws/aws-sdk-go-v2/service/kinesis/types"
	"github.com/aws/smithy-go"
	"github.com/gofrs/uuid/v5"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/internal"
	common_aws "github.com/influxdata/telegraf/plugins/common/aws"
	"github.com/influxdata/telegraf/plugins/outputs"
)

//go:embed sample.conf
var sampleConfig string

// Limit set by AWS (https://docs.aws.amazon.com/kinesis/latest/APIReference/API_PutRecords.html)
const maxRecordsPerRequest = 500

type (
	KinesisOutput struct {
		StreamName string     `toml:"streamname"`
		Partition  *Partition `toml:"partition"`
		Debug      bool       `toml:"debug"`

		Log        telegraf.Logger `toml:"-"`
		serializer telegraf.Serializer
		svc        kinesisClient

		common_aws.CredentialConfig
	}

	Partition struct {
		Method  string `toml:"method"`
		Key     string `toml:"key"`
		Default string `toml:"default"`
	}
)

type kinesisClient interface {
	PutRecords(context.Context, *kinesis.PutRecordsInput, ...func(*kinesis.Options)) (*kinesis.PutRecordsOutput, error)
}

func (*KinesisOutput) SampleConfig() string {
	return sampleConfig
}

func (k *KinesisOutput) Connect() error {
	if k.Partition == nil {
		k.Log.Error("Deprecated partitionkey configuration in use, please consider using outputs.kinesis.partition")
	}

	// We attempt first to create a session to Kinesis using an IAMS role, if that fails it will fall through to using
	// environment variables, and then Shared Credentials.
	if k.Debug {
		k.Log.Infof("Establishing a connection to Kinesis in %s", k.Region)
	}

	cfg, err := k.CredentialConfig.Credentials()
	if err != nil {
		return err
	}

	if k.EndpointURL != "" {
		cfg.BaseEndpoint = &k.EndpointURL
	}

	svc := kinesis.NewFromConfig(cfg)

	_, err = svc.DescribeStreamSummary(context.Background(), &kinesis.DescribeStreamSummaryInput{
		StreamName: aws.String(k.StreamName),
	})
	k.svc = svc
	return err
}

func (*KinesisOutput) Close() error {
	return nil
}

func (k *KinesisOutput) SetSerializer(serializer telegraf.Serializer) {
	k.serializer = serializer
}

// writeKinesis sends the records in one request and returns a result for each of
// them in the same order.
func (k *KinesisOutput) writeKinesis(r []types.PutRecordsRequestEntry) ([]types.PutRecordsResultEntry, error) {
	start := time.Now()
	payload := &kinesis.PutRecordsInput{
		Records:    r,
		StreamName: aws.String(k.StreamName),
	}

	resp, err := k.svc.PutRecords(context.Background(), payload)
	if err != nil {
		return nil, fmt.Errorf("unable to write to Kinesis: %w", err)
	}
	k.Log.Debugf("Wrote a %d point batch to Kinesis in %+v.", len(r), time.Since(start))

	if k.Debug {
		k.Log.Infof("Wrote: '%+v'", resp)
	}

	return resp.Records, nil
}

// isInvalidRequest reports whether resending the same records cannot succeed.
func isInvalidRequest(err error) bool {
	apiErr, ok := errors.AsType[smithy.APIError](err)
	return ok && (apiErr.ErrorCode() == "InvalidArgumentException" || apiErr.ErrorCode() == "ValidationException")
}

func (k *KinesisOutput) getPartitionKey(metric telegraf.Metric) string {
	switch k.Partition.Method {
	case "static":
		return k.Partition.Key
	case "random":
		u, err := uuid.NewV4()
		if err != nil {
			return k.Partition.Default
		}
		return u.String()
	case "measurement":
		return metric.Name()
	case "tag":
		if t, ok := metric.GetTag(k.Partition.Key); ok {
			return t
		} else if len(k.Partition.Default) > 0 {
			return k.Partition.Default
		}
		// Default partition name if default is not set
		return "telegraf"
	default:
		k.Log.Errorf("You have configured a Partition method of %q which is not supported", k.Partition.Method)
		return ""
	}
}

func (k *KinesisOutput) Write(metrics []telegraf.Metric) error {
	var writeErr internal.PartialWriteError

	records := make([]types.PutRecordsRequestEntry, 0, len(metrics))
	indices := make([]int, 0, len(metrics))
	for i, metric := range metrics {
		values, err := k.serializer.Serialize(metric)
		if err != nil {
			k.Log.Debugf("Could not serialize metric: %v", err)
			writeErr.Err = internal.ErrSerialization
			writeErr.MetricsReject = append(writeErr.MetricsReject, i)
			writeErr.MetricsRejectErrors = append(writeErr.MetricsRejectErrors, err)
			continue
		}

		records = append(records, types.PutRecordsRequestEntry{
			Data:         values,
			PartitionKey: aws.String(k.getPartitionKey(metric)),
		})
		indices = append(indices, i)
	}

	for start := 0; start < len(records); start += maxRecordsPerRequest {
		end := min(start+maxRecordsPerRequest, len(records))
		batch := indices[start:end]

		results, err := k.writeKinesis(records[start:end])
		if err != nil {
			if !isInvalidRequest(err) {
				// Keep this and all following requests for the next flush
				writeErr.Err = errors.Join(writeErr.Err, err)
				break
			}
			writeErr.Err = errors.Join(writeErr.Err, fmt.Errorf("dropping %d metric(s) of invalid request: %w", len(batch), err))
			for _, index := range batch {
				writeErr.MetricsReject = append(writeErr.MetricsReject, index)
				writeErr.MetricsRejectErrors = append(writeErr.MetricsRejectErrors, err)
			}
			continue
		}

		var failed int
		var reason string
		for i, result := range results {
			if result.ErrorCode != nil {
				// Indices absent from both lists stay buffered for the next flush
				failed++
				reason = *result.ErrorCode + ": " + aws.ToString(result.ErrorMessage)
				continue
			}
			writeErr.MetricsAccept = append(writeErr.MetricsAccept, batch[i])
		}
		if failed > 0 {
			err := fmt.Errorf("unable to write %d of %d record(s) to Kinesis, last error: %s", failed, len(batch), reason)
			writeErr.Err = errors.Join(writeErr.Err, err)
		}
	}

	if writeErr.Err != nil {
		return &writeErr
	}
	return nil
}

func init() {
	outputs.Add("kinesis", func() telegraf.Output {
		return &KinesisOutput{}
	})
}
