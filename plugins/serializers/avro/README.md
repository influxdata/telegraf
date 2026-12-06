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

  ## Optional schema and ID for an encoded message key (Kafka output only).
  # avro_key_schema = ""
  # avro_key_schema_id = 0

  ## Optional record fields for the measurement name and timestamp.
  # avro_measurement_field = ""
  # avro_timestamp = ""
  avro_measurement_field = "measurement"
  avro_timestamp = "timestamp"

  ## Timestamp unit: unix (seconds), unix_ms, unix_us, or unix_ns.
  # avro_timestamp_format = "unix"
  avro_timestamp_format = "unix_ms"
```

### Schema Registry and Kafka keys

Configure a registry URL instead of inline schemas. `avro_schema_id` selects
the value schema, and the optional `avro_key_schema_id` selects the key schema.
The schemas must already be registered; this serializer does not register them
or look up subject versions. Schemas must be self-contained: external schema
references are not resolved.

```toml
[[outputs.kafka]]
  brokers = ["localhost:9092"]
  topic = "metrics"
  data_format = "avro"

  ## Schema Registry URL. HTTP Basic authentication in the URL is supported.
  avro_schema_registry = "https://schema-registry.example.com"

  ## Existing value and key schema IDs, independently configured.
  avro_schema_id = 10
  avro_key_schema_id = 11

  ## Timeout for each schema lookup.
  # avro_schema_registry_timeout = "5s"

  ## Optional TLS settings for Schema Registry, separate from the broker TLS.
  [outputs.kafka.avro_schema_registry_tls]
    tls_ca = "/etc/telegraf/schema-registry-ca.pem"
    # tls_cert = "/etc/telegraf/schema-registry-client.pem"
    # tls_key = "/etc/telegraf/schema-registry-client-key.pem"
```

The serializer fetches and compiles each configured schema once during
initialization. If key and value use the same ID, it performs one lookup.
Serialization then uses the cached codecs without further HTTP requests.
An unavailable registry, an invalid schema, or a failed TLS check prevents
initialization instead of sending undecodable data.

Both the key and value use Confluent wire format: a zero magic byte, the
four-byte schema ID in network byte order, and the Avro record. An encoded key
takes precedence over Kafka's `routing_key` and `routing_tag`. Without a key
schema, the existing Kafka routing-key behavior is preserved. Other outputs
use the value only.

## Metric mapping

Each schema must describe a record. Its field names select metric fields or
tags; a metric field takes precedence over a tag of the same name. Unselected
metric fields and tags are ignored. The optional measurement and timestamp
settings override metric values with matching names. Key and value schemas
select independently from the same metric.

Avro defaults apply to absent values; absent required fields and incompatible
types return a serialization error. Nullable unions and numeric schema types
are interpreted by the Avro codec. Selected numeric fields must be finite;
NaN and infinity return an error. Timestamps use the configured Unix unit.

Bare binary batch output concatenates records using the same schema. It is
not an Avro object container file and does not embed the schema. Confluent
framing requires one metric per message, so batch serialization of multiple
metrics returns an error. Kafka already serializes each metric separately.
