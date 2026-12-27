---
page_title: "virtax_network Data Source - virtax"
subcategory: "Networking"
description: |-
  Look up an existing virtax network by id or name.
---

# virtax_network

Look up an existing virtax network by `id` or `name`. Give exactly one.

## Example Usage

```terraform
data "virtax_network" "app" {
  name = "app"
}

output "app_cidr" {
  value = data.virtax_network.app.range
}
```

## Schema

### Optional

- `id` (String) Network ID. Give this or `name`.
- `name` (String) Network name to match. Give this or `id`. If more than one network has the name, the lookup fails and asks for the `id`.

### Read-Only

- `range` (String) IPv4 block net devices on this network are addressed from.
- `labels` (Map of String) Labels.
- `tags` (List of String) Tags.
