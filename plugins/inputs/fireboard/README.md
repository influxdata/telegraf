# Fireboard Input Plugin

This plugin gathers real-time temperature data from [fireboard][fireboard]
thermometers.

> [!NOTE]
> You will need to sign up to for the [Fireboard REST API][api] in order to use
> this plugin.

⭐ Telegraf v1.12.0
🏷️ iot
💻 all

[fireboard]: https://www.fireboard.com
[api]: https://docs.fireboard.io/reference/restapi.html

## Global configuration options <!-- @/docs/includes/plugin_config.md -->

Plugins support additional global and plugin configuration settings for tasks
such as modifying metrics, tags, and fields, creating aliases, and configuring
plugin ordering. See [CONFIGURATION.md][CONFIGURATION.md] for more details.

[CONFIGURATION.md]: ../../../docs/CONFIGURATION.md#plugins

## Configuration

```toml @sample.conf
# Read real time temps from fireboard.io servers
[[inputs.fireboard]]
  ## Specify auth token for your account
  auth_token = "invalidAuthToken"
  ## You can override the fireboard server URL if necessary
  # url = https://fireboard.io/api/v1/devices.json
  ## You can set a different http_timeout if you need to
  ## You should set a string using an number and time indicator
  ## for example "12s" for 12 seconds.
  # http_timeout = "4s"
  ## Add the probe's channel label as a "channel_name" tag on the fireboard
  ## measurement. Disabled by default because adding a tag starts new series
  ## for existing data.
  # include_channel_name = false
```

### auth_token

In lieu of requiring a username and password, this plugin requires an
authentication token that you can generate using the [Fireboard REST
API](https://docs.fireboard.io/reference/restapi.html#Authentication).

### url

While there should be no reason to override the URL, the option is available
in case Fireboard changes their site, etc.

### http_timeout

If you need to increase the HTTP timeout, you can do so here. You can set this
value in seconds. The default value is four (4) seconds.

### include_channel_name

When enabled, the `fireboard` measurement gets a `channel_name` tag holding the
probe's channel label (e.g. `Pit`). It is disabled by default because adding a
tag changes the series key, which would split existing data into new series.
The `fireboard_alert` measurement always includes `channel_name`.

## Rate Limiting

The Fireboard API enforces a **17-call / 5-minute** rate limit. Set your
collection interval accordingly:

| Interval | Calls per 5 min | Status |
|----------|-----------------|--------|
| `30s`    | 10              | ✅ Safe |
| `15s`    | 20              | ❌ Over limit |

## Metrics

All four measurements are populated from a single API call to
`/api/v1/devices.json` — no additional rate-limit cost.

Temperature values are only returned by the API while they are less than a
minute old. The API keeps returning the most recent drive and device logs long
after a device goes offline, so `fireboard_drive` and `fireboard_device` are
timestamped with the log's own creation time and are only emitted when the log
is newer than the last one emitted for that device. Drive logs typically update
about once a minute and device logs about every five minutes.

The API reports `drive_percent`, `fan_speed_target` and `vbatt_percent` as
0–1 fractions. The plugin scales them to 0–100 and rounds them to four decimal
places, which removes float noise from the multiplication without losing any of
the API's precision.

- fireboard
  - tags:
    - channel (channel number)
    - channel_name (probe label; only with `include_channel_name = true`, empty
      string if not found)
    - scale (`Celcius` or `Fahrenheit`)
    - title (name of the Fireboard device)
    - uuid (UUID of the Fireboard device)
  - fields:
    - temperature (float)

- fireboard_drive (emitted per device when a new `last_drivelog` is available)
  - tags:
    - model (device model, e.g. `FBXPD`)
    - pel_profile (active pellet profile name, e.g. `Standard Default`)
    - pel_state (pellet grill state machine, e.g. `RUNNING`, `COOLDOWN`)
    - title
    - uuid
  - fields:
    - current_temp (float)
    - drive_percent (float) — fan/auger drive output, 0–100
    - drive_type (int)
    - fan_speed_target (float) — fan speed target, 0–100
    - lid_paused (bool)
    - mode_type (int)
    - pid_error_sum (float)
    - pid_kd (float)
    - pid_kd_output (float)
    - pid_ki (float)
    - pid_ki_output (float)
    - pid_kp (float)
    - pid_kp_output (float)
    - pid_last_error (float)
    - pid_output (float) — PID controller output as a 0–1 fraction
    - power_mode (int)
    - setpoint (float) — target temperature
    - tied_channel (int) — control channel number
    - vbatt (float) — battery voltage

- fireboard_alert (emitted per alert, for channels with current temperatures)
  - tags:
    - alert_id (alert ID; a channel may have several alerts)
    - channel
    - channel_name
    - scale
    - title
    - uuid
  - fields:
    - enabled (bool)
    - temp_max (float, omitted when null)
    - temp_min (float, omitted when null)

- fireboard_device (emitted per device when a new `device_log` is available)
  - tags:
    - model
    - title
    - uuid
  - fields:
    - onboard_temp (float) — device internal temperature
    - signal_level (int) — WiFi RSSI in dBm
    - vbatt (float) — battery voltage
    - vbatt_percent (float) — battery charge, 0–100

## Example Output

```text
fireboard,channel=7,host=myhost,scale=Fahrenheit,title=pellet-grill,uuid=aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa temperature=324.5 1625400010000000000
fireboard_drive,host=myhost,model=FBXPD,pel_profile=Standard\ Default,pel_state=RUNNING,title=pellet-grill,uuid=aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa current_temp=324.5,drive_percent=42.5,drive_type=2i,fan_speed_target=42.5,lid_paused=false,mode_type=2i,pid_error_sum=120.5,pid_kd=0.005,pid_kd_output=0.002,pid_ki=0.002,pid_ki_output=0.241,pid_kp=0.01,pid_kp_output=0.005,pid_last_error=0.5,pid_output=0.425,power_mode=0i,setpoint=325,tied_channel=7i,vbatt=3 1625400005000000000
fireboard_alert,alert_id=2001,channel=7,channel_name=Pit,host=myhost,scale=Fahrenheit,title=pellet-grill,uuid=aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa enabled=true,temp_max=350 1625400010000000000
fireboard_device,host=myhost,model=FBXPD,title=pellet-grill,uuid=aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa onboard_temp=95,signal_level=-65i,vbatt=3,vbatt_percent=85 1625400001000000000
```
