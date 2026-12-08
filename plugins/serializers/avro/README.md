# Avro

The `avro` data format serializes metrics as binary Avro records against a
configured schema. It supports inline schemas and existing schemas fetched by
ID from a Confluent-compatible Schema Registry.

## Configuration

This example writes bare Avro binary records using an inline schema:

```toml
[[outputs.file]]
  files = ["/tmp/metrics.avro"]
  data_format = "avro"

  ## Avro record schema. Required unless avro_schema_registry is configured.
  avro_schema = '''
    {
      "type": "record",
      "name": "CpuMetric",
      "fields": [
        {"name": "host", "type": "string"},
        {"name": "usage_idle", "type": "double"},
        {"name": "measurement", "type": "string"},
        {"name": "timestamp", "type": "long"}
      ]
    }
  '''

  ## Optional schema ID. A non-zero ID adds the Confluent wire-format header.
  # avro_schema_id = 0

  ## Optional record fields for the measurement name and timestamp.
  # avro_measurement_field = ""
  # avro_timestamp = ""
  avro_measurement_field = "measurement"
  avro_timestamp = "timestamp"

  ## Timestamp unit: unix (seconds), unix_ms, unix_us, or unix_ns.
  # avro_timestamp_format = "unix"
  avro_timestamp_format = "unix_ms"
```

### Schema Registry

Configure a registry URL instead of an inline schema. `avro_schema_id` selects
the schema. It must already be registered; this serializer does not register
schemas or look up subject versions. Schemas must be self-contained: external
schema references are not resolved.

```toml
[[outputs.kafka]]
  brokers = ["localhost:9092"]
  topic = "metrics"
  data_format = "avro"

  ## Schema Registry URL. HTTP Basic authentication in the URL is supported.
  avro_schema_registry = "https://schema-registry.example.com"
  avro_schema_id = 10

  ## Timeout for each schema lookup.
  # avro_schema_registry_timeout = "5s"

  ## Optional CA certificate, using the same setting as the Avro parser.
  # avro_schema_registry_cert = "/etc/telegraf/schema-registry-ca.pem"
```

Initialization validates the local configuration without contacting the registry.
The first serialization fetches and compiles the configured schema. Failed
lookups return a serialization error and are retried on the next serialization.
After a successful lookup, the cached codec is used without further HTTP requests.
A registry outage therefore does not prevent the agent from starting, and does
not affect serialization after the schema has been cached.

Values use Confluent wire format when a schema ID is configured: a zero magic
byte, the four-byte schema ID in network byte order, and the Avro record.
Kafka's existing routing-key configuration is unchanged.

## Metric mapping

Each schema must describe a record. Its field names select metric fields or
tags; a metric field takes precedence over a tag of the same name. Unselected
metric fields and tags are ignored. The optional measurement and timestamp
settings override metric values with matching names.

Avro defaults apply to absent values; absent required fields and incompatible
types return a serialization error. Nullable unions and numeric schema types
are interpreted by the Avro codec. Selected numeric fields must be finite;
NaN and infinity return an error. Timestamps use the configured Unix unit.

Bare binary batch output concatenates records using the same schema. It is
not an Avro object container file and does not embed the schema. Confluent
framing requires one metric per message, so batch serialization of multiple
metrics returns an error. Kafka already serializes each metric separately.
