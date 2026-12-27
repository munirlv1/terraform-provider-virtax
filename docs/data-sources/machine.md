---
page_title: "virtax_machine Data Source - virtax"
subcategory: "Machines"
description: |-
  Look up an existing virtax machine by id or name.
---

# virtax_machine

Look up an existing virtax machine by `id` or `name`. Give exactly one.

## Example Usage

```terraform
data "virtax_machine" "web" {
  name = "web"
}

output "web_ip" {
  value = data.virtax_machine.web.ip_address
}

output "web_phase" {
  value = data.virtax_machine.web.phase
}
```

## Schema

### Optional

- `id` (String) Machine ID. Give this or `name`.
- `name` (String) Machine name to match. Give this or `id`. If more than one machine has the name, the lookup fails and asks for the `id`.

### Read-Only

- `disk_id` (String) Boot disk ID.
- `point_id` (String) Point the machine was forked from, when the API still reports it.
- `kind` (String) `oci` or `efi`.
- `cpus` (Number) Processors.
- `memory_bytes` (Number) Memory in bytes.
- `network_id` (String) Network of the first net device.
- `phase` (String) `stopped`, `running`, `paused`, or `hibernated`.
- `on` (String) Worker node the machine is placed on.
- `ip_address` (String) Address of the first net device, when assigned.
- `labels` (Map of String) Labels.
- `tags` (List of String) Tags.
