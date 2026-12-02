# KEBA Datarecorder Input Plugin

This service input collects samples from existing KEBA Datarecorder Service
profiles. It does not create, configure, start, stop, or delete recorders.

⭐ Telegraf v1.41.0 <!-- unreleased -->
🏷️ iot
💻 all

## Global configuration options <!-- @/docs/includes/plugin_config.md -->

Plugins support additional global and plugin configuration settings for tasks
such as modifying metrics, tags, and fields, creating aliases, and configuring
plugin ordering. See [CONFIGURATION.md][CONFIGURATION.md] for more details.

[CONFIGURATION.md]: ../../../docs/CONFIGURATION.md#plugins

## Before you start

- Have the device hostname or IP address and credentials for an account that
  can access the profiles you want to collect.
- Configure at least one profile on the device. This input reads profiles; it
  does not create or start them.
- Decide whether to collect every variable in a profile or select specific
  variables.

Replace the example host and profile name with your device's values. Set
`KEBA_USERNAME` and `KEBA_PASSWORD` in the environment of the Telegraf service,
or use a [secret store][secret-stores]. Commented options are optional and show
their defaults.

## Configuration

```toml @sample.conf
# Collect samples from existing KEBA Datarecorder profiles.
[[inputs.keba_datarecorder]]
  ## Device hostname or IP address, optionally including a port.
  ## Do not include a URL scheme or path, for example "https://" or "/api/v4".
  host = "controller.example.com"

  ## Device credentials used only for login before each connection.
  ## Make these environment variables available to the Telegraf service.
  username = "${KEBA_USERNAME}"
  password = "${KEBA_PASSWORD}"

  ## Enable TLS for both login and WebSocket. Disable only on trusted networks.
  ## Without TLS, credentials and samples are transmitted without encryption.
  # tls_enable = true

  ## Requested interval for WebSocket subscription publishing, not sampling.
  ## Use whole milliseconds, at least 10ms. Delivery timing is best effort.
  # subscription_interval = "250ms"

  ## Receive profile publications as BSON. Set false to request JSON.
  # binary = true

  ## Connection, command-response, and socket-write timeouts.
  # connect_timeout = "10s"
  # request_timeout = "10s"
  # write_timeout = "5s"

  ## Heartbeat. Set ping_interval to "0s" to disable it.
  ## When enabled, pong_timeout must be greater than ping_interval.
  # ping_interval = "15s"
  # pong_timeout = "30s"

  ## Maximum backoff between attempts after a connection fails.
  # max_reconnect_interval = "30s"

  ## Limits for one message and queued incoming publications.
  ## max_queued_bytes must be at least max_message_size.
  ## These are payload limits, not a limit on total Telegraf memory usage.
  # max_message_size = "16MiB"
  # max_queued_messages = 256
  # max_queued_bytes = "16MiB"

  ## Emit local connection and profile diagnostics at the gather interval.
  ## Set false to omit these metrics; samples and errors are still reported.
  # collect_status = true

  ## Standard Telegraf behavior for transient startup failures.
  ## Retry when the device or a configured profile is not available yet.
  startup_error_behavior = "retry"

  ## Trusted device certificate or CA in PEM format, if not trusted by the OS.
  # tls_ca = ""

  ## Optional client certificate and key, only if required by the device.
  # tls_cert = ""
  # tls_key = ""

  ## Keep verification enabled; the host must match the device certificate.
  # insecure_skip_verify = false

  [[inputs.keba_datarecorder.profiles]]
    ## Name of an existing profile. This input never manages recorders.
    ## Repeat this profile block to collect additional profiles on this device.
    name = "Telemetry"

    ## Empty selects all variables. Selection does not change device sampling.
    ## Example: variables = ["temperature", "pressure"].
    # variables = []

    ## Optional field aliases. Keep full names for legacy-schema conversion.
    ## Example: field_names = {"temperature" = "temp"}.
    # field_names = {}
```

By default, TLS is enabled. If the device uses a certificate that is not
trusted by the system, configure its PEM certificate with `tls_ca` on the same
input. This example replaces the input above; do not add a duplicate:

```toml
[[inputs.keba_datarecorder]]
  host = "controller.example.com"
  username = "${KEBA_USERNAME}"
  password = "${KEBA_PASSWORD}"
  tls_ca = "/path/to/device-ca.pem"
  startup_error_behavior = "retry"

  [[inputs.keba_datarecorder.profiles]]
    name = "Telemetry"
```

Keep certificate verification enabled. The configured hostname or IP address
must match a name in the certificate. Do not set `insecure_skip_verify = true`
as a workaround for certificate errors.
For production, use a Telegraf [secret store][secret-stores] to manage
credentials instead of storing them directly in the configuration.

### Startup behavior

The sample sets `startup_error_behavior = "retry"` so Telegraf retries
temporary startup failures, such as connection failures or an unavailable
profile. Invalid configuration, rejected credentials, certificate errors, and
invalid variable selections are not retryable and need to be fixed. Once
started, the input handles reconnects automatically, independent of this
setting. See [Telegraf's shared startup error documentation][startup-errors]
for the default behavior and other supported values.

## Startup and collection settings

| Setting | Default | Description |
| --- | --- | --- |
| `host` | — | Device hostname or IP address; do not include a URL scheme or path. |
| `username`, `password` | — | Credentials used to log in. The password must be explicitly configured. |
| `profiles[].name` | — | Required name of an existing profile; configure at least one. |
| `profiles[].variables` | All variables | Optional list of exact variable names to collect. |
| `profiles[].field_names` | No aliases | Optional mapping from variable names to output field names. |
| `tls_enable` | `true` | Use TLS for login and the WebSocket connection. |
| `tls_ca` | System trust | Optional PEM certificate or CA used to verify the device. |
| `subscription_interval` | `250ms` | Requested WebSocket subscription publishing interval; minimum `10ms`, in whole milliseconds. |
| `binary` | `true` | Receive profile publications as BSON; set `false` to use JSON. |
| `collect_status` | `true` | Emit connection and profile diagnostic metrics. |
| `max_message_size` | `16MiB` | Maximum size of one incoming message. |
| `max_queued_messages` | `256` | Maximum number of queued incoming messages. |
| `max_queued_bytes` | `16MiB` | Maximum queued payload size; must be at least `max_message_size`. |
| `max_reconnect_interval` | `30s` | Maximum delay between reconnect attempts. |

Connection and socket timeouts can also be adjusted with `connect_timeout`
(`10s`), `request_timeout` (`10s`), and `write_timeout` (`5s`). The WebSocket
heartbeat defaults to `ping_interval = "15s"` and `pong_timeout = "30s"`;
set `ping_interval = "0s"` to disable ping messages.

`subscription_interval` sets the requested publishing interval for the
WebSocket subscription. It is sent as `cycle_time_ms` to the Datarecorder
service and controls how often the subscription's publisher checks for data
to publish. Scheduling is best effort; it is not a guaranteed message
interval.

The device profile separately controls how often samples are recorded.
Neither `subscription_interval` nor Telegraf's gather interval changes that
sampling rate. The gather interval controls diagnostic reporting and startup
retries.

## Select variables and rename fields

By default, the plugin collects all variables in each configured profile.
To collect only selected variables, list their exact names as reported by the
device. Selection happens in Telegraf; it does not change what the recorder
samples.

```toml
[[inputs.keba_datarecorder.profiles]]
  name = "Telemetry"
  variables = ["temp", "pressure"]
  field_names = {"temp" = "temperature", "pressure" = "pressure"}
```

Replace `temp` and `pressure` with exact variable names from the profile.
Aliases change output field names, not device variable names. Missing
variables, duplicate aliases, or unsupported types are reported as errors.
Leave aliases unset if downstream processors or dashboards expect the original
variable names.

## Verify collection

This is a service input: Telegraf listens for published samples rather than
gathering them on every `interval`. The `--test`, `--test-wait`, and `--once`
options may not show samples. To verify the setup, run Telegraf normally with a
configured output. For a temporary local check, add:

```toml
[[outputs.file]]
  files = ["stdout"]
  data_format = "influx"
```

Run Telegraf with this configuration:

```shell
telegraf --config telegraf.conf
```

Observe the emitted metrics, then stop the test run with Ctrl+C.

## Example Output

The sample output below uses field aliases:

```text
keba_datarecorder,source=controller.example.com,profile=Telemetry temperature=23.5,pressure=101.2,sample_rec_no=123i 1700000000123456000
```

## Metrics

Recorded samples use the `keba_datarecorder` measurement:

- Tags: `source` (configured device host/address), `profile`, and any standard
  Telegraf tags.
- Fields: selected variable values, plus `sample_rec_no` when supplied by the
  device.
- Timestamp: the device's `timestamp_us` value, converted to the metric
  timestamp. It is not emitted as a field.

Values retain their native types: booleans, signed or unsigned integers,
floating-point numbers, or temporal values. The `date`, `time`, `tod`, and
`dt` types are emitted as strings; their `*64us` variants are unsigned
microsecond integers. Null values are omitted. Rows with no selected non-null
values do not produce a metric.

Unsigned fields may require `influx_uint_support = true` when writing to an
InfluxDB output that supports unsigned integers. Preserve the source timestamp
by avoiding a precision override that rounds it.

## Legacy DataRecDbInflux format

If your queries or dashboards expect the old DataRecDbInflux format, add the
[Starlark][starlark] and [unpivot][unpivot] processors below. They convert each
sample to one float-valued metric per variable, using the profile name as the
measurement and preserving the sample timestamp.

### 1. Choose which profiles to convert

The example converts the `Telemetry` profile. Replace its name in both
`tagpass` and `namepass` with your profile name; list multiple names in both
settings to convert more than one profile. Leave `field_names` unset when
dashboards expect original variable names.

The processor uses the existing `profile` tag to select samples for conversion.
It replaces selected samples with legacy metrics; other profiles and
diagnostics pass through unchanged.

### 2. Add the conversion processors

Add these blocks once, outside your input configuration. Keep Starlark before
unpivot. If you already use other processors, set their `order` values so
they run in the intended sequence.

```toml
[[processors.starlark]]
  ## Convert values and use the profile name as the measurement.
  order = 10

  ## Match sample metrics only; leave diagnostics unchanged.
  namepass = ["keba_datarecorder"]

  ## Replace Telemetry with the profile name(s) to convert.
  tagpass = {profile = ["Telemetry"]}
  source = '''
def apply(metric):
    fields = {}
    for field, value in metric.fields.items():
        if field != "sample_rec_no":
            if type(value) == "string":
                parts = value.split(".")
                if len(parts) != 2 or not parts[0].isdigit() or not parts[1].isdigit():
                    fail("Expected a temporal sec.nsec value")
                seconds = int(parts[0], 10)
                nanoseconds = int(parts[1], 10)
                if seconds > 4294967295 or nanoseconds >= 1000000000:
                    fail("Temporal sec.nsec value is out of range")
                fields[field] = float(seconds * 1000000000 + nanoseconds)
            elif type(value) == "bool":
                fields[field] = 1.0 if value else 0.0
            else:
                fields[field] = float(value)
    # The internal tag lets unpivot select these converted metrics.
    legacy = Metric(metric.tags["profile"], {"schema": "legacy"}, fields)
    legacy.time = metric.time
    return legacy
'''

[[processors.unpivot]]
  ## Split each sample into one metric per variable after conversion.
  order = 20
  tagpass = {schema = ["legacy"]}

  ## Remove the internal routing tag from the selected metrics.
  tagexclude = ["schema"]

  ## Put the variable name in a tag and its numeric value in a field.
  use_fieldname_as = "tag"
  tag_key = "variable"
  value_key = "value"
```

Starlark adds an internal `schema` tag for unpivot to select, then unpivot
removes it from the output metrics.

### 3. Check the result

Add this temporary output to print only the converted profile's metrics:

```toml
[[outputs.file]]
  files = ["stdout"]
  data_format = "influx"

  ## Use the same profile name(s) as the Starlark tagpass above.
  namepass = ["Telemetry"]
```

Run Telegraf normally and wait for samples, then stop with Ctrl+C:

```shell
telegraf --config telegraf.conf
```

The processors also affect existing outputs. Use a separate test configuration
to avoid writing converted metrics to production during verification.

For this native sample:

```text
keba_datarecorder,source=controller.example.com,profile=Telemetry temperature=23.5,pressure=101.2,sample_rec_no=123i 1700000000123456000
```

The output contains two legacy metrics with the same sample timestamp:

```text
Telemetry,variable=temperature value=23.5 1700000000123456000
Telemetry,variable=pressure value=101.2 1700000000123456000
```

`sample_rec_no` and input tags (`source`, `profile`, `host`) are removed; only
the `variable` tag remains. Line order and float formatting may differ.

### 4. Send legacy metrics to InfluxDB

After checking the result, remove `outputs.file` and add a profile filter to
the intended InfluxDB output:

```toml
  ## Add inside the intended InfluxDB output block, before any nested tables.
  namepass = ["Telemetry"]
```

Use the same profile name list as Starlark. Keep the existing InfluxDB
connection, destination, and credentials. This filter selects legacy
measurements, not other profiles or diagnostics; route those separately if
needed.

### Conversion details and limitations

| Input value | Legacy `value` |
| --- | --- |
| Signed/unsigned integer or floating-point value | Float |
| Boolean | Float `0` for false or `1` for true |
| `date`, `time`, `tod`, `dt` string | Nanoseconds: `seconds * 1000000000 + nanoseconds` |
| `date64us`, `time64us`, `tod64us`, `dt64us` integer | Microseconds, converted to float without scaling |

Temporal strings have nine fractional digits: `"2.000000001"` becomes
`2000000001`. Do not multiply `*64us` values by 1000. Values are floats even
when printed as `1` or `0`; converting 64-bit integers can lose precision
above `2^53`. Invalid values are logged and the affected sample is dropped.

The legacy format omits device tags, so devices with the same profile and
variable names can collide. Use separate destinations or retain a device tag.
To convert a profile on only one input instance, also match `source`, for
example `tagpass = {profile = ["Telemetry"], source = ["controller.example.com"]}`.

This conversion matches the legacy metric format, not the old recording
control, state-save behavior, or delivery guarantees.

## Diagnostics

With `collect_status = true`, the plugin emits two additional measurements:

| Measurement | Tags | Useful fields |
| --- | --- | --- |
| `keba_datarecorder_connection` | `source` | `connected`, `auth_state`, `auth_errors`, `reconnects`, `receive_errors`, `queue_overflows`, `queue_messages`, `queue_bytes` |
| `keba_datarecorder_profile` | `source`, `profile` | `available`, `subscribed`, `schema_valid`, `state`, `rows_received`, `metrics_emitted`, `rows_rejected`, `last_sample_age_seconds` |

`available` indicates whether the configured profile is present; `subscribed`
indicates whether a subscription is established; and `schema_valid` indicates
whether the variable definitions are valid for collection. When known, `state`
reports the device's recording state, such as `recording`, `stopped`, or
`waiting`.

`metrics_emitted` counts samples submitted to Telegraf, not successful writes
to the database. `last_sample_age_seconds` measures local time since the last
sample was submitted to Telegraf; it does not measure the age of the device
timestamp. It is absent until the first sample is submitted.

Disable these metrics with `collect_status = false`; sample collection and
error reporting continue. A stopped or quiet profile is not necessarily a
connection failure.

## Delivery and troubleshooting

Delivery is best effort. A reconnect can replay samples retained by the
device, while overwritten device history, connection gaps, queue overflow, or
output-buffer overflow can cause data loss. The plugin does not deduplicate
replayed samples. Increase queue or message limits only after checking actual
profile sizes, memory use, and output throughput.

| Symptom | Check |
| --- | --- |
| Login fails | Confirm the hostname, credentials, and account access to the profile. |
| TLS verification fails | Configure the trusted device certificate with `tls_ca`; confirm the hostname matches the certificate. |
| Profile is unavailable | Check the exact profile name and whether it is available on the device. A missing profile can be retried at startup with `startup_error_behavior = "retry"`. |
| No sample metrics | Check that the profile is publishing, variable names are correct, and selected values are non-null. Review the profile diagnostic metrics. |
| Schema or selection errors | Check variable names, aliases, and supported types. Invalid selections must be corrected before startup. |
| Queue overflow or missing data | Check device history, message and queue limits, Telegraf memory, and output throughput. |
| No output with `--test` | Run Telegraf normally; service inputs may not produce output with test or once-only modes. |

[secret-stores]: ../../../docs/CONFIGURATION.md#secret-store-secrets
[startup-errors]: ../../../docs/includes/startup_error_behavior.md
[starlark]: ../../processors/starlark/README.md
[unpivot]: ../../processors/unpivot/README.md
