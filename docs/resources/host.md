---
page_title: "virtax_host Resource - virtax"
subcategory: "Networking"
description: |-
  A DNS name served by the cluster and routed to a port of a machine.
---

# virtax_host

A virtax host: a DNS name the cluster serves, routed to a port of a machine.
Creation waits until the host is ready (the name resolves and, for `mode =
"tls"`, its certificate is issued), so the cluster needs an authoritative or
delegated DNS zone. Certificate issuance readiness applies only in TLS mode.

## Example Usage

```terraform
resource "virtax_host" "app" {
  hostname   = "app.example.com"
  machine_id = virtax_machine.web.id
  port       = 80
  mode       = "http"
  wakes      = true
}
```

## Schema

### Required

- `hostname` (String) DNS name to serve, such as `app.example.com` or `*.preview.example.com` (one wildcard label). Validated as a DNS name at plan time. Forces replacement when changed.

### Optional

- `machine_id` (String) Machine connections go to. Changing it re-points the host in place; clearing it detaches the host (`PointHost` with no target), so the name routes nowhere until a machine is set again. Detaching needs no `port` change.
- `port` (Number) Port on the machine, 1–65535 (validated at plan time). Defaults to `80`.
- `mode` (String) `http`, `tls`, or `pass`. Defaults to `http`. Forces replacement when changed.
- `wakes` (Boolean) Wake the machine when a connection arrives. Defaults to `false`. Forces replacement when changed.
- `proxy_protocol` (Boolean) Send the PROXY protocol header to the machine, so it sees the client address. Defaults to `false`. Changed in place through the cluster's `Host/ProxyProtocol` RPC, without replacement.
- `name` (String) Name of the host record. The cluster assigns one when omitted.
- `labels` (Map of String) Labels as key/value pairs.
- `tags` (List of String) Tags.

### Read-Only

- `id` (String) Host ID, e.g. `hst_…`.
- `ready` (Boolean) Whether the host is ready (name resolves and, for `mode = "tls"`, certificate issued). Refreshed on every read: it reflects the cluster now, not the state when the host was created.
- `resolves` (Boolean) Whether the hostname currently resolves to the cluster. Refreshed on every read, like `ready`.

## Import

Import a host by ID:

```shell
terraform import virtax_host.app hst_...
```
