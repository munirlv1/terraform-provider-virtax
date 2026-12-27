---
page_title: "virtax_point Data Source - virtax"
description: |-
  Look up an existing virtax point by id or name.
---

# virtax_point

Look up an existing virtax point by `id` or `name`. Give exactly one.

## Example Usage

```terraform
data "virtax_point" "snap" {
  name = "before-upgrade"
}

output "snap_machine" {
  value = data.virtax_point.snap.machine_id
}
```

## Schema

### Optional

- `id` (String) Point ID. Give this or `name`.
- `name` (String) Point name to match. Give this or `id`. If more than one point has the name, the lookup fails and asks for the `id`.

### Read-Only

- `machine_id` (String) Machine the point was captured from.
- `ready` (Boolean) Whether the point is ready.
- `labels` (Map of String) Labels.
- `tags` (List of String) Tags.
