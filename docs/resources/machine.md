---
page_title: "virtax_machine Resource - virtax"
subcategory: "Machines"
description: |-
  A virtax machine (microVM) booted from a disk or forked from a point.
---

# virtax_machine

A virtax machine (microVM). It boots from `disk_id` (OCI by default, `efi`
for a firmware disk) or forks from `point_id` with `disk_id` as its copied
boot disk. Creation waits until the machine is running when `running` is true,
following the cluster's event stream with a polling fallback.

## Example Usage

```terraform
resource "virtax_network" "demo" {
  name  = "demo"
  range = "10.70.0.0/24"
}

resource "virtax_disk" "nginx" {
  name  = "nginx-boot"
  image = "docker.io/library/nginx:1.29"
}

resource "virtax_machine" "web" {
  name       = "web"
  disk_id    = virtax_disk.nginx.id
  network_id = virtax_network.demo.id
  cpus       = 1
  labels     = { app = "demo" }

  egress_rules = [
    {
      action   = "deny"
      to       = "0.0.0.0/0"
      protocol = "tcp"
      ports    = ["25"]
    },
    {
      action   = "allow"
      to       = "10.0.0.0/8"
      protocol = "tcp"
      ports    = ["80", "443", "8000-8099"]
    },
  ]
}
```

### Fork from a point

```terraform
resource "virtax_point" "snap" {
  name       = "base-running"
  machine_id = virtax_machine.base.id
}

resource "virtax_disk" "fork_boot" {
  name    = "fork-boot"
  copy_of = virtax_point.snap.boot_disk
}

resource "virtax_machine" "fork" {
  name       = "fork"
  point_id   = virtax_point.snap.id
  disk_id    = virtax_disk.fork_boot.id
  network_id = virtax_network.demo.id
}
```

## Schema

### Optional

- `name` (String) Name of the machine. The cluster assigns one when omitted.
- `disk_id` (String) Boot disk ID, e.g. from `virtax_disk`. Required unless forking with `point_id` plus a copied disk. For a fork, copy the point's own boot disk (`virtax_point.<point>.boot_disk`, a frozen copy taken at the capture): from 0.1.22 a fork refuses a boot disk that does not descend from the point's disk. Forces replacement when changed.
- `point_id` (String) Point to fork from. The new machine carries on where the captured one left off, memory included. Forces replacement when changed; a value that is not known at plan time (one that depends on a resource made in the same apply) plans the replacement too, so the apply does not fail with an inconsistent plan.
- `kind` (String) `oci` (container image disk) or `efi` (firmware boot). Defaults to `oci`. Ignored for a point fork, which keeps the point's kind. Forces replacement when changed.
- `cpus` (Number) Processors. Defaults to `1` (a fork ignores it: the fork keeps the point's size). Changing it resizes the machine in place; a stopped, paused or hibernated machine is brought up for the resize and stopped again when the plan wants it stopped.
- `memory_bytes` (Number) Memory in bytes. Defaults to `1073741824` (1 GiB; a fork ignores it: the fork keeps the point's size). Changing it resizes the machine in place, in the same phase order as `cpus`.
- `max_cpus` (Number) Ceiling `cpus` can grow to with an in-place resize. Omit to keep the machine at its `cpus`. Fixed at creation (a change recreates the machine).
- `max_memory_bytes` (Number) Ceiling `memory_bytes` can grow to with an in-place resize. Omit to keep the machine at its `memory_bytes`. Fixed at creation.
- `command` (List of String) Command to run inside an OCI machine, overriding what its image says. Forces replacement. A value that is not known at plan time (one that depends on a resource made in the same apply) plans the replacement too, so the apply does not fail with an inconsistent plan; the same holds for `args`, `env`, `env_secret`, `env_from` and `secret_files`.
- `args` (List of String) Arguments for `command`. Forces replacement.
- `env` (Map of String) Environment variables for an OCI machine. Forces replacement.
- `env_secret` (Map of String) Variables whose value is a secret, as name to `STORE/SECRET`. Forces replacement.
- `env_from` (List of String) Secret stores whose every secret becomes a variable of its own name. Forces replacement.
- `secret_files` (List of Object) Secrets mounted as files. Each has `path`, `secret` (`STORE/SECRET`), optional `mode` (canonical octal, e.g. `"0400"`; `"00400"` and `"0001"` are rejected), and optional `user`. `user = ""` is the cluster's no-user and is kept in state. Forces replacement.
- `network_id` (String) Network to attach a net device (`net0`) to. `network_id = ""` is the cluster's no-network and is kept in state. Forces replacement when changed.
- `egress_all` (Boolean) Let everything out of `net0` (`true`) or nothing out (`false`). A new machine with neither egress attribute set lets everything out; a network device made or plugged without a policy also gets everything out and is read as `true`. A cluster that stores no policy at all (`Egress::Unsaid`, an older build) lets nothing out and is read as `false`. Do not set together with `egress_rules`. A configuration that sets neither attribute means no rules, so on an existing machine it clears the rules the machine holds, and the plan shows that.
- `egress_rules` (List of Object) Egress rules for `net0`, tried in order; traffic no rule matches is let out. An empty list is rejected at plan time, or at apply when the list was not known at plan and resolves to empty: omit the attribute to have no rules. On an existing machine, omitting the attribute with `egress_all` unset clears the rules the machine holds, and the plan shows that removal; declare the policy you want to keep. A value that is not known at plan time (one that depends on a resource made in the same apply) is read from the resolved configuration at apply, so the rule it names is the one applied. Each rule has:
  - `action` (String, Required) `allow` or `deny`.
  - `to` (String, Required) IPv4 block, e.g. `0.0.0.0/0` or `10.0.0.0/8`.
  - `protocol` (String, Optional) `tcp`, `udp`, or `icmp`. Omit to match every protocol.
  - `ports` (List of String, Optional) Port numbers or `from-to` spans, e.g. `["80", "8000-8099"]`. Must be empty for `icmp`.
- `running` (Boolean) Whether the machine should be running. Defaults to `true`. Apply starts/stops it and waits for the phase; a machine paused or hibernated out of band is resumed or woken back to running, and a destroy stops a paused machine before removing it (a hibernated one is removed as it is).
- `labels` (Map of String) Labels as key/value pairs.
- `tags` (List of String) Tags.

### Read-Only

- `id` (String) Machine ID, e.g. `mch_…`.
- `phase` (String) `stopped`, `running`, `paused`, or `hibernated`, as last read.
- `on` (String) Worker node the machine is placed on.
- `ip_address` (String) Address of the first net device, when assigned.

## Import

Import a machine by ID or by name:

```shell
terraform import virtax_machine.web mch_...
terraform import virtax_machine.web web
```

A name shared by more than one machine is refused; use the ID.

The machine's inside configuration (`command`, `args`, `env`, `env_secret`,
`env_from`, `secret_files`) is read back from the cluster, leaving out values
that only come from the boot image. A configured value that equals what the
image says cannot be told from the image's own on import and plans a
replacement; remove it from the configuration. Immutable source fields that
the API does not report back (for example a running fork's `point_id`) are
adopted from configuration on the next apply.

An import holds no value for an attribute the configuration sets to an
explicit empty (`network_id = ""`, `command = []`, `secret_files[].user = ""`),
because the cluster reports no such value: empty and omitted mean the same to
it. Terraform will not let a provider plan null for a value the configuration
sets, so that import plans one in-place update that writes the empty value to
state — never a replacement — and the next plan is clean. Removing such an
empty from the configuration is the same in-place update in reverse.
