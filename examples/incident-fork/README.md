# Incident fork example

Preserve an affected machine's state, then investigate a **fork** of it while
the affected machine (and the evidence) stay untouched. A point freezes the
machine's memory and disks at one instant; a fork booted from that point
carries on exactly where the captured machine was — same processes, same
memory, same disk contents — so anything found on the analysis fork was true
of the affected machine at the capture instant.

```
provider ── network "incident-fork" (10.74.0.0/24)
         ├─ disk    "incident-fork-app"             (nginx:1.29)
         ├─ machine "incident-fork-app"             the "affected" machine
         ├─ public_port "exposure"                  its outsider port, detachable
         ├─ data    "virtax_public_port" "exposure" reads the port back by name
         ├─ point   "incident-fork-evidence"        captured from the machine
         ├─ disk    "incident-fork-analysis-boot"   copy of the point's boot disk
         └─ machine "incident-fork-analysis"        fork: the point + the copied disk
```

The public-port data source shows the read side for the exposure: a second,
read-only configuration (an incident channel, a runbook) can look the port up
by name and check what it points at — or watch the detach land — without
managing it in that stack.

## The problem this answers

An incident response on a live machine destroys the evidence it works on:
restarting a process changes memory, installing a tool writes the disk, and
the machine's state as-found is gone. The cluster's point/fork machinery
separates the two: capture once, then let responders poke the fork freely.
Terraform makes the capture-and-fork declarative and repeatable, and keeps
the exposure (the outsider port) a managed, detachable resource.

## Run it

Prerequisites are the main README's: a reachable cluster, `VIRTAX_API` /
`VIRTAX_API_KEY`, and Terraform 1.5+.

**Isolation is not provided by this stack.** The analysis fork joins the
affected machine's own network and inherits its reach; a captured compromise
restarts with the fork. For a hostile capture, re-point the fork's
`network_id` at its own `virtax_network` and declare `egress_rules` (allow
what the analysis needs, ahead of a closing deny of `0.0.0.0/0`) before
booting it — the main.tf comment on the fork spells that out.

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

The stack is self-contained: fixed names (prefix `incident-fork-`), a fixed
CIDR (10.74.0.0/24), and the cluster's default port range. If a previous
run's objects still exist outside state, destroy them first or rename the
prefix, or apply fails on the name collision.

## Investigate on the fork

```bash
ANALYSIS_ID=$(terraform output -raw analysis_machine_id)
AFFECTED_ID=$(terraform output -raw affected_machine_id)

vx machine get "$ANALYSIS_ID"
vx machine exec "$ANALYSIS_ID" -- uname -a
vx machine exec "$ANALYSIS_ID" -- ps aux
vx machine exec "$AFFECTED_ID" -- ps aux   # the affected machine, untouched
```

Examine the fork however the investigation needs: `vx machine exec`, a
temporary egress rule change on it, whatever. The evidence point and the
affected machine are separate objects: nothing done to the fork reaches them.

## Contain the exposure while investigating

The affected machine's outsider port is a resource, so containing the machine
is an in-place detach that keeps the port and its address allocated:

```hcl
resource "virtax_public_port" "exposure" {
  range       = var.port_range
  protocol    = "tcp"
  machine_id  = ""        # detach: routes nowhere, still allocated
  net         = "net0"
  target_port = 80
  labels      = { app = "incident-fork", role = "exposure" }
}
```

```bash
terraform apply
```

The data source's read (re-plan to refresh it) confirms where the port now
points: `machine_id` null while detached. Do not re-point the exposure at
the analysis fork: a fork of a compromised machine holds the compromise,
and the main.tf comment on the port explains what to do instead when
something on the fork must answer from outside (its own port, on the
fork's own network).

## Limits

- **The capture is a moment, not a live link.** State changes on the affected
  machine after the capture are not in the fork. For forensics, capture as
  early as possible; a machine that must stay live while evidence is collected
  is a limitation of the approach, not of the tooling.
- **A fork's boot disk is a copy-on-write clone of the point's frozen disk.**
  Deleting the point or the `virtax_disk` copy while the fork still runs can
  be refused or degrade the fork; destroy the fork machine first (this
  example's destroy order does). Keeping the point for the investigation's
  duration is the point — destroying it discards the as-found state for good.
- **One capture per resource.** `virtax_point` captures once, at create;
  changing `machine_id` replaces it. A second capture (a later as-found
  state) is a new point resource and a new fork.
- **Fork provenance is cleared after first boot.** The API forgets a fork's
  origin once it has run, so a later `terraform import` of a running fork
  cannot recover `point_id` from the cluster; the configuration's value is
  adopted in place instead.
- **Fork sizes are inherited.** A fork must omit `cpus`/`memory_bytes` (and
  inherits the point's) or set them to exactly the point's values; this
  example omits them.
- **Fixed names, CIDR and port range.** Two copies of the stack on one
  cluster collide; rename the prefix and range for a parallel run.

## Cleanup

```bash
terraform destroy
```

Terraform destroys in dependency order: the analysis fork, its copied boot
disk, the point, the exposure port, the app machine, its disk, then the
network. (The port's `machine_id` is a dependency of the machine, so the
port goes first — releasing it before the machine it points at.) If an
apply or destroy was interrupted, inspect
`terraform state list` and `vx machine list --json` (and the disk, point,
port and network inventories) before removing anything by hand; remove only
objects you have positively identified as orphans, fork machines before
their copied disks, and disks before the point they were copied from.
