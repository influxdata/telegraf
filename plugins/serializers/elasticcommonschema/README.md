# Elastic Common Schema

The `elasticcommonschema` output data format converts metrics into
[Elastic Common Schema (ECS)][ecs] JSON documents. Each metric becomes one
document.

The serializer only shapes the documents. Transport, batching, compression and
authentication are handled by the output, for example the generic
[`http` output][http-output]. The serializer emits plain ECS documents and does
not emit Elasticsearch `_bulk` action lines. The [`outputs.elasticsearch`][es-output]
plugin has its own, non-ECS document format and does not use serializers.

[ecs]: https://www.elastic.co/docs/reference/ecs
[http-output]: /plugins/outputs/http/README.md
[es-output]: /plugins/outputs/elasticsearch/README.md

## Configuration

The following example sends batches as newline-delimited JSON (NDJSON), which is
the default behavior of `outputs.http` (`use_batch_format = true`). It is meant
for receivers that accept NDJSON, for example the Logstash `http` input, Vector
or an ingest gateway.

```toml
[[outputs.http]]
  ## URL to send the documents to
  url = "http://127.0.0.1:8080/ecs"

  ## Data format to output.
  ## Each data format has its own unique set of configuration options, read
  ## more about them here:
  ## https://github.com/influxdata/telegraf/blob/master/docs/DATA_FORMATS_OUTPUT.md
  data_format = "elasticcommonschema"

  ## ECS schema version written to "ecs.version"
  # ecs_version = "9.6.0"

  ## Handling of NaN and +/-Inf field values, which JSON cannot represent.
  ## Available values are:
  ##   none    -- do not handle; a metric containing such a value cannot be
  ##              serialized and is dropped with an error message
  ##   drop    -- omit the affected fields
  ##   replace -- substitute the value configured in
  ##              ecs_float_replacement_value
  # ecs_float_handling = "none"

  ## Replacement for NaN and +Inf if ecs_float_handling is "replace". -Inf is
  ## replaced by the negated value.
  # ecs_float_replacement_value = 0.0

  ## The serializer produces newline-delimited JSON for batches.
  ## NOTE: Keep this subtable LAST. In TOML every key following a
  ## [outputs.http.headers] header is part of that table, so any option placed
  ## below it would be read as an HTTP header.
  [outputs.http.headers]
    Content-Type = "application/x-ndjson"
```

Unknown or misspelled `ecs_*` options are rejected when the configuration is
loaded.

To index documents directly into Elasticsearch through the document API, send
one document per request:

```toml
[[outputs.http]]
  ## Document API of an index or data stream. Data streams only accept create
  ## operations, which is the default for a POST to "_doc" without a document
  ## ID; "?op_type=create" may be added explicitly.
  url = "http://127.0.0.1:9200/<index-or-data-stream>/_doc"
  data_format = "elasticcommonschema"

  ## Send one document per request instead of NDJSON. Note that this results in
  ## one HTTP request per metric, which is fine for low volumes. For high
  ## volumes use an NDJSON-capable gateway.
  use_batch_format = false

  ## In this mode a metric that cannot be encoded fails the whole write and the
  ## batch is retried, so drop (or replace) NaN/Inf values.
  ecs_float_handling = "drop"

  [outputs.http.headers]
    Content-Type = "application/json"
```

## Metrics

A single metric is serialized to one JSON document followed by a newline. A
batch of metrics is serialized to newline-delimited JSON (NDJSON) with one
document per line.

| Source                  | ECS document                                      |
| ----------------------- | ------------------------------------------------- |
| metric time             | `@timestamp`                                      |
| `ecs_version`           | `ecs.version`                                     |
| measurement name        | `event.dataset`                                   |
| (constant)              | `event.kind` = `"metric"`                         |
| tags                    | top-level keys                                    |
| fields                  | keys nested under the measurement name            |

- `@timestamp`, `ecs.version`, `event.dataset` and `event.kind` are always
  present and always win over tags or fields using the same path.
- A dot in a tag or field key creates a nested object, e.g. the tag
  `orchestrator.cluster.name` becomes
  `{"orchestrator":{"cluster":{"name":"..."}}}`. Empty segments are dropped
  (`a..b` becomes `a.b`) and a key consisting only of dots is skipped. The
  measurement name itself is not split on dots.
- If a plain value and an object end up at the same key, the plain value is
  moved into the object under the key `value`. For example the tag `cpu=cpu0`
  and the field `usage_idle` of measurement `cpu` result in
  `"cpu":{"value":"cpu0","usage_idle":91.5}`. An already existing `value` key
  in the object takes precedence.
- If two plain values end up at the same key, the field wins over the tag.
- Fields with NaN or +/-Inf values are handled according to
  `ecs_float_handling`. With the default `none`, such a metric cannot be
  encoded. In a batch the metric is dropped and an error is logged while the
  remaining metrics are sent. Use `drop` or `replace` to avoid losing the
  whole metric.

## Example

Input in line protocol:

```text
cpu,cpu=cpu0,host=srv01 usage_idle=91.5 1781699880000000000
mem,host=srv01 used_percent=42.5,total=16777216i 1781699880000000000
```

Output, pretty-printed here for readability. The serializer writes each
document on a single line:

```json
{
  "@timestamp": "2026-06-17T12:38:00Z",
  "cpu": {"usage_idle": 91.5, "value": "cpu0"},
  "ecs": {"version": "9.6.0"},
  "event": {"dataset": "cpu", "kind": "metric"},
  "host": "srv01"
}
{
  "@timestamp": "2026-06-17T12:38:00Z",
  "ecs": {"version": "9.6.0"},
  "event": {"dataset": "mem", "kind": "metric"},
  "host": "srv01",
  "mem": {"total": 16777216, "used_percent": 42.5}
}
```

## ECS compliance notes

The serializer does not rename or validate tags and fields. To get documents
that comply with ECS, shape the names upstream, for example with
`processors.rename`.

### The `host` tag

Telegraf adds a `host` tag by default, which is written as the string
`"host": "srv01"`. ECS defines `host` as an object (`host.name`, `host.ip`, ...)
so the string conflicts with the ECS mapping. Rename the tag to `host.name`:

```toml
[[processors.rename]]
  [[processors.rename.replace]]
    tag = "host"
    dest = "host.name"
```

### Colliding top-level names

Tags are top-level keys and fields are nested under the measurement name, so
measurement names and tag keys become root namespaces. Avoid names that collide
with ECS field sets, such as `http`, `dns`, `host`, `network`, `process`, `url`
and `tls`, or with the envelope paths `@timestamp`, `ecs` and `event`. Fields of
a measurement named `@timestamp` are lost. Fields of measurements named `event`
or `ecs` are merged next to the protected keys (`event.dataset`, `event.kind`
and `ecs.version`), which keep their envelope values.

### Dataset naming

`event.dataset` is the measurement name. ECS recommends the form
`<module>.<dataset>`, which you can get by naming the measurement accordingly,
for example with `processors.rename` or `name_override`. Note that this name
is not split on dots, so the fields stay under the full name.

### Arbitrary metadata

ECS provides the [`labels`][ecs-base] object for custom keyword metadata. Tags
that do not map to an ECS field can be renamed to `labels.<name>`.

[ecs-base]: https://www.elastic.co/docs/reference/ecs/ecs-base
