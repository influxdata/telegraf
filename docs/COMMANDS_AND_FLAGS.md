<!-- markdownlint-disable MD012 MD013 MD025 MD034 MD040 -->

# NAME

telegraf - The plugin-driven server agent for collecting & reporting metrics.

# SYNOPSIS

telegraf

```
[--aggregator-filter]=[value]
[--config-directory]=[value]
[--config-url-retry-attempts]=[value]
[--config-url-watch-interval]=[value]
[--config]=[value]
[--console]
[--debug]
[--deprecation-list]
[--input-filter]=[value]
[--input-list]
[--non-strict-env-handling]
[--old-env-behavior]
[--once]
[--output-filter]=[value]
[--output-list]
[--password]=[value]
[--pidfile]=[value]
[--plugin-directory]=[value]
[--pprof-addr]=[value]
[--print-plugin-config-source]
[--processor-filter]=[value]
[--quiet]
[--sample-config]
[--secretstore-filter]=[value]
[--section-filter]=[value]
[--select]=[value]
[--service-auto-restart]
[--service-display-name]=[value]
[--service-name]=[value]
[--service-restart-delay]=[value]
[--service]=[value]
[--strict-env-handling]
[--test-wait]=[value]
[--test]
[--unprotected]
[--usage]=[value]
[--version]
[--watch-config]=[value]
[--watch-debounce-interval]=[value]
[--watch-interval]=[value]
```

# DESCRIPTION

Use `telegraf help` (alias `telegraf h`) to list commands.
Pass `--help` or `-h` after any command to see its usage.
The service command and service-related flags are Windows only.

**Usage**:

```
telegraf [GLOBAL OPTIONS] command [COMMAND OPTIONS] [ARGUMENTS...]
```

# GLOBAL OPTIONS

**--aggregator-filter**="": filter the aggregators to enable, separator is ':'

**--config**="": configuration file to load

**--config-directory**="": directory containing additional *.conf files

**--config-url-retry-attempts**="": Number of attempts to obtain a remote configuration via a URL during startup. Set to -1 for unlimited attempts. (default: 3)

**--config-url-watch-interval**="": Time duration to check for updates to URL based configuration files (default: disabled)

**--console**: run as console application (windows only)

**--debug**: turn on debug logging

**--deprecation-list**: print all deprecated plugins or plugin options

**--input-filter**="": filter the inputs to enable, separator is ':'

**--input-list**: print available input plugins

**--non-strict-env-handling**: allow unsafe non-strict handling of environment variables to replace non-string settings

**--old-env-behavior**: switch back to pre v1.27 environment replacement behavior

**--once**: run one gather and exit

**--output-filter**="": filter the outputs to enable, separator is ':'

**--output-list**: print available output plugins

**--password**="": password to unlock secret stores

**--pidfile**="": file to write our pid to

**--plugin-directory**="": DEPRECATED: path to directory containing external plugins

**--pprof-addr**="": pprof host/IP and port to listen on (e.g. 'localhost:6060')

**--print-plugin-config-source**: print the source for a given plugin

**--processor-filter**="": filter the processors to enable, separator is ':'

**--quiet**: run in quiet mode

**--sample-config**: DEPRECATED: print out full sample configuration

**--secretstore-filter**="": filter the secret stores to enable, separator is ':'

**--section-filter**="": filter the sections to print, separator is ':'. Valid values are 'agent', 'global_tags', 'outputs', 'processors', 'aggregators' and 'inputs'

**--select**="": enable only plugins with labels matching the given key-value selection. If no selectors are provided, all plugins are enabled. Multiple key-value pairs in an option will be combined by AND, multiple options are combined by OR. Key and value are separated by an equal sign, multiple pairs are separated by semi-colon, values do accept wildcards.

**--service**="": operate on the service (windows only)

**--service-auto-restart**: auto restart service on failure (windows only)

**--service-display-name**="": service display name (windows only) (default: "Telegraf Data Collector Service")

**--service-name**="": service name (windows only) (default: "telegraf")

**--service-restart-delay**="": duration for delaying the Windows service restart on failure (default: "5m")

**--strict-env-handling**: enforces strict and secure handling of environment variables; will not work with non-string settings

**--test**: enable test mode: gather metrics, print them out, and exit. Note: Test mode only runs inputs, processors, and aggregators, but not outputs

**--test-wait**="": wait up to this many seconds for service inputs to complete in test mode (default: 0)

**--unprotected**: do not protect secrets in memory

**--usage**="": print usage for a plugin, ie, 'telegraf --usage mysql'

**--version**: DEPRECATED: display the version and exit

**--watch-config**="": monitoring config changes [notify, poll] of --config and --config-directory options or the default locations if none is specified. Notify supports linux, *bsd, and macOS. Poll is required for Windows and checks every 250ms.

**--watch-debounce-interval**="": Time duration to wait after a config change before reloading (default: 0s)

**--watch-interval**="": Time duration to check for updates to config files specified by --config and --config-directory options or the default locations if none is specified. Use with '--watch-config poll' (default: disabled)


# COMMANDS

## version

print current version to stdout

## config

commands for generating and migrating configurations

**--aggregator-filter**="": filter the aggregators to enable, separator is ':'

**--config**="": configuration file to load

**--config-directory**="": directory containing additional *.conf files

**--input-filter**="": filter the inputs to enable, separator is ':'

**--non-strict-env-handling**: allow unsafe non-strict handling of environment variables to replace non-string settings

**--output-filter**="": filter the outputs to enable, separator is ':'

**--processor-filter**="": filter the processors to enable, separator is ':'

**--secretstore-filter**="": filter the secret stores to enable, separator is ':'

**--section-filter**="": filter the sections to print, separator is ':'. Valid values are 'agent', 'global_tags', 'outputs', 'processors', 'aggregators' and 'inputs'

**--strict-env-handling**: enforces strict and secure handling of environment variables; will not work with non-string settings

### check

check configuration file(s) for issues

The 'check' command reads the configuration files specified via '--config' or
'--config-directory' and tries to initialize, but not start, the plugins.
Syntax and semantic errors detectable without starting the plugins will
be reported.
If no configuration file is explicitly specified the command reads the
default locations and uses those configuration files.

To check the file 'mysettings.conf' use

> telegraf config check --config mysettings.conf

**--aggregator-filter**="": filter the aggregators to enable, separator is ':'

**--config**="": configuration file to load

**--config-directory**="": directory containing additional *.conf files

**--input-filter**="": filter the inputs to enable, separator is ':'

**--non-strict-env-handling**: allow unsafe non-strict handling of environment variables to replace non-string settings

**--output-filter**="": filter the outputs to enable, separator is ':'

**--processor-filter**="": filter the processors to enable, separator is ':'

**--secretstore-filter**="": filter the secret stores to enable, separator is ':'

**--section-filter**="": filter the sections to print, separator is ':'. Valid values are 'agent', 'global_tags', 'outputs', 'processors', 'aggregators' and 'inputs'

**--strict-env-handling**: enforces strict and secure handling of environment variables; will not work with non-string settings

### create

create a full sample configuration and show it

The 'create' produces a full configuration containing all plugins as an example
and shows it on the console. You may apply 'section' or 'plugin' filtering
to reduce the output to the plugins you need

Create the full configuration

> telegraf config create

To produce a configuration only containing a Modbus input plugin and an
InfluxDB v2 output plugin use

> telegraf config create --section-filter "inputs:outputs" --input-filter "modbus" --output-filter "influxdb_v2"

**--aggregator-filter**="": filter the aggregators to enable, separator is ':'

**--config**="": configuration file to load

**--config-directory**="": directory containing additional *.conf files

**--input-filter**="": filter the inputs to enable, separator is ':'

**--non-strict-env-handling**: allow unsafe non-strict handling of environment variables to replace non-string settings

**--output-filter**="": filter the outputs to enable, separator is ':'

**--processor-filter**="": filter the processors to enable, separator is ':'

**--secretstore-filter**="": filter the secret stores to enable, separator is ':'

**--section-filter**="": filter the sections to print, separator is ':'. Valid values are 'agent', 'global_tags', 'outputs', 'processors', 'aggregators' and 'inputs'

**--strict-env-handling**: enforces strict and secure handling of environment variables; will not work with non-string settings

### migrate

migrate deprecated plugins and options of the configuration(s)

The 'migrate' command reads the configuration files specified via '--config' or
'--config-directory' and tries to migrate plugins or options that are currently
deprecated using the recommended replacements. If no configuration file is
explicitly specified the command reads the default locations and uses those
configuration files. Migrated files are stored with a '.migrated' suffix at the
location of the  inputs. If you are migrating remote configurations the migrated
configurations is stored in the current directory using the filename of the URL
with a '.migrated' suffix.
It is highly recommended to test those migrated configurations before using
those files unattended!

To migrate the file 'mysettings.conf' use

> telegraf config migrate --config mysettings.conf

**--aggregator-filter**="": filter the aggregators to enable, separator is ':'

**--config**="": configuration file to load

**--config-directory**="": directory containing additional *.conf files

**--force**: forces overwriting of an existing migration file

**--input-filter**="": filter the inputs to enable, separator is ':'

**--non-strict-env-handling**: allow unsafe non-strict handling of environment variables to replace non-string settings

**--output-filter**="": filter the outputs to enable, separator is ':'

**--processor-filter**="": filter the processors to enable, separator is ':'

**--secretstore-filter**="": filter the secret stores to enable, separator is ':'

**--section-filter**="": filter the sections to print, separator is ':'. Valid values are 'agent', 'global_tags', 'outputs', 'processors', 'aggregators' and 'inputs'

**--strict-env-handling**: enforces strict and secure handling of environment variables; will not work with non-string settings

## secrets

commands for listing, adding and removing secrets on all known secret stores

### list

list known secrets and secret stores

`telegraf secrets list [secret store ID]...[secret store ID]`

The 'list' command requires passing in your configuration file
containing the secret store definitions you want to access. To get a
list of available secret store plugins, please have a look at
https://github.com/influxdata/telegraf/tree/master/plugins/secretstores.

For help on how to define secret stores, check the documentation of the
different plugins.

Assuming you use the default configuration file location, you can run
the following command to list the keys of all known secrets in ALL
available stores

> telegraf secrets list

To get the keys of all known secrets in a particular store, you can run

> telegraf secrets list mystore

To also reveal the actual secret, i.e. the value, you can pass the
'--reveal-secret' flag.

**--reveal-secret**: also print the secret value

### get

retrieves value of given secret from given store

`telegraf secrets get <secret store ID> <secret key>`

The 'get' command requires passing in your configuration file
containing the secret store definitions you want to access. To get a
list of available secret store plugins, please have a look at
https://github.com/influxdata/telegraf/tree/master/plugins/secretstores.
and use the 'secrets list' command to get the IDs of available stores and
key(s) of available secrets.

For help on how to define secret stores, check the documentation of the
different plugins.

Assuming you use the default configuration file location, you can run
the following command to retrieve a secret from a secret store
available stores

> telegraf secrets get mystore mysecretkey

This will fetch the secret with the key 'mysecretkey' from the secret store
with the ID 'mystore'.

### set

create or modify a secret in the given store

`telegraf secrets set <secret store ID> <secret key>`

The 'set' command requires passing in your configuration file
containing the secret store definitions you want to access. To get a
list of available secret store plugins, please have a look at
https://github.com/influxdata/telegraf/tree/master/plugins/secretstores.
and use the 'secrets list' command to get the IDs of available stores and keys.

For help on how to define secret stores, check the documentation of the
different plugins.

Assuming you use the default configuration file location, you can run
the following command to create a secret in anm available secret store

> telegraf secrets set mystore mysecretkey mysecretvalue

This will create a secret with the key 'mysecretkey' in the secret store
with the ID 'mystore' with the value being set to 'mysecretvalue'. If a
secret with that key ('mysecretkey') already existed in that store, its
value will be modified.

When you leave out the value of the secret like

> telegraf secrets set mystore mysecretkey

you will be prompted to enter the value of the secret.

### remove

remove a secret from the given store

`telegraf secrets remove <secret store ID> <secret key>`

The 'remove' command requires passing in your configuration file
containing the secret store definitions you want to access. To get a
list of available secret store plugins, please have a look at
https://github.com/influxdata/telegraf/tree/master/plugins/secretstores.
and use the 'secrets list' command to get the IDs of available stores and keys.

For help on how to define secret stores, check the documentation of the
different plugins.

Assuming you use the default configuration file location, you can run
the following command to remove a secret from an available secret store

> telegraf secrets remove mystore mysecretkey

This will remove the secret with the key 'mysecretkey' from the secret
store with the ID 'mystore'. Removing a key that does not exist in that
store results in an error.

## plugins

commands for printing available plugins

**--deprecated**: print only deprecated plugins

### inputs

Print available input plugins

**--deprecated**: print only deprecated plugins

### outputs

Print available output plugins

**--deprecated**: print only deprecated plugins

### processors

Print available processor plugins

**--deprecated**: print only deprecated plugins

### aggregators

Print available aggregator plugins

**--deprecated**: print only deprecated plugins

### secretstores

Print available secretstore plugins

**--deprecated**: print only deprecated plugins

### parsers

Print available parser plugins

**--deprecated**: print only deprecated plugins

### serializers

Print available serializer plugins

**--deprecated**: print only deprecated plugins

## service

commands for operate on the Windows service

### install

install Telegraf as a Windows service

The 'install' command with create a Windows service for automatically starting
Telegraf with the specified configuration and service parameters. If no
configuration(s) is specified the service will use the default locations
when starting, i.e. the file or URL in the TELEGRAF_CONFIG_PATH environment
variable if set, or the file "C:\Program Files\Telegraf\telegraf.conf" and
the directory "C:\Program Files\Telegraf\telegraf.d" otherwise.

To install Telegraf as a service use

> telegraf service install

In case you are planning to start multiple Telegraf instances as a service,
you must use distinctive service-names for each instance. To install two
services with different configurations use

> telegraf --config "C:\Program Files\Telegraf\telegraf-machine.conf" --service-name telegraf-machine service install
> telegraf --config "C:\Program Files\Telegraf\telegraf-service.conf" --service-name telegraf-service service install

**--auto-restart**: enable automatic service restart on failure

**--display-name**="": service name as displayed in the service manager (default: "Telegraf Data Collector Service")

**--restart-delay**="": duration for delaying the service restart on failure (default: "5m")

### uninstall

remove the Telegraf Windows service

The 'uninstall' command removes the Telegraf service with the given name. To
remove a service use

> telegraf service uninstall

In case you specified a custom service-name during install use

> telegraf --service-name telegraf-machine service uninstall

### start

start the Telegraf Windows service

The 'start' command triggers the start of the Windows service with the given
name. To start the service either use the Windows service manager or run

> telegraf service start

In case you specified a custom service-name during install use

> telegraf --service-name telegraf-machine service start

### stop

stop the Telegraf Windows service

The 'stop' command triggers the stop of the Windows service with the given
name and will wait until the service is actually stopped. To stop the service
either use the Windows service manager or run

> telegraf service stop

In case you specified a custom service-name during install use

> telegraf --service-name telegraf-machine service stop

### status

query the Telegraf Windows service status

The 'status' command queries the current state of the Windows service with the
given name. To query the service either check the Windows service manager or run

> telegraf service status

In case you specified a custom service-name during install use

> telegraf --service-name telegraf-machine service status
