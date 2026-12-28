---
page_title: "virtax_point Data Source - virtax"
subcategory: "Machines"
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
- `boot_disk` (String) The point's own (frozen) boot disk. Copy it (`copy_of`) for a fork's boot disk: from 0.1.22 a fork refuses a boot disk that does not descend from the point's disk.
- `ready` (Boolean) Whether the point is ready.
- `doubtful` (String) Why what the point holds cannot be vouched for (virtax rules 5), null while it can. From rules 13 a doubtful point is put to no new use: forking a machine from it is refused by the cluster.
- `labels` (Map of String) Labels.
- `tags` (List of String) Tags.
