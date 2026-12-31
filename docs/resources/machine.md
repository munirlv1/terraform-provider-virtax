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
following cluster events with a polling fallback. The initial `Cluster/Events`
request omits `After`. Reconnect requests set `After` from the last received
position, and the client deduplicates overlapping events by content, excluding
timestamps. Actual server replay behavior was not live-verified.

A direct OCI create sends the complete `Inside` configuration (command, args,
environment, and secret files) in the create request, including when `running =
false`. Point-fork and EFI create requests have no `Inside` field. Create
rejects non-empty `command` and `args` on those requests before any RPC, and EFI
creates and EFI forks also reject `env`, `env_secret`, `env_from`, and
`secret_files`. An OCI fork applies its environment after create with
stop/set/start (starting again when `running = true`), so its initial create
request does not contain those settings. `running = false` is not create-stopped:
it stops only after creation and an initial boot may already have occurred.
These are code-derived request ordering guarantees, not live first-boot workload
verification.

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

  # NOT an allowlist on its own: rules are tried in order and traffic no rule
  # matches is LET OUT. These two rules deny SMTP and pin inside traffic, but
  # everything else still leaves. For a machine that may reach only what it
  # needs, end the list with a deny to 0.0.0.0/0 (egress_all cannot be set
  # beside rules, and egress_all = false on its own is deny-everything).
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

~> **Warning:** on an **existing** machine that holds egress rules, a
configuration that omits both `egress_all` and `egress_rules` clears the
machine's egress policy to allow-all. The plan shows the rules' removal and
`egress_all` going to `true`, and the apply sends it. Declare `egress_rules`
to keep a policy — `egress_all` cannot be set beside rules, and
`egress_all = false` on its own is deny-everything. A new machine with
neither attribute set simply gets the default allow-all.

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
- `disk_id` (String) Boot disk ID, e.g. from `virtax_disk`. Required for direct boot and fork. For a fork, set it to a copy of the point's frozen boot disk (`virtax_point.<point>.boot_disk`): from 0.1.22 a fork refuses a boot disk that does not descend from the point's disk. Forces replacement when changed.
- `point_id` (String) Point to fork from. The new machine carries on where the captured one left off, memory included. Adopted in place from the configuration when the cluster no longer reports it (a fork that has run); a change between two known values forces replacement, and a value that is not known at plan time (one that depends on a resource made in the same apply) plans the replacement too on such a change, so the apply does not fail with an inconsistent plan.
- `kind` (String) `oci` (container image disk) or `efi` (firmware boot). Defaults to `oci`; a fork inherits the point's kind when omitted. An explicit fork value must match the point or Create is rejected. Forces replacement when changed.
- `cpus` (Number) Processors. Defaults to `1` on direct boot; a point fork inherits the point's size when omitted, and an explicit value must match it. Changing it resizes the machine in place. With `running = false`, a stopped, paused or hibernated machine is temporarily brought up for the resize. After a confirmed resize, restoration of the original phase is attempted after a fresh read. Resize failures also attempt restoration, but an ambiguous phase failure does not trigger a competing restoration RPC; the last-known state is retained and the phase is reported as unconfirmed. Restoration is not guaranteed, and any restoration failure is reported.
- `memory_bytes` (Number) Memory in bytes. Defaults to `1073741824` (1 GiB) on direct boot; fork inheritance and validation are the same as for `cpus`. Changing it resizes the machine in place, in the same phase order as `cpus`.
- `max_cpus` (Number) Ceiling `cpus` can grow to with an in-place resize on direct boot. Omit to keep the machine at its `cpus`. Fixed at creation (a change recreates the machine). A point fork inherits its size and rejects a nonzero `max_cpus` at create.
- `max_memory_bytes` (Number) Ceiling `memory_bytes` can grow to with an in-place resize on direct boot. Omit to keep the machine at its `memory_bytes`. Fixed at creation. A point fork inherits its size and rejects a nonzero `max_memory_bytes` at create.
- `command` (List of String) Command to run inside an OCI machine, overriding what its image says. Forces replacement. A value that is not known at plan time (one that depends on a resource made in the same apply) plans the replacement too, so the apply does not fail with an inconsistent plan; the same holds for `args`, `env`, `env_secret`, `env_from` and `secret_files`. Non-empty values are rejected on new EFI and point-fork creates because their requests have no `Inside` field.
- `args` (List of String) Arguments for `command`. Non-empty values are rejected on new EFI and point-fork creates. Forces replacement.
- `env` (Map of String) Environment variables. A direct OCI create sends them in the create request even with `running = false`; on an OCI fork they are applied afterward with stop/set/start. `running = false` stops after creation, and an initial boot may already have occurred before that stop. Live first-boot workload behavior was not verified. Rejected on EFI. Names must be valid environment variable names (start with a letter or `_`, then letters, digits, `_`), checked at plan time: the cluster stores anything, but nothing else is usable as `$NAME` inside the machine. Forces replacement when changed (the cluster has a per-machine environment RPC, but the provider replaces so the whole set stays provable from configuration; omitting a variable removes it — the set, not a merge). **On a fork, omit vs. empty differ:** omitted, the fork inherits the point's captured variables; `env = {}` sends an explicit clearing — the fork gets no variables from the point. An explicit empty also stops the inheritance of `env_secret`, `env_from` and `secret_files` alongside it only when those are omitted too; declare each the way you want it. **On an EFI replacement with a whole-attribute unknown** (an `env*`/`secret_files` value that depends on a resource made in the same apply), the plan cannot yet see that environment configuration, so the EFI refusal does not fire at plan; the unknown resolves on the apply's own plan and Create refuses there — after the replace destroy has already removed the old machine. The same window exists for a still-unknown element inside a known collection. Plan such replacements against a resolved value (or apply in two steps) if an apply-after-destroy failure would be costly.
- `env_secret` (Map of String) Variables whose value is a secret, as name to `STORE/SECRET`. Direct OCI create and OCI fork behavior is the same as `env`; rejected on EFI. Names follow the same rule as `env`. Forces replacement.
- `env_from` (List of String) Secret stores whose every secret becomes a variable of its own name. Direct OCI create and OCI fork behavior is the same as `env`; rejected on EFI. Forces replacement.
- `secret_files` (List of Object) Secrets mounted as files. Direct OCI create and OCI fork behavior is the same as `env`; rejected on EFI. Each has `path` (absolute), `secret` (`STORE/SECRET`), optional `mode` (canonical octal, e.g. `"0400"`; `"00400"` and `"0001"` are rejected), and optional `user`. `user = ""` is the cluster's no-user and is kept in state. Omitting `mode` sends the provider's `0400` — read-only to the file's owner — instead of the cluster's group- and world-readable 0644 default; a cluster that reports the sent mode back stays equal to an omitted mode and plans no replacement. Two files at one path are rejected at plan time. Forces replacement.
- `network_id` (String) Network to attach a net device (`net0`) to. `network_id = ""` is the cluster's no-network and is kept in state. Forces replacement when changed (the cluster has a plug/unplug RPC, but the provider replaces so the net device's network stays provable from configuration).
- `egress_all` (Boolean) Let everything out of `net0` (`true`) or nothing out (`false`). A new machine with neither egress attribute set lets everything out; a network device made or plugged without a policy also gets everything out and is read as `true`. A cluster that stores no policy at all (`Egress::Unsaid`, an older build) lets nothing out and is read as `false`. Do not set together with `egress_rules`. **Warning:** a configuration that sets neither attribute means no rules, so on an existing machine it clears the rules the machine holds — the policy becomes allow-all, and the plan shows that removal.
- `egress_rules` (List of Object) Egress rules for `net0`, tried in order; traffic no rule matches is let out. An empty list is rejected at plan time, or at apply when the list was not known at plan and resolves to empty: omit the attribute to have no rules. On an existing machine, omitting the attribute with `egress_all` unset clears the rules the machine holds (the policy becomes allow-all), and the plan shows that removal; declare the policy you want to keep. A value that is not known at plan time (one that depends on a resource made in the same apply) is read from the resolved configuration at apply, so the rule it names is the one applied. Each rule has:
  - `action` (String, Required) `allow` or `deny`.
  - `to` (String, Required) IPv4 block, e.g. `0.0.0.0/0` or `10.0.0.0/8`.
  - `protocol` (String, Optional) `tcp`, `udp`, or `icmp`. Omit to match every protocol.
  - `ports` (List of String, Optional) Port numbers or `from-to` spans, e.g. `["80", "8000-8099"]`. Must be empty for `icmp`.
- `running` (Boolean) Whether the machine should be actively running, not a complete phase enum. Defaults to `true`. `false` can represent stopped, paused, or hibernated; unrelated updates preserve a settled suspended phase. A resize temporarily brings it up and attempts to restore the original phase after a confirmed resize or resize failure. An ambiguous phase failure does not trigger a competing restoration RPC; the last-known state is retained and the phase is reported as unconfirmed. Restoration is not guaranteed, and any restoration failure is reported. Setting `true` resumes or wakes a suspended machine and waits for running. Destroy stops a paused machine before removing it; a hibernated one is removed as it is. On create, `false` stops the machine only after the cluster creates it; with no create-stopped API, an initial boot may already have occurred.
- `labels` (Map of String) Labels as key/value pairs.
- `tags` (List of String) Tags.

### Read-Only

- `id` (String) Machine ID, e.g. `mch_…`.
- `phase` (String) `stopped`, `running`, `paused`, or `hibernated`, as last read.
- `on` (String) Worker node the machine is placed on.
- `ip_address` (String) Address of the first net device, when assigned. Refreshed on every read: an address the machine gained or lost after creation is picked up by the next plan, not pinned to the value at create time.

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
replacement; remove it from the configuration. Import-time adoption of
immutable sources is not supported. Adding or changing an immutable source on
an existing machine requires replacement, including a configured `point_id`
when import left it null because the API no longer reports the fork's origin.
The one exception is the fork's origin itself: the cluster clears a fork's
`from` once it has run, so import records `point_id` null while the
configuration names the machine's real origin — it is adopted in place, and a
change between two known `point_id` values still forces replacement.

An import holds no value for an attribute the configuration sets to an
explicit empty (`network_id = ""`, `command = []`, `secret_files[].user = ""`),
because the cluster reports no such value: empty and omitted mean the same to
it. Terraform will not let a provider plan null for a value the configuration
sets, so that import plans one in-place update that writes the empty value to
state — never a replacement — and the next plan is clean. Removing such an
empty from the configuration is the same in-place update in reverse.
