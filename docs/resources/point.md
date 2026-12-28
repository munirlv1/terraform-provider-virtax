---
page_title: "virtax_point Resource - virtax"
subcategory: "Machines"
description: |-
  A point captured from a machine: memory and disks marked together, ready to fork new machines from.
---

# virtax_point

A point captured from a machine: memory and disks marked together, ready to
fork new machines from (use `virtax_machine.point_id`). Creation waits until
the point is ready.

## Example Usage

```terraform
resource "virtax_point" "snap" {
  name       = "before-upgrade"
  machine_id = virtax_machine.web.id
  labels     = { purpose = "rollback" }
}
```

## Schema

### Required

- `machine_id` (String) Machine to capture. It must be running, paused, or hibernated. Forces replacement when changed.

### Optional

- `name` (String) Name of the point. The cluster assigns one when omitted.
- `pinned` (Boolean) Keep the point on every worker of its architecture (`Point/Pin`), so a fork starts without moving first. Defaults to `false`; toggling is an in-place update.
- `labels` (Map of String) Labels as key/value pairs. A point captured from a labeled machine inherits its labels; keep them by leaving this unset.
- `tags` (List of String) Tags, kept when omitted.

### Read-Only

- `id` (String) Point ID, e.g. `pnt_…`.
- `boot_disk` (String) The point's own (frozen) boot disk. Copy it (`copy_of`) for a fork's boot disk: from 0.1.22 a fork refuses a boot disk that does not descend from the point's disk.
- `ready` (Boolean) Whether the point is ready.
- `doubtful` (String) Why what the point holds cannot be vouched for (virtax rules 5), null while it can. From rules 13 a doubtful point is put to no new use: forking a machine from it is refused by the cluster. Refreshed on every read.

## Import

Import a point by ID or by name:

```shell
terraform import virtax_point.snap pnt_...
terraform import virtax_point.snap before-upgrade
```

A name shared by more than one point is refused; use the ID.
