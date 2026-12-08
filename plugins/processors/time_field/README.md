# Time Field Processor Plugin

Convert one or more metric fields whose values are time strings or unix
integers into Go `time.Time` values, leaving them in the field set.

This is the missing piece for SQL outputs (e.g. `outputs.postgresql`) that
support a `time.Time` field type and need it to drive a `timestamptz` /
`timestamp` column. Without this processor, time-shaped data arriving as
strings or numeric epochs would be inserted as `text` / `bigint`.

The metric core was extended to accept `time.Time` as a field value, so the
converted field flows through the rest of the pipeline unchanged.

⭐ Telegraf v1.41.0
🏷️ transformation
💻 all

## Global configuration options <!-- @/docs/includes/plugin_config.md -->

Plugins support additional global and plugin configuration settings for tasks
such as modifying metrics, tags, and fields, creating aliases, and configuring
plugin ordering. See [CONFIGURATION.md][CONFIGURATION.md] for more details.

[CONFIGURATION.md]: ../../../docs/CONFIGURATION.md#plugins

## Configuration

```toml @sample.conf
# Convert string/numeric fields into time.Time so SQL outputs can write
# PostgreSQL timestamptz / timestamp columns.
[[processors.time_field]]
  ## Action when parsing fails (applies to all rules below):
  ##   "drop_field"  - remove the field, keep the metric (default)
  ##   "drop_metric" - drop the entire metric
  ##   "keep"        - keep the original (unconverted) value
  # on_error = "drop_field"

  ## --- Top-level (fallback) rule --------------------------------------
  ## Applied to every metric. When [[mapping]] blocks are also defined,
  ## this rule still applies but ONLY to fields that no matching mapping
  ## covers (mapping wins for the fields it lists).
  ## Field name(s) to convert. Glob patterns are supported.
  fields = ["created_at"]

  ## Source format of the field value. One of:
  ##   "unix"      - seconds since epoch (numeric or numeric string)
  ##   "unix_ms"   - milliseconds since epoch
  ##   "unix_us"   - microseconds since epoch
  ##   "unix_ns"   - nanoseconds since epoch
  ##   Any Go time layout, e.g. "2006-01-02T15:04:05Z07:00"
  source_format = "2006-01-02T15:04:05Z07:00"

  ## Timezone applied when source_format has no zone offset. Default "UTC".
  # source_timezone = "UTC"

  ## --- Per-metric-name (mapping) rules --------------------------------
  ## One [[processors.time_field.mapping]] block per measurement when
  ## different metrics carry different time fields or formats. Mappings
  ## take precedence over the top-level rule for the fields they list.
  # [[processors.time_field.mapping]]
  #   name = "events"                                       # glob supported
  #   fields = ["created_at", "updated_at"]
  #   source_format = "2006-01-02T15:04:05Z07:00"
  #
  # [[processors.time_field.mapping]]
  #   name = "sessions"
  #   fields = ["start_time", "end_time"]
  #   source_format = "unix_ms"
  #   source_timezone = "Asia/Shanghai"
```

### Mapping and fallback rules

The processor accepts two layers of configuration that combine:

* **Top-level rule** — `fields` / `source_format` / `source_timezone` at the
  `[[processors.time_field]]` level. Acts as a default rule applied to every
  metric.
* **Per-metric-name rules** — any number of
  `[[processors.time_field.mapping]]` blocks, each scoped to a specific
  measurement (`name`) with its own field list and source format.

When both are present, **mappings win for the fields they list**: for any
metric a mapping matches, only that mapping handles its declared fields;
fields that no matching mapping covers fall back to the top-level rule.
With no mapping matching the metric, the top-level rule applies as if the
mapping section did not exist.

`on_error` is global to the processor instance; if you need different error
behavior per measurement, use multiple `[[processors.time_field]]` instances
with `namepass` filters instead.

### Per-metric-name example

```toml
[[processors.time_field]]
  on_error = "drop_field"

  [[processors.time_field.mapping]]
    name = "events"
    fields = ["created_at", "updated_at"]
    source_format = "2006-01-02T15:04:05Z07:00"

  [[processors.time_field.mapping]]
    name = "sessions"
    fields = ["start_time", "end_time"]
    source_format = "unix_ms"
```

### Combined example: mapping overrides + top-level fallback

```toml
[[processors.time_field]]
  ## Default rule applied to anything no mapping covers.
  fields = ["ts"]
  source_format = "unix_ns"

  [[processors.time_field.mapping]]
    name = "events"
    fields = ["created_at", "updated_at"]
    source_format = "2006-01-02T15:04:05Z07:00"
```

For an `events` metric with `created_at`, `updated_at` and `ts`:

* `created_at` and `updated_at` are converted with the RFC3339 format from
  the mapping.
* `ts` is converted with the top-level `unix_ns` rule because the mapping
  does not list it.

For any other measurement carrying a `ts` field, only the top-level rule
applies.

Notes:

* `name` accepts the same glob syntax as `namepass`/`namedrop`. Omit it (or
  set it to `"*"`) to make a mapping match every measurement.
* Multiple mappings may match the same metric; each is applied in turn.
  A field already converted to `time.Time` by an earlier mapping is left
  alone by later ones.
* A field listed by a matching mapping is *never* re-tried by the top-level
  rule, even if the mapping kept the original value (`on_error = "keep"`)
  because parsing failed.

## Pairing with `outputs.postgresql`

The PostgreSQL output infers `timestamp without time zone` for new columns
created from `time.Time` field values. With `fields_as_jsonb = true`, the
output stores the fields together in a single JSONB column.

## Example

Input metric (from any input emitting strings):

```text
events,host=h1 created_at="2024-05-06T08:30:00+08:00",duration_ms=42i
```

After `processors.time_field` with `fields = ["created_at"]`:

```text
events,host=h1 created_at=<time.Time>,duration_ms=42i
```
