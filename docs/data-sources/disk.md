---
page_title: "virtax_disk Data Source - virtax"
subcategory: "Storage"
description: |-
  Look up an existing virtax disk by id or name.
---

# virtax_disk

Look up an existing virtax disk by `id` or `name`. Give exactly one.

## Example Usage

```terraform
data "virtax_disk" "boot" {
  id = "dsk_..."
}

output "boot_size" {
  value = data.virtax_disk.boot.size_bytes
}
```

## Schema

### Optional

- `id` (String) Disk ID. Give this or `name`.
- `name` (String) Disk name to match. Give this or `id`. If more than one disk has the name, the lookup fails and asks for the `id`.

### Read-Only

- `size_bytes` (Number) Size in bytes.
- `ready` (Boolean) Whether the disk is ready.
- `architecture` (String) Disk architecture reported by the cluster.
- `lost` (Boolean) True when the worker that had the disk's newest writes lost its local store (virtax rules 12). The disk can only be removed while it is lost.
- `lost_worker` (String) Name of the worker whose local store lost the disk's newest writes, null (unset) when the disk is healthy (`lost = false`).
- `labels` (Map of String) Labels.
- `tags` (List of String) Tags.
