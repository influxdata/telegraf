# Apache Iggy Output Plugin

This plugin writes metrics to [Apache Iggy][iggy] topics in one of the supported
[data formats][data_formats]. Each metric is one message.

⭐ Telegraf v1.42.0
🏷️ messaging
💻 all

[iggy]: https://iggy.apache.org
[data_formats]: /docs/DATA_FORMATS_OUTPUT.md

## Global configuration options <!-- @/docs/includes/plugin_config.md -->

Plugins support additional global and plugin configuration settings for tasks
such as modifying metrics, tags, and fields, creating aliases, and configuring
plugin ordering. See [CONFIGURATION.md][CONFIGURATION.md] for more details.

[CONFIGURATION.md]: ../../../docs/CONFIGURATION.md#plugins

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

## Secret store support

This plugin supports secrets from secret stores for the `username`, `password`
and `token` option. See the [secret store documentation][SECRETSTORE] for more
details on how to use them.

[SECRETSTORE]: ../../../docs/CONFIGURATION.md#secret-store-secrets

## Configuration

```toml @sample.conf
# Send metrics to an Apache Iggy topic
[[outputs.iggy]]
  ## Address of the TCP listener of the Iggy server
  address = "localhost:8090"

  ## User to sign in with
  username = "iggy"
  password = "iggy"

  ## Personal access token to sign in with instead of a user
  # token = ""

  ## Optional TLS Config
  # tls_enable = false
  ## CA certificate, the CAs of the system are used by default
  # tls_ca = "/etc/telegraf/ca.pem"
  ## Name to check the certificate against, the host of the address by default
  # tls_server_name = ""
  ## Use TLS but accept any certificate
  # insecure_skip_verify = false

  ## Stream that holds the topic
  # stream = "telegraf"

  ## Create the stream and the topic when they are missing
  # create_topics = true
  ## Partition count of a topic that the plugin creates
  # partitions = 1

  ## Topic to send to
  topic = "telegraf"

  ## Tag that holds the topic of a metric, metrics without it go to "topic"
  # topic_tag = ""

  ## Tag that holds the partition key of a metric. Metrics with the same key go
  ## to the same partition. The server chooses the partition without a key.
  # routing_tag = ""

  ## Time to wait for the server when connecting and writing
  # timeout = "5s"

  ## Data format to output.
  ## Each data format has its own unique set of configuration options, read
  ## more about them here:
  ## https://github.com/influxdata/telegraf/blob/master/docs/DATA_FORMATS_OUTPUT.md
  data_format = "influx"
```

## Delivery

Telegraf keeps the metrics of a failed write and sends them again. When a reply
from the server is lost, this can write the same metrics twice.

A metric is dropped when its topic or partition key is longer than 255 bytes.
