# Proxmox Input Plugin

This plugin gathers metrics about containers and VMs running on a
[Proxmox][proxmox] instance and, optionally, about the storages of the node
using the Proxmox API.

⭐ Telegraf v1.16.0
🏷️ server
💻 all

[proxmox]: https://www.proxmox.com

## Global configuration options <!-- @/docs/includes/plugin_config.md -->

Plugins support additional global and plugin configuration settings for tasks
such as modifying metrics, tags, and fields, creating aliases, and configuring
plugin ordering. See [CONFIGURATION.md][CONFIGURATION.md] for more details.

[CONFIGURATION.md]: ../../../docs/CONFIGURATION.md#plugins

## Configuration

```toml @sample.conf
# Provides metrics from Proxmox nodes (Proxmox Virtual Environment > 6.2).
[[inputs.proxmox]]
  ## API connection configuration. The API token was introduced in Proxmox v6.2.
  ## Required permissions for user and token: PVEAuditor role on /.
  base_url = "https://localhost:8006/api2/json"
  api_token = "USER@REALM!TOKENID=UUID"

  ## Node name, defaults to OS hostname
  ## Unless Telegraf is on the same host as Proxmox, setting this is required.
  # node_name = ""

  ## Information to collect; available options are:
  ##   vms     - statistics of the containers and VMs on the node
  ##   storage - state and usage of the storages available on the node
  # collect = ["vms"]

  ## Additional tags of the VM stats data to add as a tag
  ## Supported values are "vmid" and "status"
  # additional_vmstats_tags = []

  ## Optional TLS Config
  # tls_ca = "/etc/telegraf/ca.pem"
  # tls_cert = "/etc/telegraf/cert.pem"
  # tls_key = "/etc/telegraf/key.pem"
  ## Use TLS but skip chain & host verification
  # insecure_skip_verify = false

  ## HTTP response timeout (default: 5s)
  # response_timeout = "5s"
```

### Permissions

The plugin will need to have access to the Proxmox API. In Proxmox API tokens
are a subset of the corresponding user. This means an API token cannot execute
commands that the user cannot either.

For Telegraf, an API token and user must be provided with at least the
PVEAuditor role on /. Below is an example of creating a telegraf user and token
and then ensuring the user and token have the correct role:

```s
## Create a influx user with PVEAuditor role
pveum user add influx@pve
pveum acl modify / -role PVEAuditor -user influx@pve
## Create a token with the PVEAuditor role
pveum user token add influx@pve monitoring -privsep 1
pveum acl modify / -role PVEAuditor -token 'influx@pve!monitoring'
```

See this [Proxmox docs example][docs] for further details.

[docs]: https://pve.proxmox.com/wiki/User_Management#_limited_api_token_for_monitoring

## Metrics

- proxmox
  - tags:
    - node_fqdn - FQDN of the node telegraf is running on
    - vm_name - Name of the VM/container
    - vm_fqdn - FQDN of the VM/container
    - vm_type - Type of the VM/container (lxc, qemu)
    - vm_id - ID of the VM/container
  - fields:
    - status
    - uptime
    - cpuload
    - mem_used
    - mem_total
    - mem_free
    - mem_used_percentage
    - swap_used
    - swap_total
    - swap_free
    - swap_used_percentage
    - disk_used
    - disk_total
    - disk_free
    - disk_used_percentage
    - disk_read_bytes
    - disk_write_bytes
    - net_in_bytes
    - net_out_bytes

With `storage` in the `collect` setting, the plugin also reports the following
metric for each storage available on the node. Disabled storages and storages
restricted to other nodes are skipped.

- proxmox_storage
  - tags:
    - node_fqdn - FQDN of the queried node
    - storage - Name of the storage
    - type - Type of the storage (e.g. dir, lvmthin, zfspool, rbd)
    - shared - Whether the storage is shared between nodes (true, false)
  - fields:
    - active (boolean, whether the storage is accessible)
    - used (integer, bytes)
    - total (integer, bytes)
    - free (integer, bytes, space available for use)
    - used_percentage (float, percent)

The usage fields are omitted if Proxmox does not report a size, e.g. for
inactive storages. The `free` value can be less than `total - used` as
filesystems might reserve space.

A shared storage is reported by every node it is available on. When querying
multiple nodes of a cluster, count storages with `shared=true` only once per
`storage`.

> [!NOTE]
> Proxmox only lists storages the user and token have the `Datastore.Audit`
> privilege for, which is part of the PVEAuditor role. Without the privilege
> there is neither a metric nor an error.

## Example Output

```text
proxmox,host=pxnode,node_fqdn=pxnode.example.com,vm_fqdn=vm1.example.com,vm_id=112,vm_name=vm1,vm_type=lxc cpuload=0.147998116735236,disk_free=4461129728i,disk_total=5217320960i,disk_used=756191232i,disk_used_percentage=14,disk_read_bytes=8604417024i,disk_write_bytes=2481549824i,net_in_bytes=1469711887i,net_out_bytes=58448585i,mem_free=1046827008i,mem_total=1073741824i,mem_used=26914816i,mem_used_percentage=2,status="running",swap_free=536698880i,swap_total=536870912i,swap_used=172032i,swap_used_percentage=0,uptime=1643793i 1595457277000000000
proxmox_storage,host=pxnode,node_fqdn=pxnode.example.com,shared=false,storage=local,type=dir active=true,free=20802076672i,total=27194789888i,used=4985315328i,used_percentage=18.331876615085836 1595457277000000000
```
