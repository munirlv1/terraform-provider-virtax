---
page_title: "virtax_disk Resource - virtax"
subcategory: "Storage"
description: |-
  A virtax disk: empty, made from an OCI image, from a raw image URL, or a copy of another disk.
---

# virtax_disk

A virtax disk: empty, made from an OCI image, from a raw image URL, or a copy
of another disk. Creation waits until the disk is ready. Exactly one of
`size_bytes`, `image`, `url`, or `copy_of` may be set; a configuration with
none or more than one is rejected at plan time, or at apply when the values
were not known at plan and resolve to none or more than one (`size_bytes`
must also be greater than zero).

~> **Warning:** importing a disk whose configuration sets `image`, `url`, or
`copy_of` plans a **replacement**, not an adoption. The API never reports
those sources back, so import records them null and any configured source is
a change to an immutable field — the existing disk is destroyed and a new one
created (with a new ID and new contents; a copy re-copied from scratch). The
safe import path is a disk whose configuration carries only `size_bytes`
(an empty disk, where growth is an in-place update), and to manage
image/url/copy disks without ever naming their source in configuration after
import.

## Example Usage

```terraform
# Boot disk from an OCI image
resource "virtax_disk" "nginx" {
  name  = "nginx-boot"
  image = "docker.io/library/nginx:1.29"
}

# Empty disk, grown in place
resource "virtax_disk" "data" {
  name       = "data"
  size_bytes = 10737418240
}

# Copy of another disk
resource "virtax_disk" "fork_boot" {
  name    = "fork-boot"
  copy_of = virtax_disk.nginx.id
}
```

## Schema

### Optional

- `name` (String) Name of the disk. The cluster assigns one when omitted.
- `size_bytes` (Number) Size in bytes of an empty disk. On an existing disk it can only grow; shrinking is an error. Computed for `image`, `url`, and `copy_of` disks.
- `image` (String) OCI image to make the disk from, e.g. `docker.io/library/nginx:1.29`. Forces replacement when changed; a value that is not known at plan time (one that depends on a resource made in the same apply) plans the replacement too, so the apply does not fail with an inconsistent plan. On an imported disk, configuring a source the API never reports back plans a replacement — see the warning above; `size_bytes` is the import-safe attribute.
- `url` (String) Public URL serving a raw disk image, held byte for byte. Forces replacement when changed, and a value that is not known at plan time plans the replacement too, as for `image`. The same import warning applies.
- `copy_of` (String) ID of a disk to copy (shares its layers, writes to its own). Forces replacement when changed, and a value that is not known at plan time plans the replacement too, as for `image`. The same import warning applies.
- `pinned` (Boolean) Keep the disk on every worker of its architecture (`Disk/Pin`), so a machine starts without fetching it first. Defaults to `false`; toggling is an in-place update.
- `labels` (Map of String) Labels as key/value pairs, kept when omitted.
- `tags` (List of String) Tags, kept when omitted.

### Read-Only

- `id` (String) Disk ID, e.g. `dsk_…`.
- `ready` (Boolean) Whether the disk is ready. Refreshed on every read, like the other live disk fields below.
- `architecture` (String) Disk architecture reported by the cluster.
- `lost` (Boolean) True when the worker that had the disk's newest writes lost its local store (virtax rules 12). The disk can only be removed while it is lost; every other use is refused by the cluster. When its worker's store serves the disk again it is found and used as before. Refreshed on every read.
- `lost_worker` (String) Name of the worker whose local store lost the disk's newest writes, null (unset) when the disk is healthy (`lost = false`).
- `doubtful` (String) Why what the disk holds cannot be vouched for (virtax rules 5), null while it can. From rules 13 a doubtful disk is put to no new use: making a machine with it, plugging it in and capturing a machine that has it are refused by the cluster. Refreshed on every read.

## Import

Import a disk by ID or by name:

```shell
terraform import virtax_disk.nginx dsk_...
terraform import virtax_disk.nginx nginx-boot
```

If the configuration names `image`, `url`, or `copy_of` for an imported disk,
the first plan destroys and recreates it (see the warning at the top): the API
does not report those sources back, so the configured value reads as a change
to an immutable source. Keep only `size_bytes` configured for an imported
empty disk, and keep the source attributes out of the configuration of an
imported image/url/copy disk.
