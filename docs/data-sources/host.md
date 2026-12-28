---
page_title: "virtax_host Data Source - virtax"
subcategory: "Networking"
description: |-
  Look up an existing virtax host by id or name.
---

# virtax_host

Look up an existing virtax host by `id` or `name`. Give exactly one.

## Example Usage

```terraform
data "virtax_host" "app" {
  name = "app"
}

output "app_hostname" {
  value = data.virtax_host.app.hostname
}

output "app_ready" {
  value = data.virtax_host.app.ready
}
```

## Schema

### Optional

- `id` (String) Host ID. Give this or `name`.
- `name` (String) Host name to match. Give this or `id`. If more than one host has the name, the lookup fails and asks for the `id`.

### Read-Only

- `hostname` (String) DNS name the cluster serves.
- `mode` (String) `http`, `tls`, or `pass`.
- `machine_id` (String) Machine connections go to, null while the host is detached.
- `port` (Number) Port on the machine, null while the host is detached.
- `ready` (Boolean) Whether the host is ready: the name resolves and, for `mode = "tls"`, a certificate is issued.
- `resolves` (Boolean) Whether the hostname currently resolves to the cluster.
- `wakes` (Boolean) Whether a connection to the host wakes a hibernated machine.
- `proxy_protocol` (Boolean) Whether connections are sent to the machine with a PROXY protocol header.
- `labels` (Map of String) Labels.
- `tags` (List of String) Tags.
