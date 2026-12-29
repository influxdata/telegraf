# Journald Input Plugin

This service plugin reads log entries from the systemd journal by running
`journalctl --output=json --follow`. Each journal entry becomes one metric
whose schema is close to the [syslog input][syslog].

⭐ Telegraf v1.42.0
🏷️ logging, system
💻 linux

[syslog]: /plugins/inputs/syslog

## Service Input <!-- @/docs/includes/service_input.md -->

This plugin is a service input. Normal plugins gather metrics determined by the
interval setting. Service plugins start a service to listen and wait for
metrics or events to occur. Service plugins have two key differences from
normal plugins:

1. The global or plugin specific `interval` setting may not apply
2. The CLI options of `--test`, `--test-wait`, and `--once` may not produce
   output for this plugin

## Tracking metric support <!-- @/docs/includes/plugin_tracking_metrics.md -->

This plugin supports [tracking metrics][METRICS.md], which allows the plugin
to be notified when metrics have been delivered to all outputs, enabling proper
acknowledgment back to the source.

[METRICS.md]: ../../../docs/METRICS.md#tracking-metrics

## Startup error behavior options <!-- @/docs/includes/startup_error_behavior.md -->

In addition to the plugin-specific and global configuration settings the plugin
supports options for specifying the behavior when experiencing startup errors
using the `startup_error_behavior` setting. Available values are:

- `error`:  Telegraf with stop and exit in case of startup errors. This is the
            default behavior.
- `ignore`: Telegraf will ignore startup errors for this plugin and disables it
            but continues processing for all other plugins.
- `retry`:  Telegraf will try to startup the plugin in every gather or write
            cycle in case of startup errors. The plugin is disabled until
            the startup succeeds.
- `probe`:  Telegraf will probe the plugin's function (if possible) and disables
            the plugin in case probing fails. If the plugin does not support
            probing, Telegraf will behave as if `ignore` was set instead.

## Global configuration options <!-- @/docs/includes/plugin_config.md -->

Plugins support additional global and plugin configuration settings for tasks
such as modifying metrics, tags, and fields, creating aliases, and configuring
plugin ordering. See [CONFIGURATION.md][CONFIGURATION.md] for more details.

[CONFIGURATION.md]: ../../../docs/CONFIGURATION.md#plugins

## Configuration

```toml @sample.conf
# Read systemd journal entries
[[inputs.journald]]
  ## Path to the journalctl binary. Looked up in PATH when empty.
  # path = "journalctl"

  ## Where to start when no persisted cursor is available.
  ##   end        -- only entries that arrive after the plugin starts
  ##   beginning  -- all entries stored in the journal
  # seek = "end"

  ## Show only entries for the specified systemd units (journalctl --unit).
  # units = []

  ## Show only entries for the specified user units (journalctl --user-unit).
  # user_units = []

  ## Show only entries with the specified priority or priority range
  ## (journalctl --priority), for example "info" or "warning..emerg".
  # priority = ""

  ## Additional journalctl match arguments, for example "_UID=1000".
  # matches = []

  ## Maximum number of journal entries that have been read but not yet
  ## acknowledged by the outputs. The persisted cursor advances only after
  ## successful delivery.
  # max_undelivered_messages = 1000
```

The plugin stores the journal cursor after an entry has been delivered to all
outputs. To resume from that cursor after a restart, set the agent `statefile`
option. Without a saved cursor the plugin starts at the end of the journal
unless `seek` is set to `beginning`.

Telegraf must be allowed to read the journal. On most systems this means adding
the Telegraf user to the `systemd-journal` group.

## Metrics

- journald
  - tags
    - hostname (`_HOSTNAME`)
    - unit (`_SYSTEMD_UNIT` or `_SYSTEMD_USER_UNIT`)
    - appname (`SYSLOG_IDENTIFIER`)
    - severity (name of `PRIORITY`)
    - facility (name of `SYSLOG_FACILITY`)
  - fields
    - message (`MESSAGE`)
    - timestamp (`__REALTIME_TIMESTAMP` as Unix nanoseconds)
    - severity_code (integer)
    - facility_code (integer)
    - pid (`_PID`)
    - uid (`_UID`)
    - gid (`_GID`)
  - timestamp: the journal realtime timestamp

## Example Output

```text
journald,appname=nginx,facility=daemon,hostname=web1,severity=info,unit=nginx.service facility_code=3i,gid=33i,message="service started",pid=4242i,severity_code=6i,timestamp=1700000000123456000i,uid=33i 1700000000123456000
```
