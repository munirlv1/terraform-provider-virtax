# Migration dry-run example

Rehearse a migration step against a **fork** of a captured machine instead of
the machine itself. A point freezes the app machine's memory and disks at one
instant; a fork booted from that point carries on exactly where the captured
machine was, under a different name and address. Run the risky step on the
fork, and the worst case is a destroyed fork — the app machine is untouched.

```
provider ── network "migration-dry-run" (10.73.0.0/24)
         ├─ disk    "migration-dry-run-app"     (nginx:1.29)
         ├─ machine "migration-dry-run-app"     the "production" machine
         ├─ point   "migration-dry-run-before"  captured from the app machine
         ├─ disk    "migration-dry-run-boot"    copy of the point's boot disk
         ├─ machine "migration-dry-run-fork"    fork: the point + the copied disk
         └─ data    "virtax_point" "before"     reads the capture back by name
```

The point data source at the end shows the read side: once a capture exists,
any configuration can look it up by name (or id) and use its `boot_disk` and
`id` — for example to fork a second rehearsal machine without managing the
point in that stack.

## The problem this answers

A migration step (an in-place image change, a config rewrite, a storage
layout change) is only ever proven on the machine it breaks. The cluster's
point/fork machinery makes the dry run cheap, and Terraform makes the whole
rehearsal — capture, copy, fork — declarative and repeatable.

## Run it

Prerequisites are the main README's: a reachable cluster, `VIRTAX_API` /
`VIRTAX_API_KEY`, and Terraform 1.5+.

**Isolation is not provided by this stack.** The dry-run fork joins the app
machine's own network — that is what makes the rehearsal real (real
requests, real services). If the migration steps must not reach production
services while rehearsing, re-point the fork's `network_id` at its own
`virtax_network` and declare `egress_rules` (allow what the rehearsal
needs, ahead of a closing deny of `0.0.0.0/0`) before booting it — the
main.tf comment on the fork spells that out.

`terraform init` is not needed with `dev_overrides`, which is how the main
README sets up a local build; with a registry-installed provider, run
`terraform init` first (the command block below assumes it has run).

```bash
set -euo pipefail

export VIRTAX_API=…          # e.g. 127.0.0.1 for a cluster on this host
export VIRTAX_API_KEY=…      # vx key create
export TF_CLI_CONFIG_FILE=…  # a dev_overrides config pointing at the built provider

terraform init
terraform apply
terraform output
```

The stack is self-contained: fixed names (prefix `migration-dry-run-`) and a
fixed CIDR (10.73.0.0/24). If a previous run's objects still exist outside
state, destroy them first or rename the prefix, or apply fails on the name
collision.

## Rehearse on the fork

The fork is a second boot of the captured state. Any inspection tool works:

```bash
FORK_ID=$(terraform output -raw dry_run_machine_id)
APP_ID=$(terraform output -raw app_machine_id)

vx machine get "$FORK_ID"
vx machine exec "$FORK_ID" -- uname -a
vx machine exec "$APP_ID" -- uname -a   # the app machine, untouched
```

Apply your migration step against the fork's resources in Terraform, or
manually with `vx`, and observe. The point and the app machine are separate
objects: nothing the fork does reaches them.

## Limits

- **The capture is a moment, not a live link.** Writes to the app machine
  after the capture are not in the fork; capture again for a fresher rehearsal.
- **A fork's boot disk is a copy-on-write clone of the point's frozen disk.**
  Deleting the point or the `virtax_disk` copy while the fork still runs can
  be refused or degrade the fork; destroy the fork machine first (this
  example's destroy order does).
- **One capture per resource.** `virtax_point` captures once, at create;
  changing `machine_id` replaces it. Rehearsing a later state means a new
  point resource (and new fork), not an update.
- **Fork provenance is cleared after first boot.** The API forgets a fork's
  origin once it has run, so a later `terraform import` of a running fork
  cannot recover `point_id` from the cluster; the configuration's value is
  adopted in place instead.
- **Fork sizes are inherited.** A fork must omit `cpus`/`memory_bytes` (and
  inherits the point's) or set them to exactly the point's values; this
  example omits them.
- **Fixed names and CIDR.** Two copies of the stack on one cluster collide;
  rename the prefix and range for a parallel run.

## Cleanup

```bash
terraform destroy
```

Terraform destroys in dependency order: the fork machine, its copied boot
disk, the point, the app machine, its disk, then the network. If an apply or
destroy was interrupted, inspect `terraform state list` and
`vx machine list --json` (and the disk/point/network inventories) before
removing anything by hand; remove only objects you have positively identified
as orphans, fork machines before their copied disks, and disks before the
point they were copied from.
