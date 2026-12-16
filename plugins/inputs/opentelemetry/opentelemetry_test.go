package opentelemetry

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/influxdata/influxdb-observability/otel2influx"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"go.opentelemetry.io/collector/pdata/pmetric/pmetricotlp"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	otlplogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	otlpmetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	otlpprofiles "go.opentelemetry.io/proto/otlp/collector/profiles/v1development"
	otlptrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	common "go.opentelemetry.io/proto/otlp/common/v1"
	metrics "go.opentelemetry.io/proto/otlp/metrics/v1"
	profiles "go.opentelemetry.io/proto/otlp/profiles/v1development"
	resource "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/genproto/googleapis/rpc/status"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/peer"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/config"
	"github.com/influxdata/telegraf/metric"
	"github.com/influxdata/telegraf/plugins/inputs"
	"github.com/influxdata/telegraf/plugins/parsers/influx"
	"github.com/influxdata/telegraf/testutil"
)

func TestOpenTelemetry(t *testing.T) {
	// Setup and start the plugin
	plugin := &OpenTelemetry{
		MetricsSchema: "prometheus-v1",
	}
	require.NoError(t, plugin.Init())

	var acc testutil.Accumulator
	require.NoError(t, plugin.Start(&acc))
	defer plugin.Stop()

	// Setup the OpenTelemetry exporter
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	exporter, err := otlpmetricgrpc.New(ctx,
		otlpmetricgrpc.WithInsecure(),
		otlpmetricgrpc.WithDialOption(
			grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
				return net.Dial("tcp", plugin.listener.Addr().String())
			})),
	)
	require.NoError(t, err)
	defer exporter.Shutdown(ctx) //nolint:errcheck // We cannot do anything if the shutdown fails

	// Setup the metric to send
	reader := sdkmetric.NewManualReader()
	defer reader.Shutdown(ctx) //nolint:errcheck // We cannot do anything if the shutdown fails

	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	meter := provider.Meter("library-name")
	counter, err := meter.Int64Counter("measurement-counter")
	require.NoError(t, err)
	counter.Add(ctx, 7)

	// Write the OpenTelemetry metrics
	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(ctx, &rm))
	require.NoError(t, exporter.Export(ctx, &rm))

	// Shutdown
	require.NoError(t, reader.Shutdown(ctx))
	require.NoError(t, exporter.Shutdown(ctx))
	plugin.Stop()

	// Check
	require.Empty(t, acc.Errors)

	var exesuffix string
	if runtime.GOOS == "windows" {
		exesuffix = ".exe"
	}
	expected := []telegraf.Metric{
		metric.New(
			"measurement-counter",
			map[string]string{
				"otel.library.name":      "library-name",
				"service.name":           "unknown_service:opentelemetry.test" + exesuffix,
				"telemetry.sdk.language": "go",
				"telemetry.sdk.name":     "opentelemetry",
				"telemetry.sdk.version":  "1.27.0",
			},
			map[string]any{
				"counter": 7,
			},
			time.Unix(0, 0),
			telegraf.Counter,
		),
	}
	options := []cmp.Option{
		testutil.IgnoreTime(),
		testutil.IgnoreFields("start_time_unix_nano"),
		testutil.IgnoreTags("telemetry.sdk.version"),
	}
	testutil.RequireMetricsEqual(t, expected, acc.GetTelegrafMetrics(), options...)
}

func TestCasesGRPC(t *testing.T) {
	// Get all directories in testdata
	folders, err := os.ReadDir("testcases")
	require.NoError(t, err)

	// Register the plugin
	inputs.Add("opentelemetry", func() telegraf.Input {
		return &OpenTelemetry{
			SpanDimensions:      otel2influx.DefaultOtelTracesToLineProtocolConfig().SpanDimensions,
			LogRecordDimensions: otel2influx.DefaultOtelLogsToLineProtocolConfig().LogRecordDimensions,
			Timeout:             config.Duration(5 * time.Second),
			ProfileDimensions:   []string{"host.name"},
		}
	})

	// Prepare the influx parser for expectations
	parser := &influx.Parser{}
	require.NoError(t, parser.Init())

	for _, f := range folders {
		// Only handle folders
		if !f.IsDir() {
			continue
		}
		testcasePath := filepath.Join("testcases", f.Name())
		configFilename := filepath.Join(testcasePath, "telegraf.conf")
		inputFiles := filepath.Join(testcasePath, "*.json")
		expectedFilename := filepath.Join(testcasePath, "expected.out")
		expectedErrorFilename := filepath.Join(testcasePath, "expected.err")

		// Compare options
		options := []cmp.Option{
			testutil.IgnoreTime(),
			testutil.SortMetrics(),
			testutil.IgnoreFields("start_time_unix_nano"),
		}

		t.Run(f.Name(), func(t *testing.T) {
			// Read the input data
			inputs := make(map[string][][]byte)
			matches, err := filepath.Glob(inputFiles)
			require.NoError(t, err)
			require.NotEmpty(t, matches)
			sort.Strings(matches)
			for _, fn := range matches {
				buf, err := os.ReadFile(fn)
				require.NoError(t, err)

				key := strings.TrimSuffix(filepath.Base(fn), ".json")
				key, _, _ = strings.Cut(key, "_")
				inputs[key] = append(inputs[key], buf)
			}

			// Read the expected output if any
			var expected []telegraf.Metric
			if _, err := os.Stat(expectedFilename); err == nil {
				var err error
				expected, err = testutil.ParseMetricsFromFile(expectedFilename, parser)
				require.NoError(t, err)
			}

			// Read the expected output if any
			var expectedErrors []string
			if _, err := os.Stat(expectedErrorFilename); err == nil {
				var err error
				expectedErrors, err = testutil.ParseLinesFromFile(expectedErrorFilename)
				require.NoError(t, err)
				require.NotEmpty(t, expectedErrors)
			}

			// Configure the plugin
			cfg := config.NewConfig()
			require.NoError(t, cfg.LoadConfig(configFilename))
			require.Len(t, cfg.Inputs, 1)

			// Setup and start the plugin
			plugin := cfg.Inputs[0].Input.(*OpenTelemetry)
			plugin.ServiceAddress = "grpc://127.0.0.1:0"
			require.NoError(t, plugin.Init())

			var acc testutil.Accumulator
			require.NoError(t, plugin.Start(&acc))
			defer plugin.Stop()

			// Send all data to the plugin
			addr := plugin.listener.Addr().String()
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()

			grpcClient, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
			require.NoError(t, err)
			defer grpcClient.Close()
			for msgtype, messages := range inputs {
				switch msgtype {
				case "logs":
					client := otlplogs.NewLogsServiceClient(grpcClient)
					for _, buf := range messages {
						var msg otlplogs.ExportLogsServiceRequest
						require.NoError(t, protojson.Unmarshal(buf, &msg))
						_, err := client.Export(ctx, &msg)
						require.NoError(t, err)
					}
				case "metrics":
					client := otlpmetrics.NewMetricsServiceClient(grpcClient)
					for _, buf := range messages {
						var msg otlpmetrics.ExportMetricsServiceRequest
						require.NoError(t, protojson.Unmarshal(buf, &msg))
						_, err := client.Export(ctx, &msg)
						require.NoError(t, err)
					}
				case "profiles":
					client := otlpprofiles.NewProfilesServiceClient(grpcClient)
					for _, buf := range messages {
						var msg otlpprofiles.ExportProfilesServiceRequest
						require.NoError(t, protojson.Unmarshal(buf, &msg))
						_, err := client.Export(ctx, &msg)
						require.NoError(t, err)
					}
				case "traces":
					client := otlptrace.NewTraceServiceClient(grpcClient)
					for _, buf := range messages {
						var msg otlptrace.ExportTraceServiceRequest
						require.NoError(t, protojson.Unmarshal(buf, &msg))
						_, err := client.Export(ctx, &msg)
						require.NoError(t, err)
					}
				}
			}

			// Close the plugin to make sure all data is flushed
			require.NoError(t, grpcClient.Close())
			plugin.Stop()

			// Check the metrics
			require.Eventually(t, func() bool {
				return acc.NMetrics() >= uint64(len(expected))
			}, 3*time.Second, 100*time.Millisecond)
			require.Empty(t, acc.Errors)

			testutil.RequireMetricsEqual(t, expected, acc.GetTelegrafMetrics(), options...)
		})
	}
}

func TestCasesHTTP(t *testing.T) {
	// Get all directories in testdata
	folders, err := os.ReadDir("testcases")
	require.NoError(t, err)

	// Register the plugin
	inputs.Add("opentelemetry", func() telegraf.Input {
		return &OpenTelemetry{
			SpanDimensions:      otel2influx.DefaultOtelTracesToLineProtocolConfig().SpanDimensions,
			LogRecordDimensions: otel2influx.DefaultOtelLogsToLineProtocolConfig().LogRecordDimensions,
			Timeout:             config.Duration(5 * time.Second),
			ProfileDimensions:   []string{"host.name"},
		}
	})

	// Prepare the influx parser for expectations
	parser := &influx.Parser{}
	require.NoError(t, parser.Init())

	for _, f := range folders {
		// Only handle folders
		if !f.IsDir() {
			continue
		}
		testcasePath := filepath.Join("testcases", f.Name())
		configFilename := filepath.Join(testcasePath, "telegraf.conf")
		inputFiles := filepath.Join(testcasePath, "*.json")
		expectedFilename := filepath.Join(testcasePath, "expected.out")
		expectedErrorFilename := filepath.Join(testcasePath, "expected.err")

		// Compare options
		options := []cmp.Option{
			testutil.IgnoreTime(),
			testutil.SortMetrics(),
			testutil.IgnoreFields("start_time_unix_nano"),
		}

		for _, contentType := range []string{"application/x-protobuf", "application/json"} {
			t.Run(f.Name()+"/"+contentType, func(t *testing.T) {
				// Read the input data
				inputs := make(map[string][][]byte)
				matches, err := filepath.Glob(inputFiles)
				require.NoError(t, err)
				require.NotEmpty(t, matches)
				sort.Strings(matches)
				for _, fn := range matches {
					buf, err := os.ReadFile(fn)
					require.NoError(t, err)

					key := strings.TrimSuffix(filepath.Base(fn), ".json")
					key, _, _ = strings.Cut(key, "_")
					inputs[key] = append(inputs[key], buf)
				}

				// Read the expected output if any
				var expected []telegraf.Metric
				if _, err := os.Stat(expectedFilename); err == nil {
					var err error
					expected, err = testutil.ParseMetricsFromFile(expectedFilename, parser)
					require.NoError(t, err)
				}

				// Read the expected output if any
				var expectedErrors []string
				if _, err := os.Stat(expectedErrorFilename); err == nil {
					var err error
					expectedErrors, err = testutil.ParseLinesFromFile(expectedErrorFilename)
					require.NoError(t, err)
					require.NotEmpty(t, expectedErrors)
				}

				// Configure the plugin
				cfg := config.NewConfig()
				require.NoError(t, cfg.LoadConfig(configFilename))
				require.Len(t, cfg.Inputs, 1)

				// Setup and start the plugin
				plugin := cfg.Inputs[0].Input.(*OpenTelemetry)
				plugin.ServiceAddress = "http://127.0.0.1:0"
				require.NoError(t, plugin.Init())

				var acc testutil.Accumulator
				require.NoError(t, plugin.Start(&acc))
				defer plugin.Stop()

				// Send all data to the plugin
				addr := plugin.listener.Addr().String()
				for msgtype, messages := range inputs {
					for _, buf := range messages {
						// Decode the JSON test input and determine the endpoint
						var msg proto.Message
						var path string
						switch msgtype {
						case "logs":
							msg = &otlplogs.ExportLogsServiceRequest{}
							path = "/v1/logs"
						case "metrics":
							msg = &otlpmetrics.ExportMetricsServiceRequest{}
							path = "/v1/metrics"
						case "profiles":
							msg = &otlpprofiles.ExportProfilesServiceRequest{}
							path = "/v1development/profiles"
						case "traces":
							msg = &otlptrace.ExportTraceServiceRequest{}
							path = "/v1/traces"
						default:
							require.Failf(t, "unknown message type", "type %q", msgtype)
						}

						require.NoError(t, protojson.Unmarshal(buf, msg))
						body, err := proto.Marshal(msg)
						require.NoError(t, err)
						if contentType == "application/json" {
							// Convert the message to OTLP/JSON
							switch msgtype {
							case "logs":
								req := plogotlp.NewExportRequest()
								require.NoError(t, req.UnmarshalProto(body))
								body, err = req.MarshalJSON()
							case "metrics":
								req := pmetricotlp.NewExportRequest()
								require.NoError(t, req.UnmarshalProto(body))
								body, err = req.MarshalJSON()
							case "profiles":
								// The standard protobuf JSON mapping encodes IDs as
								// base64 while OTLP/JSON requires hex encoding
								body, err = protojson.Marshal(msg)
								require.NoError(t, err)
								body, err = convertProfileIDs(body, func(s string) (string, error) {
									raw, err := base64.StdEncoding.DecodeString(s)
									return hex.EncodeToString(raw), err
								})
							case "traces":
								req := ptraceotlp.NewExportRequest()
								require.NoError(t, req.UnmarshalProto(body))
								body, err = req.MarshalJSON()
							}
							require.NoError(t, err)
						}

						// Send the message via HTTP using the requested encoding
						req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+addr+path, bytes.NewReader(body))
						require.NoError(t, err)
						req.Header.Set("Content-Type", contentType)
						resp, err := http.DefaultClient.Do(req)
						require.NoError(t, err)
						respBody, err := io.ReadAll(resp.Body)
						resp.Body.Close()
						require.NoError(t, err)
						require.Equal(t, http.StatusOK, resp.StatusCode, string(respBody))
						require.Equal(t, contentType, resp.Header.Get("Content-Type"))
					}
				}

				// Close the plugin to make sure all data is flushed
				plugin.Stop()

				// Check the metrics
				require.Eventually(t, func() bool {
					return acc.NMetrics() >= uint64(len(expected))
				}, 3*time.Second, 100*time.Millisecond)
				require.Empty(t, acc.Errors)

				actual := acc.GetTelegrafMetrics()
				testutil.RequireMetricsEqual(t, expected, actual, options...)
			})
		}
	}
}

func TestMalformedProfileExportDoesntPanic(t *testing.T) {
	tests := []struct {
		name    string
		message *otlpprofiles.ExportProfilesServiceRequest
	}{
		{
			name: "nil resource profile",
			message: &otlpprofiles.ExportProfilesServiceRequest{
				ResourceProfiles: []*profiles.ResourceProfiles{nil},
			},
		},
		{
			name: "nil resource",
			message: profileRequest(func(r *otlpprofiles.ExportProfilesServiceRequest) {
				r.ResourceProfiles[0].Resource = nil
			}),
		},
		{
			name: "nil dictionary",
			message: profileRequest(func(r *otlpprofiles.ExportProfilesServiceRequest) {
				r.Dictionary = nil
			}),
		},
		{
			name: "stack index",
			message: profileRequest(func(r *otlpprofiles.ExportProfilesServiceRequest) {
				r.ResourceProfiles[0].ScopeProfiles[0].Profiles[0].Samples[0].StackIndex = 999
			}),
		},
		{
			name: "negative stack index",
			message: profileRequest(func(r *otlpprofiles.ExportProfilesServiceRequest) {
				r.ResourceProfiles[0].ScopeProfiles[0].Profiles[0].Samples[0].StackIndex = -1
			}),
		},
		{
			name: "location index",
			message: profileRequest(func(r *otlpprofiles.ExportProfilesServiceRequest) {
				r.Dictionary.StackTable[0].LocationIndices = []int32{999}
			}),
		},
		{
			name: "function index",
			message: profileRequest(func(r *otlpprofiles.ExportProfilesServiceRequest) {
				r.Dictionary.LocationTable[0].Lines[0].FunctionIndex = 999
			}),
		},
		{
			name: "function filename index",
			message: profileRequest(func(r *otlpprofiles.ExportProfilesServiceRequest) {
				r.Dictionary.FunctionTable[0].FilenameStrindex = 999
			}),
		},
		{
			name: "function name index",
			message: profileRequest(func(r *otlpprofiles.ExportProfilesServiceRequest) {
				r.Dictionary.FunctionTable[0].NameStrindex = 999
			}),
		},
		{
			name: "nil period type",
			message: profileRequest(func(r *otlpprofiles.ExportProfilesServiceRequest) {
				r.ResourceProfiles[0].ScopeProfiles[0].Profiles[0].PeriodType = nil
			}),
		},
		{
			name: "period type index",
			message: profileRequest(func(r *otlpprofiles.ExportProfilesServiceRequest) {
				r.ResourceProfiles[0].ScopeProfiles[0].Profiles[0].PeriodType.TypeStrindex = 999
			}),
		},
		{
			name: "period unit index",
			message: profileRequest(func(r *otlpprofiles.ExportProfilesServiceRequest) {
				r.ResourceProfiles[0].ScopeProfiles[0].Profiles[0].PeriodType.UnitStrindex = 999
			}),
		},
		{
			name: "nil sample type",
			message: profileRequest(func(r *otlpprofiles.ExportProfilesServiceRequest) {
				r.ResourceProfiles[0].ScopeProfiles[0].Profiles[0].SampleType = nil
			}),
		},
		{
			name: "sample type index",
			message: profileRequest(func(r *otlpprofiles.ExportProfilesServiceRequest) {
				r.ResourceProfiles[0].ScopeProfiles[0].Profiles[0].SampleType.TypeStrindex = 999
			}),
		},
		{
			name: "sample unit index",
			message: profileRequest(func(r *otlpprofiles.ExportProfilesServiceRequest) {
				r.ResourceProfiles[0].ScopeProfiles[0].Profiles[0].SampleType.UnitStrindex = 999
			}),
		},
		{
			name: "mapping index",
			message: profileRequest(func(r *otlpprofiles.ExportProfilesServiceRequest) {
				r.Dictionary.LocationTable[0].MappingIndex = 999
			}),
		},
		{
			name: "mapping filename index",
			message: profileRequest(func(r *otlpprofiles.ExportProfilesServiceRequest) {
				r.Dictionary.MappingTable[1].FilenameStrindex = 999
			}),
		},
		{
			name: "attribute index",
			message: profileRequest(func(r *otlpprofiles.ExportProfilesServiceRequest) {
				r.ResourceProfiles[0].ScopeProfiles[0].Profiles[0].Samples[0].AttributeIndices = []int32{999}
			}),
		},
		{
			name: "attribute key index",
			message: profileRequest(func(r *otlpprofiles.ExportProfilesServiceRequest) {
				r.Dictionary.AttributeTable[0].KeyStrindex = 999
			}),
		},
		{
			name: "nil attribute value",
			message: profileRequest(func(r *otlpprofiles.ExportProfilesServiceRequest) {
				r.Dictionary.AttributeTable[0].Value = nil
			}),
		},
		{
			name: "missing timestamps",
			message: profileRequest(func(r *otlpprofiles.ExportProfilesServiceRequest) {
				r.ResourceProfiles[0].ScopeProfiles[0].Profiles[0].Samples[0].Values = []int64{42, 23}
			}),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Setup the service directly instead of going through gRPC so a
			// panic happens in the test goroutine and can be caught
			var acc testutil.Accumulator
			service, err := newProfileService(&acc, &testutil.Logger{Quiet: true}, nil)
			require.NoError(t, err)

			// Send a profile with invalid references into the dictionary tables
			require.NotPanics(t, func() {
				_, err := service.Export(t.Context(), tt.message)
				require.NoError(t, err)
			})
		})
	}
}

func TestClientCertTagsInvalid(t *testing.T) {
	plugin := &OpenTelemetry{ClientCertTags: []string{"cn", "foo"}}
	require.ErrorContains(t, plugin.Init(), `invalid certificate attribute "foo"`)
}

func TestClientCertTagsRequireMutualTLS(t *testing.T) {
	plugin := &OpenTelemetry{ClientCertTags: []string{"cn"}}
	require.ErrorContains(t, plugin.Init(), "requires 'tls_allowed_cacerts'")

	plugin = &OpenTelemetry{ClientCertTags: []string{"cn"}}
	plugin.TLSAllowedCACerts = []string{"/etc/telegraf/clientca.pem"}
	require.NoError(t, plugin.Init())
}

func TestClientCertTags(t *testing.T) {
	cert := &x509.Certificate{
		SerialNumber: big.NewInt(255),
		Subject:      pkix.Name{CommonName: "client-1"},
		Issuer:       pkix.Name{CommonName: "My CA"},
		DNSNames:     []string{"a.example.org"},
	}

	tests := []struct {
		name     string
		ctx      context.Context
		names    []string
		expected map[string]string
	}{
		{
			name:  "requested attributes are prefixed",
			ctx:   peerContext(cert),
			names: []string{"cn", "issuer", "sn", "dns"},
			expected: map[string]string{
				"tls_client_cn":     "client-1",
				"tls_client_issuer": "My CA",
				"tls_client_sn":     "ff",
				"tls_client_dns":    "a.example.org",
			},
		},
		{
			name:     "single attribute",
			ctx:      peerContext(cert),
			names:    []string{"cn"},
			expected: map[string]string{"tls_client_cn": "client-1"},
		},
		{
			name: "no attributes requested",
			ctx:  peerContext(cert),
		},
		{
			name:  "no peer",
			ctx:   context.Background(),
			names: []string{"cn"},
		},
		{
			name:  "no TLS",
			ctx:   peer.NewContext(context.Background(), &peer.Peer{}),
			names: []string{"cn"},
		},
		{
			name:  "no client certificate",
			ctx:   peerContext(nil),
			names: []string{"cn"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.expected, clientCertTags(tt.ctx, tt.names))
		})
	}
}

func TestClientCertTagsOverrideAttributes(t *testing.T) {
	// The certificate only provides the common name
	cert := &x509.Certificate{Subject: pkix.Name{CommonName: "client-1"}}
	var acc testutil.Accumulator
	w := &writeToAccumulator{accumulator: &acc, clientCertTags: []string{"cn", "org", "email"}}

	// The tag derived from the certificate wins over the one sent by the
	// client and attributes not provided by the certificate are dropped
	sent := map[string]string{
		"tls_client_cn":    "spoofed",
		"tls_client_org":   "spoofed-org",
		"tls_client_email": "spoofed@example.org",
		"tls_client_dns":   "not-requested.example.org",
		"other":            "x",
	}
	require.NoError(t, w.EnqueuePoint(
		peerContext(cert), "test", sent,
		map[string]any{"value": 1}, time.Unix(0, 0), 0,
	))
	// The tags of the sender must not be modified
	require.Len(t, sent, 5)
	require.Equal(t, "spoofed-org", sent["tls_client_org"])

	// Also works if the sender did not provide any tags
	require.NoError(t, w.EnqueuePoint(
		peerContext(cert), "test", nil,
		map[string]any{"value": 2}, time.Unix(0, 0), 0,
	))

	expected := []telegraf.Metric{
		metric.New(
			"test",
			map[string]string{
				"tls_client_cn":  "client-1",
				"tls_client_dns": "not-requested.example.org",
				"other":          "x",
			},
			map[string]any{"value": int64(1)},
			time.Unix(0, 0),
		),
		metric.New(
			"test",
			map[string]string{"tls_client_cn": "client-1"},
			map[string]any{"value": int64(2)},
			time.Unix(0, 0),
		),
	}
	testutil.RequireMetricsEqual(t, expected, acc.GetTelegrafMetrics(), testutil.IgnoreTime())
}

func TestClientCertTagsOverrideProfileAttributes(t *testing.T) {
	// The certificate only provides the common name
	cert := &x509.Certificate{Subject: pkix.Name{CommonName: "client-1"}}

	var acc testutil.Accumulator
	service, err := newProfileService(&acc, &testutil.Logger{Quiet: true}, []string{"tls_client_*", "other"})
	require.NoError(t, err)
	service.clientCertTags = []string{"cn", "org"}

	attribute := func(key, value string) *common.KeyValue {
		return &common.KeyValue{Key: key, Value: &common.AnyValue{Value: &common.AnyValue_StringValue{StringValue: value}}}
	}
	req := profileRequest(func(r *otlpprofiles.ExportProfilesServiceRequest) {
		r.ResourceProfiles[0].Resource = &resource.Resource{Attributes: []*common.KeyValue{
			attribute("tls_client_cn", "spoofed"),
			attribute("tls_client_org", "spoofed-org"),
			attribute("tls_client_dns", "not-requested.example.org"),
			attribute("other", "x"),
		}}
	})
	_, err = service.Export(peerContext(cert), req)
	require.NoError(t, err)

	expected := []telegraf.Metric{
		metric.New(
			"profiles",
			map[string]string{
				"address":          "0x0",
				"profile_id":       "",
				"sample":           "0",
				"sample_name":      "cpu",
				"sample_type":      "cpu",
				"sample_type_unit": "nanoseconds",
				"sample_unit":      "nanoseconds",
				"tls_client_cn":    "client-1",
				"tls_client_dns":   "not-requested.example.org",
				"other":            "x",
			},
			map[string]any{
				"end_time_unix_nano":   int64(0),
				"file_offset":          uint64(0),
				"filename":             "main.go",
				"location":             "main(main.go line 1)",
				"memory_limit":         uint64(0),
				"memory_start":         uint64(0),
				"start_time_unix_nano": int64(0),
				"value":                int64(42),
			},
			time.Unix(0, 0),
		),
	}
	testutil.RequireMetricsEqual(t, expected, acc.GetTelegrafMetrics(), testutil.IgnoreTime())
}

func TestClientCertificateTagsGRPC(t *testing.T) {
	pki := testutil.NewPKI("../../../testutil/pki")
	serverCfg := pki.TLSServerConfig()
	serverCfg.TLSCipherSuites = nil
	serverCfg.TLSMinVersion = ""
	serverCfg.TLSMaxVersion = ""

	plugin := &OpenTelemetry{
		ServerConfig:   *serverCfg,
		ServiceAddress: "127.0.0.1:0",
		ClientCertTags: []string{"cn", "dns", "issuer"},
	}
	require.NoError(t, plugin.Init())

	var acc testutil.Accumulator
	require.NoError(t, plugin.Start(&acc))
	defer plugin.Stop()

	clientTLS, err := pki.TLSClientConfig().TLSConfig()
	require.NoError(t, err)
	clientTLS.ServerName = "localhost"

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	exporter, err := otlpmetricgrpc.New(ctx,
		otlpmetricgrpc.WithTLSCredentials(credentials.NewTLS(clientTLS)),
		otlpmetricgrpc.WithDialOption(
			grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
				return net.Dial("tcp", plugin.listener.Addr().String())
			})),
	)
	require.NoError(t, err)
	defer exporter.Shutdown(ctx) //nolint:errcheck // nothing to do on failure

	reader := sdkmetric.NewManualReader()
	defer reader.Shutdown(ctx) //nolint:errcheck // nothing to do on failure
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("lib")
	counter, err := meter.Int64Counter("mtls-counter")
	require.NoError(t, err)
	counter.Add(ctx, 1)

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(ctx, &rm))
	require.NoError(t, exporter.Export(ctx, &rm))

	require.Empty(t, acc.Errors)
	actual := acc.GetTelegrafMetrics()
	require.Len(t, actual, 1)
	tags := actual[0].Tags()
	require.Equal(t, "localhost", tags["tls_client_cn"])
	require.Equal(t, "localhost", tags["tls_client_dns"])
	require.Equal(t, "Telegraf Test CA", tags["tls_client_issuer"])
}

func TestClientCertificateTagsHTTP(t *testing.T) {
	pki := testutil.NewPKI("../../../testutil/pki")
	serverCfg := pki.TLSServerConfig()
	serverCfg.TLSCipherSuites = nil
	serverCfg.TLSMinVersion = ""
	serverCfg.TLSMaxVersion = ""

	plugin := &OpenTelemetry{
		ServerConfig:   *serverCfg,
		ServiceAddress: "https://127.0.0.1:0",
		ClientCertTags: []string{"cn", "dns", "issuer"},
	}
	require.NoError(t, plugin.Init())

	var acc testutil.Accumulator
	require.NoError(t, plugin.Start(&acc))
	defer plugin.Stop()

	clientTLS, err := pki.TLSClientConfig().TLSConfig()
	require.NoError(t, err)
	clientTLS.ServerName = "localhost"

	// Construct the metric message
	msg := &otlpmetrics.ExportMetricsServiceRequest{
		ResourceMetrics: []*metrics.ResourceMetrics{
			{
				Resource: &resource.Resource{},
				ScopeMetrics: []*metrics.ScopeMetrics{
					{
						Scope: &common.InstrumentationScope{Name: "lib"},
						Metrics: []*metrics.Metric{
							{
								Name: "mtls-counter",
								Data: &metrics.Metric_Sum{
									Sum: &metrics.Sum{
										AggregationTemporality: metrics.AggregationTemporality_AGGREGATION_TEMPORALITY_CUMULATIVE,
										IsMonotonic:            true,
										DataPoints: []*metrics.NumberDataPoint{
											{
												TimeUnixNano: uint64(time.Now().UnixNano()),
												Value:        &metrics.NumberDataPoint_AsInt{AsInt: 1},
											},
										},
									},
								},
							},
						},
					},
				},
			},
		},
	}
	body, err := proto.Marshal(msg)
	require.NoError(t, err)

	// Send the message as binary protobuf via HTTPS using the client certificate
	client := &http.Client{
		Transport: &http.Transport{TLSClientConfig: clientTLS},
		Timeout:   5 * time.Second,
	}
	defer client.CloseIdleConnections()

	addr := plugin.listener.Addr().String()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://"+addr+"/v1/metrics", bytes.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/x-protobuf")
	resp, err := client.Do(req)
	require.NoError(t, err)
	respBody, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(respBody))

	require.Empty(t, acc.Errors)
	actual := acc.GetTelegrafMetrics()
	require.Len(t, actual, 1)
	tags := actual[0].Tags()
	require.Equal(t, "localhost", tags["tls_client_cn"])
	require.Equal(t, "localhost", tags["tls_client_dns"])
	require.Equal(t, "Telegraf Test CA", tags["tls_client_issuer"])
}

func TestParseServiceAddress(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		protocol string
		address  string
		prefix   string
	}{
		{name: "empty", input: "", protocol: "grpc", address: "0.0.0.0:4317"},
		{name: "no scheme", input: "localhost:1234", protocol: "grpc", address: "localhost:1234"},
		{name: "no scheme no host", input: ":1234", protocol: "grpc", address: ":1234"},
		{name: "no scheme no port", input: "localhost", protocol: "grpc", address: "localhost:4317"},
		{name: "grpc", input: "grpc://127.0.0.1:1234", protocol: "grpc", address: "127.0.0.1:1234"},
		{name: "grpc no port", input: "grpc://127.0.0.1", protocol: "grpc", address: "127.0.0.1:4317"},
		{name: "grpc ipv6", input: "grpc://[::1]:1234", protocol: "grpc", address: "[::1]:1234"},
		{name: "grpc ipv6 no port", input: "grpc://[::1]", protocol: "grpc", address: "[::1]:4317"},
		{name: "grpc slash", input: "grpc://127.0.0.1:1234/", protocol: "grpc", address: "127.0.0.1:1234"},
		{name: "http", input: "http://127.0.0.1:1234", protocol: "http", address: "127.0.0.1:1234"},
		{name: "http no port", input: "http://0.0.0.0", protocol: "http", address: "0.0.0.0:4318"},
		{name: "http uppercase scheme", input: "HTTP://0.0.0.0", protocol: "http", address: "0.0.0.0:4318"},
		{name: "http root path", input: "http://0.0.0.0/", protocol: "http", address: "0.0.0.0:4318"},
		{name: "http base path", input: "http://0.0.0.0/otlp", protocol: "http", address: "0.0.0.0:4318", prefix: "/otlp"},
		{name: "http base path slash", input: "http://0.0.0.0/otlp/", protocol: "http", address: "0.0.0.0:4318", prefix: "/otlp"},
		{name: "http nested path", input: "http://0.0.0.0/otlp/api", protocol: "http", address: "0.0.0.0:4318", prefix: "/otlp/api"},
		{name: "http escaped space", input: "http://0.0.0.0/my%20path", protocol: "http", address: "0.0.0.0:4318", prefix: "/my%20path"},
		{name: "http braces", input: "http://0.0.0.0/{foo}", protocol: "http", address: "0.0.0.0:4318", prefix: "/%7Bfoo%7D"},
		{name: "http escaped slash", input: "http://0.0.0.0/a%2Fb", protocol: "http", address: "0.0.0.0:4318", prefix: "/a%2Fb"},
		{name: "http non-ascii", input: "http://0.0.0.0/\u00e4", protocol: "http", address: "0.0.0.0:4318", prefix: "/%C3%A4"},
		{name: "http dot-dot path", input: "http://0.0.0.0/a/../b", protocol: "http", address: "0.0.0.0:4318", prefix: "/b"},
		{name: "http dot path", input: "http://0.0.0.0/a/./b", protocol: "http", address: "0.0.0.0:4318", prefix: "/a/b"},
		{name: "http double slash path", input: "http://0.0.0.0/a//b", protocol: "http", address: "0.0.0.0:4318", prefix: "/a/b"},
		{name: "http escape root", input: "http://0.0.0.0/../..", protocol: "http", address: "0.0.0.0:4318"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plugin := &OpenTelemetry{
				ServiceAddress: tt.input,
			}
			require.NoError(t, plugin.Init())
			require.Equal(t, tt.protocol, plugin.endpoint.Scheme)
			require.Equal(t, tt.address, plugin.endpoint.Host)
			if tt.protocol == "grpc" {
				require.Empty(t, plugin.srvs.tracesPath)
				require.Empty(t, plugin.srvs.metricsPath)
				require.Empty(t, plugin.srvs.logsPath)
				require.Empty(t, plugin.srvs.profilesPath)
				return
			}
			require.Equal(t, tt.prefix+"/v1/traces", plugin.srvs.tracesPath)
			require.Equal(t, tt.prefix+"/v1/metrics", plugin.srvs.metricsPath)
			require.Equal(t, tt.prefix+"/v1/logs", plugin.srvs.logsPath)
			require.Equal(t, tt.prefix+"/v1development/profiles", plugin.srvs.profilesPath)
		})
	}
}

func TestParseServiceAddressFail(t *testing.T) {
	tests := []struct {
		name     string
		address  string
		tlscert  string
		expected string
	}{
		{
			name:     "grpc path",
			address:  "grpc://0.0.0.0/otlp",
			expected: "paths are not supported for gRPC",
		},
		{
			name:     "https without tls",
			address:  "https://:8080",
			expected: "missing TLS settings for 'https'",
		},
		{
			name:     "http with tls",
			address:  "http://:8080",
			tlscert:  "foobar",
			expected: "found TLS settings for 'http'",
		},
		{
			name:     "unknown scheme",
			address:  "udp://0.0.0.0",
			expected: `unsupported scheme "udp"`,
		},
		{
			name:     "query",
			address:  "http://0.0.0.0/?foo=bar",
			expected: "query and fragment are not supported",
		},
		{
			name:     "user",
			address:  "http://user@0.0.0.0",
			expected: "credentials are not supported in service address",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plugin := &OpenTelemetry{
				ServiceAddress: tt.address,
				TLSCert:        tt.tlscert,
			}
			require.ErrorContains(t, plugin.Init(), tt.expected)
		})
	}
}

func TestHTTPTraces(t *testing.T) {
	traces := ptrace.NewTraces()
	rs := traces.ResourceSpans().AppendEmpty()
	rs.Resource().Attributes().PutStr("service.name", "test")
	span := rs.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	span.SetTraceID(pcommon.TraceID{0x5b, 0x8e, 0xff, 0xf7, 0x98, 0x03, 0x81, 0x03, 0xd2, 0x69, 0xb6, 0x33, 0x81, 0x3f, 0xc6, 0x0c})
	span.SetSpanID(pcommon.SpanID{0xee, 0xe1, 0x9b, 0x7e, 0xc3, 0xc1, 0xb1, 0x74})
	span.SetName("testspan")
	span.SetKind(ptrace.SpanKindServer)
	span.SetStartTimestamp(pcommon.Timestamp(1544712660000000000))
	span.SetEndTimestamp(pcommon.Timestamp(1544712661000000000))
	request, err := ptraceotlp.NewExportRequestFromTraces(traces).MarshalProto()
	require.NoError(t, err)

	plugin := &OpenTelemetry{
		ServiceAddress:      "http://127.0.0.1:0",
		SpanDimensions:      otel2influx.DefaultOtelTracesToLineProtocolConfig().SpanDimensions,
		LogRecordDimensions: otel2influx.DefaultOtelLogsToLineProtocolConfig().LogRecordDimensions,
		MaxMsgSize:          config.Size(1024),
		Timeout:             config.Duration(5 * time.Second),
		Log:                 testutil.Logger{},
	}
	require.NoError(t, plugin.Init())

	var acc testutil.Accumulator
	require.NoError(t, plugin.Start(&acc))
	defer plugin.Stop()

	// Send the request uncompressed and gzip compressed
	endpoint := "http://" + plugin.listener.Addr().String() + "/v1/traces"
	resp := postHTTP(t, endpoint, "", request)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(resp.Body))
	require.Equal(t, "application/x-protobuf", resp.ContentType)
	require.NoError(t, ptraceotlp.NewExportResponse().UnmarshalProto(resp.Body))

	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	_, err = w.Write(request)
	require.NoError(t, err)
	require.NoError(t, w.Close())

	resp = postHTTP(t, endpoint, "gzip", buf.Bytes())
	require.Equal(t, http.StatusOK, resp.StatusCode, string(resp.Body))
	plugin.Stop()

	require.Empty(t, acc.Errors)

	expected := []telegraf.Metric{
		metric.New(
			"spans",
			map[string]string{
				"trace_id":     "5b8efff798038103d269b633813fc60c",
				"span_id":      "eee19b7ec3c1b174",
				"service.name": "test",
			},
			map[string]any{
				"duration_nano":      int64(1000000000),
				"end_time_unix_nano": int64(1544712661000000000),
				"span.kind":          "Server",
				"span.name":          "testspan",
			},
			time.Unix(0, 0),
		),
		metric.New(
			"spans",
			map[string]string{
				"trace_id":     "5b8efff798038103d269b633813fc60c",
				"span_id":      "eee19b7ec3c1b174",
				"service.name": "test",
			},
			map[string]any{
				"duration_nano":      int64(1000000000),
				"end_time_unix_nano": int64(1544712661000000000),
				"span.kind":          "Server",
				"span.name":          "testspan",
			},
			time.Unix(0, 0),
		),
	}
	testutil.RequireMetricsEqual(t, expected, acc.GetTelegrafMetrics(), testutil.IgnoreTime())
}

func TestHTTPS(t *testing.T) {
	traces := ptrace.NewTraces()
	rs := traces.ResourceSpans().AppendEmpty()
	rs.Resource().Attributes().PutStr("service.name", "test")
	span := rs.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	span.SetTraceID(pcommon.TraceID{0x5b, 0x8e, 0xff, 0xf7, 0x98, 0x03, 0x81, 0x03, 0xd2, 0x69, 0xb6, 0x33, 0x81, 0x3f, 0xc6, 0x0c})
	span.SetSpanID(pcommon.SpanID{0xee, 0xe1, 0x9b, 0x7e, 0xc3, 0xc1, 0xb1, 0x74})
	span.SetName("testspan")
	span.SetStartTimestamp(pcommon.Timestamp(1544712660000000000))
	span.SetEndTimestamp(pcommon.Timestamp(1544712661000000000))
	request, err := ptraceotlp.NewExportRequestFromTraces(traces).MarshalProto()
	require.NoError(t, err)

	// Setup and start the plugin with TLS enabled
	pki := testutil.NewPKI("../../../testutil/pki")
	plugin := &OpenTelemetry{
		ServiceAddress:      "https://127.0.0.1:0",
		SpanDimensions:      otel2influx.DefaultOtelTracesToLineProtocolConfig().SpanDimensions,
		LogRecordDimensions: otel2influx.DefaultOtelLogsToLineProtocolConfig().LogRecordDimensions,
		Timeout:             config.Duration(5 * time.Second),
		ServerConfig:        *pki.TLSServerConfig(),
		Log:                 testutil.Logger{},
	}
	require.NoError(t, plugin.Init())

	acc := &testutil.Accumulator{}
	require.NoError(t, plugin.Start(acc))
	defer plugin.Stop()

	// Setup a client using the client certificates
	tlsCfg, err := pki.TLSClientConfig().TLSConfig()
	require.NoError(t, err)
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: tlsCfg}}
	defer client.CloseIdleConnections()

	// Send the request via HTTPS
	addr := plugin.listener.Addr().String()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://"+addr+"/v1/traces", bytes.NewReader(request))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/x-protobuf")
	resp, err := client.Do(req)
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	require.NoError(t, ptraceotlp.NewExportResponse().UnmarshalProto(body))

	// Plain HTTP requests must be rejected
	plain := postHTTP(t, "http://"+addr+"/v1/traces", "", request)
	require.Equal(t, http.StatusBadRequest, plain.StatusCode)

	plugin.Stop()
	require.Empty(t, acc.Errors)

	expected := []telegraf.Metric{
		metric.New(
			"spans",
			map[string]string{
				"service.name": "test",
				"span_id":      "eee19b7ec3c1b174",
				"trace_id":     "5b8efff798038103d269b633813fc60c",
			},
			map[string]any{
				"duration_nano":      int64(1000000000),
				"end_time_unix_nano": int64(1544712661000000000),
				"span.name":          "testspan",
			},
			time.Unix(0, 0),
		),
	}
	testutil.RequireMetricsEqual(t, expected, acc.GetTelegrafMetrics(), testutil.IgnoreTime())
}

func TestHTTPBasePath(t *testing.T) {
	tests := []struct {
		name     string
		basePath string
		expected string
	}{
		{name: "none", basePath: "", expected: "/v1/logs"},
		{name: "root", basePath: "/", expected: "/v1/logs"},
		{name: "simple", basePath: "/otlp", expected: "/otlp/v1/logs"},
		{name: "trailing slash", basePath: "/otlp/", expected: "/otlp/v1/logs"},
		{name: "nested", basePath: "/otlp/api", expected: "/otlp/api/v1/logs"},
		{name: "escaped space", basePath: "/my%20path", expected: "/my%20path/v1/logs"},
		{name: "braces", basePath: "/{foo}", expected: "/%7Bfoo%7D/v1/logs"},
		{name: "escaped slash", basePath: "/a%2Fb", expected: "/a%2Fb/v1/logs"},
		{name: "unclean", basePath: "/a/../b//c/.", expected: "/b/c/v1/logs"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plugin := &OpenTelemetry{
				ServiceAddress:      "http://127.0.0.1:0" + tt.basePath,
				SpanDimensions:      otel2influx.DefaultOtelTracesToLineProtocolConfig().SpanDimensions,
				LogRecordDimensions: otel2influx.DefaultOtelLogsToLineProtocolConfig().LogRecordDimensions,
				MaxMsgSize:          config.Size(1024),
				Timeout:             config.Duration(5 * time.Second),
				Log:                 testutil.Logger{},
			}
			require.NoError(t, plugin.Init())

			var acc testutil.Accumulator
			require.NoError(t, plugin.Start(&acc))
			defer plugin.Stop()

			addr := "http://" + plugin.listener.Addr().String()

			resp := postHTTP(t, addr+tt.expected, "", nil)
			require.Equal(t, http.StatusOK, resp.StatusCode, string(resp.Body))

			if tt.expected != "/v1/logs" {
				resp = postHTTP(t, addr+"/v1/logs", "", nil)
				require.Equal(t, http.StatusNotFound, resp.StatusCode)
			}

			plugin.Stop()
			require.Empty(t, acc.Errors)
		})
	}
}

func TestHTTPErrors(t *testing.T) {
	plugin := &OpenTelemetry{
		ServiceAddress:      "http://127.0.0.1:0",
		SpanDimensions:      otel2influx.DefaultOtelTracesToLineProtocolConfig().SpanDimensions,
		LogRecordDimensions: otel2influx.DefaultOtelLogsToLineProtocolConfig().LogRecordDimensions,
		MaxMsgSize:          config.Size(1024),
		Timeout:             config.Duration(5 * time.Second),
		Log:                 testutil.Logger{},
	}
	require.NoError(t, plugin.Init())

	var acc testutil.Accumulator
	require.NoError(t, plugin.Start(&acc))
	defer plugin.Stop()

	addr := "http://" + plugin.listener.Addr().String()

	tests := []struct {
		name            string
		method          string
		path            string
		contentType     string
		contentEncoding string
		body            []byte
		expectedCode    int
		expectedStatus  bool
	}{
		{
			name:         "wrong method",
			method:       http.MethodGet,
			path:         "/v1/metrics",
			contentType:  "application/x-protobuf",
			expectedCode: http.StatusMethodNotAllowed,
		},
		{
			name:         "unknown path",
			path:         "/v1/foo",
			contentType:  "application/x-protobuf",
			expectedCode: http.StatusNotFound,
		},
		{
			name:         "missing content type",
			path:         "/v1/metrics",
			expectedCode: http.StatusUnsupportedMediaType,
		},
		{
			name:         "unsupported content type",
			path:         "/v1/metrics",
			contentType:  "text/plain",
			expectedCode: http.StatusUnsupportedMediaType,
		},
		{
			name:           "invalid json traces",
			path:           "/v1/traces",
			contentType:    "application/json",
			body:           []byte(`{"resourceSpans":`),
			expectedCode:   http.StatusBadRequest,
			expectedStatus: true,
		},
		{
			name:           "invalid json metrics",
			path:           "/v1/metrics",
			contentType:    "application/json",
			body:           []byte(`not json`),
			expectedCode:   http.StatusBadRequest,
			expectedStatus: true,
		},
		{
			name:           "invalid json logs",
			path:           "/v1/logs",
			contentType:    "application/json; charset=utf-8",
			body:           []byte(`[]`),
			expectedCode:   http.StatusBadRequest,
			expectedStatus: true,
		},
		{
			name:           "invalid json profiles",
			path:           "/v1development/profiles",
			contentType:    "application/json",
			body:           []byte(`{"resourceProfiles":`),
			expectedCode:   http.StatusBadRequest,
			expectedStatus: true,
		},
		{
			name:           "trailing data json profiles",
			path:           "/v1development/profiles",
			contentType:    "application/json",
			body:           []byte(`{}{}`),
			expectedCode:   http.StatusBadRequest,
			expectedStatus: true,
		},
		{
			name:           "invalid hex profile id",
			path:           "/v1development/profiles",
			contentType:    "application/json",
			body:           []byte(`{"resourceProfiles":[{"scopeProfiles":[{"profiles":[{"profileId":"not-hex"}]}]}]}`),
			expectedCode:   http.StatusBadRequest,
			expectedStatus: true,
		},
		{
			name:           "invalid hex link trace id",
			path:           "/v1development/profiles",
			contentType:    "application/json",
			body:           []byte(`{"dictionary":{"linkTable":[{"traceId":"YYCY0pps79akwOqAaIDCqA=="}]}}`),
			expectedCode:   http.StatusBadRequest,
			expectedStatus: true,
		},
		{
			name:           "too large json",
			path:           "/v1/traces",
			contentType:    "application/json",
			body:           bytes.Repeat([]byte(" "), 2048),
			expectedCode:   http.StatusRequestEntityTooLarge,
			expectedStatus: true,
		},
		{
			name:            "unsupported content encoding",
			path:            "/v1/metrics",
			contentType:     "application/x-protobuf",
			contentEncoding: "br",
			expectedCode:    http.StatusUnsupportedMediaType,
			expectedStatus:  true,
		},
		{
			name:            "invalid gzip",
			path:            "/v1/metrics",
			contentType:     "application/x-protobuf",
			contentEncoding: "gzip",
			body:            []byte("not compressed"),
			expectedCode:    http.StatusBadRequest,
			expectedStatus:  true,
		},
		{
			name:           "invalid traces",
			path:           "/v1/traces",
			contentType:    "application/x-protobuf",
			body:           []byte{0xff, 0xff, 0xff},
			expectedCode:   http.StatusBadRequest,
			expectedStatus: true,
		},
		{
			name:           "invalid profiles",
			path:           "/v1development/profiles",
			contentType:    "application/x-protobuf",
			body:           []byte{0xff, 0xff, 0xff},
			expectedCode:   http.StatusBadRequest,
			expectedStatus: true,
		},
		{
			name:           "too large",
			path:           "/v1/traces",
			contentType:    "application/x-protobuf",
			body:           make([]byte, 2048),
			expectedCode:   http.StatusRequestEntityTooLarge,
			expectedStatus: true,
		},
		{
			name:            "too large after decompression",
			path:            "/v1/traces",
			contentType:     "application/x-protobuf",
			contentEncoding: "gzip",
			body:            make([]byte, 2048),
			expectedCode:    http.StatusRequestEntityTooLarge,
			expectedStatus:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			method := tt.method
			if method == "" {
				method = http.MethodPost
			}

			body := tt.body
			if tt.contentEncoding == "gzip" {
				var buf bytes.Buffer
				w := gzip.NewWriter(&buf)
				_, err := w.Write(tt.body)
				require.NoError(t, err)
				require.NoError(t, w.Close())
				body = buf.Bytes()
			}

			req, err := http.NewRequestWithContext(t.Context(), method, addr+tt.path, bytes.NewReader(body))
			require.NoError(t, err)
			if tt.contentType != "" {
				req.Header.Set("Content-Type", tt.contentType)
			}
			if tt.contentEncoding != "" {
				req.Header.Set("Content-Encoding", tt.contentEncoding)
			}

			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()
			require.Equal(t, tt.expectedCode, resp.StatusCode)
			if !tt.expectedStatus {
				return
			}

			// Errors must be reported as google.rpc.Status encoded in the same
			// way as the request
			buf, err := io.ReadAll(resp.Body)
			require.NoError(t, err)

			var st status.Status
			if strings.HasPrefix(tt.contentType, "application/json") {
				require.Equal(t, "application/json", resp.Header.Get("Content-Type"))
				require.NoError(t, protojson.Unmarshal(buf, &st))
			} else {
				require.Equal(t, "application/x-protobuf", resp.Header.Get("Content-Type"))
				require.NoError(t, proto.Unmarshal(buf, &st))
			}
			require.NotEmpty(t, st.GetMessage())
			require.NotZero(t, st.GetCode())
		})
	}
}

func TestHTTPTracesJSON(t *testing.T) {
	plugin := &OpenTelemetry{
		ServiceAddress:      "http://127.0.0.1:0",
		SpanDimensions:      otel2influx.DefaultOtelTracesToLineProtocolConfig().SpanDimensions,
		LogRecordDimensions: otel2influx.DefaultOtelLogsToLineProtocolConfig().LogRecordDimensions,
		MaxMsgSize:          config.Size(4096),
		Timeout:             config.Duration(5 * time.Second),
		Log:                 testutil.Logger{},
	}
	require.NoError(t, plugin.Init())

	var acc testutil.Accumulator
	require.NoError(t, plugin.Start(&acc))
	defer plugin.Stop()

	// OTLP/JSON request using hex encoded (mixed case) IDs, integer enums,
	// 64-bit integers as strings and an unknown field to be ignored
	request := []byte(`{
		"resourceSpans": [{
			"resource": {"attributes": [{"key": "service.name", "value": {"stringValue": "test"}}]},
			"scopeSpans": [{
				"spans": [{
					"traceId": "5B8EFFF798038103D269B633813FC60C",
					"spanId": "eee19b7ec3c1b174",
					"name": "testspan",
					"kind": 2,
					"startTimeUnixNano": "1544712660000000000",
					"endTimeUnixNano": 1544712661000000000,
					"unknownField": {"foo": "bar"}
				}]
			}]
		}]
	}`)

	endpoint := "http://" + plugin.listener.Addr().String() + "/v1/traces"
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, endpoint, bytes.NewReader(request))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	require.NoError(t, err)

	// The response must use the same encoding as the request
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	require.Equal(t, "application/json", resp.Header.Get("Content-Type"))
	require.NoError(t, ptraceotlp.NewExportResponse().UnmarshalJSON(body))
	plugin.Stop()

	require.Empty(t, acc.Errors)

	expected := []telegraf.Metric{
		metric.New(
			"spans",
			map[string]string{
				"trace_id":     "5b8efff798038103d269b633813fc60c",
				"span_id":      "eee19b7ec3c1b174",
				"service.name": "test",
			},
			map[string]any{
				"duration_nano":      int64(1000000000),
				"end_time_unix_nano": int64(1544712661000000000),
				"span.kind":          "Server",
				"span.name":          "testspan",
			},
			time.Unix(0, 0),
		),
	}
	testutil.RequireMetricsEqual(t, expected, acc.GetTelegrafMetrics(), testutil.IgnoreTime())
}

func TestProfileExportRequestJSON(t *testing.T) {
	traceID := []byte{0x5b, 0x8e, 0xff, 0xf7, 0x98, 0x03, 0x81, 0x03, 0xd2, 0x69, 0xb6, 0x33, 0x81, 0x3f, 0xc6, 0x0c}
	spanID := []byte{0xee, 0xe1, 0x9b, 0x7e, 0xc3, 0xc1, 0xb1, 0x74}
	profileID := []byte{0x60, 0x80, 0x98, 0xd2, 0x9a, 0x6c, 0xef, 0xd6, 0xa4, 0xc0, 0xea, 0x80, 0x68, 0x80, 0xc2, 0xa8}

	tests := []struct {
		name  string
		input string
	}{
		{
			name: "lowerCamelCase",
			input: `{
				"dictionary": {"linkTable": [{}, {"traceId": "5B8EFFF798038103D269B633813FC60C", "spanId": "eee19b7ec3c1b174"}]},
				"resourceProfiles": [{"scopeProfiles": [{"profiles": [{
					"profileId": "608098d29a6cefd6a4c0ea806880c2a8",
					"timeUnixNano": "18446744073709551615",
					"originalPayload": "aGVsbG8=",
					"unknownField": 42
				}]}]}]
			}`,
		},
		{
			name: "original field names",
			input: `{
				"dictionary": {"link_table": [{}, {"trace_id": "5b8efff798038103d269b633813fc60c", "span_id": "EEE19B7EC3C1B174"}]},
				"resource_profiles": [{"scope_profiles": [{"profiles": [{
					"profile_id": "608098D29A6CEFD6A4C0EA806880C2A8",
					"time_unix_nano": 18446744073709551615,
					"original_payload": "aGVsbG8="
				}]}]}]
			}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var req otlpprofiles.ExportProfilesServiceRequest
			require.NoError(t, unmarshalProfilesJSON([]byte(tt.input), &req))

			links := req.GetDictionary().GetLinkTable()
			require.Len(t, links, 2)
			require.Empty(t, links[0].GetTraceId())
			require.Equal(t, traceID, links[1].GetTraceId())
			require.Equal(t, spanID, links[1].GetSpanId())

			p := req.GetResourceProfiles()[0].GetScopeProfiles()[0].GetProfiles()[0]
			require.Equal(t, profileID, p.GetProfileId())
			require.Equal(t, uint64(18446744073709551615), p.GetTimeUnixNano())
			require.Equal(t, []byte("hello"), p.GetOriginalPayload())
		})
	}
}

type httpResponse struct {
	StatusCode  int
	ContentType string
	Body        []byte
}

func postHTTP(t *testing.T, endpoint, contentEncoding string, body []byte) httpResponse {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, endpoint, bytes.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/x-protobuf")
	if contentEncoding != "" {
		req.Header.Set("Content-Encoding", contentEncoding)
	}

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	buf, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	return httpResponse{
		StatusCode:  resp.StatusCode,
		ContentType: resp.Header.Get("Content-Type"),
		Body:        buf,
	}
}

// profileRequest creates a valid profile request with all dictionary references
// resolvable and applies the given modification(s) to break a single reference
func profileRequest(modify ...func(*otlpprofiles.ExportProfilesServiceRequest)) *otlpprofiles.ExportProfilesServiceRequest {
	req := &otlpprofiles.ExportProfilesServiceRequest{
		ResourceProfiles: []*profiles.ResourceProfiles{
			{
				Resource: &resource.Resource{},
				ScopeProfiles: []*profiles.ScopeProfiles{
					{
						Profiles: []*profiles.Profile{
							{
								SampleType: &profiles.ValueType{TypeStrindex: 3, UnitStrindex: 4},
								PeriodType: &profiles.ValueType{TypeStrindex: 3, UnitStrindex: 4},
								Samples: []*profiles.Sample{
									{
										StackIndex:         0,
										AttributeIndices:   []int32{0},
										Values:             []int64{42},
										TimestampsUnixNano: []uint64{1234567890},
									},
								},
							},
						},
					},
				},
			},
		},
		Dictionary: &profiles.ProfilesDictionary{
			MappingTable: []*profiles.Mapping{{}, {FilenameStrindex: 1}},
			LocationTable: []*profiles.Location{
				{
					MappingIndex: 1,
					Lines:        []*profiles.Line{{FunctionIndex: 0}},
				},
			},
			FunctionTable: []*profiles.Function{{NameStrindex: 2, FilenameStrindex: 1, StartLine: 1}},
			StringTable:   []string{"", "main.go", "main", "cpu", "nanoseconds", "thread"},
			AttributeTable: []*profiles.KeyValueAndUnit{
				{
					KeyStrindex: 5,
					Value:       &common.AnyValue{Value: &common.AnyValue_StringValue{StringValue: "worker"}},
				},
			},
			StackTable: []*profiles.Stack{{LocationIndices: []int32{0}}},
		},
	}
	for _, mod := range modify {
		mod(req)
	}

	return req
}

func peerContext(cert *x509.Certificate) context.Context {
	info := credentials.TLSInfo{}
	if cert != nil {
		info.State = tls.ConnectionState{PeerCertificates: []*x509.Certificate{cert}}
	}
	return peer.NewContext(context.Background(), &peer.Peer{AuthInfo: info})
}
