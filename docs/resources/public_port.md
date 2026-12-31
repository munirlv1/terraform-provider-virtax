---
page_title: "virtax_public_port Resource - virtax"
subcategory: "Networking"
description: |-
  A public port allocated from a cluster port range and routed to a machine's net port.
---

# virtax_public_port

A public port (port forward) allocated from a cluster port range and routed to
a machine's net port. Release on destroy returns the port to its range.

## Example Usage

```terraform
resource "virtax_public_port" "http" {
  name        = "web"
  range       = "ports"
  protocol    = "tcp"
  machine_id  = virtax_machine.web.id
  net         = "net0"
  target_port = 80

  # Optional: restrict who may reach the port. Empty allows everyone, as
  # does leaving from out entirely.
  from = ["203.0.113.0/24"]

  labels = { service = "web" }
}
```

## Schema

### Required

- `range` (String) Name of the cluster's port range, e.g. from `vx range list`. Forces replacement when changed.

### Optional

- `protocol` (String) `tcp` or `udp`. Defaults to `tcp`. Forces replacement when changed.
- `address` (String) Outside address in the range. Omit to have the cluster pick one; an empty string is rejected at plan time, or at apply when the value was not known at plan and resolves to empty. Forces replacement when changed.
- `port` (Number) Outside port. Omit to have the cluster allocate a free port from the range. Changing it forces replacement.
- `machine_id` (String) Machine the port routes to. Changing it re-points in place; clearing it detaches the port (it routes nowhere) while `net` and `target_port` keep their values, so a targetless port plans clean.
- `net` (String) Net device name on the machine. Defaults to `net0`.
- `target_port` (Number) Port inside the machine, 1–65535. Defaults to `80`.
- `from` (List of String) Address blocks allowed to reach the port; empty means everyone, as does omitting from. The unset shape is the empty list: a configuration that omits from over a narrowed state clears the list back to everyone on the next apply. The change is ordered against a re-point by its direction: a narrowing (a list over an empty or unset state, or blocks the plan drops) lands while the port still points at the old machine, and a widening (the clear back to everyone, or added blocks) lands after the re-point — so the old list never fronts the new target and the new list never fronts the old one.
- `name` (String) Name of the port. The cluster assigns one when omitted.
- `labels` (Map of String) Labels as key/value pairs.
- `tags` (List of String) Tags.

### Read-Only

- `id` (String) Public port ID, e.g. `prt_…`.

## Import

Import a public port by ID or by name:

```shell
terraform import virtax_public_port.http prt_...
terraform import virtax_public_port.http web
```

A name shared by more than one public port is refused; use the ID.
