---
page_title: "virtax_public_port Data Source - virtax"
subcategory: "Networking"
description: |-
  Look up an existing virtax public port by id or name.
---

# virtax_public_port

Look up an existing virtax public port by `id` or `name`. Give exactly one.

## Example Usage

```terraform
data "virtax_public_port" "web" {
  name = "web"
}

output "web_address" {
  value = "${data.virtax_public_port.web.address}:${data.virtax_public_port.web.port}"
}
```

## Schema

### Optional

- `id` (String) Public port ID. Give this or `name`.
- `name` (String) Public port name to match. Give this or `id`. If more than one public port has the name, the lookup fails and asks for the `id`.

### Read-Only

- `range` (String) Name of the cluster port range the port was allocated from.
- `protocol` (String) `tcp` or `udp`.
- `address` (String) Outside address in the range.
- `port` (Number) Outside port.
- `machine_id` (String) Machine the port routes to, null while the port is detached (routes nowhere).
- `net` (String) Net device on the machine the port routes to, null while the port is detached.
- `target_port` (Number) Port inside the machine, null while the port is detached.
- `from` (List of String) Address blocks allowed to reach the port; empty means everyone, as does omitting from.
- `labels` (Map of String) Labels.
- `tags` (List of String) Tags.
