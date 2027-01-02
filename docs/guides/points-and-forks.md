---
page_title: "Points and forks in the virtax provider"
subcategory: "Guides"
description: |-
  How capture works once, how renaming a point behaves, what a fresh capture costs, and how to boot a fork from a point's frozen boot disk.
---

# Points and forks

A [point](../resources/point.md) is a capture of a machine: memory and disks
marked together, ready to fork new machines from. A
[fork](../resources/machine.md) is a machine made from a point — it carries on
where the captured machine left off, memory included. This guide describes
the behaviour you need to plan around. Its original verification against the
provider and virtax 0.1.23 in December 2026 was author-reported; no logs or
other artifacts are retained. The 0.4.4 tree was author-reported green
on the full live acceptance suite against virtax 0.1.29 on 2026-12-31
(all 27 scenarios, `ACCEPTANCE-OK`, rules 16 active) — including the
fork-import adoption described below — and the 0.4.9 tree re-ran green
against virtax 0.1.30 on 2027-01-01 (all 28 scenarios,
`ACCEPTANCE-OK`, rules 16 active), which is the build the provider now
names as verified; 0.1.26 is only the warning threshold, not a
verified build, and a cluster reporting only a bare build hash is
treated as unknown rather than older.
Earlier "not re-run since" caveats applied to the 0.4.5 through 0.4.8
changes; the 0.1.30 run covers them.

## Capture happens once, at create

`virtax_point` captures when the resource is created (via the API's
`Machine/Capture`), and create waits until the point is ready. Later applies
only read the point back by id — Terraform never re-captures on a subsequent
apply. Renaming the point updates its metadata in place and captures nothing.

## A fresh capture is a new point — or a replacement

To capture again, make a new `virtax_point` resource. Changing the point's
`machine_id` forces replacement: the plan shows destroy/create, the create
captures the new machine fresh, and destroying the old point removes the old
capture.

## Fork: copy the point's boot disk

A fork is a `virtax_machine` with `point_id` set. It also needs a boot disk,
and from virtax 0.1.22 the cluster refuses a fork whose boot disk does not
descend from the point's own disk. The point resource therefore exposes
`boot_disk` — the frozen copy taken at the capture — and the fork recipe
copies exactly that:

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
  network_id = virtax_network.app.id
}
```

Why the point's `boot_disk` and not the machine's live disk: a copy of the
live disk carries writes made *after* the capture, which is not what the point
holds — and 0.1.22+ rejects it for a fork anyway. A full runnable version is
[`examples/point-fork`](https://github.com/munirlv1/terraform-provider-virtax/tree/main/examples/point-fork).

Fork facts worth knowing:

- A fork inherits omitted `cpus` / `memory_bytes` and `kind` from the point.
  Explicit values must match the point or Create is rejected before mutation.
- Environment on an OCI fork is applied after create with stop/set/start, so
  there is no first-boot guarantee. EFI forks reject environment configuration.
- The API clears a fork's origin once it has run, so importing a *running*
  fork cannot recover `point_id` from the API. The configuration's `point_id`
  for such a machine is its real origin and is adopted in place on the next
  apply (a replacement would keep the fork's copied boot disk, which the
  cluster then refuses to start the fork from). Changing `point_id` to a
  different, known point still requires replacement.

## Pinning

`pinned = true` on a point (or a disk) keeps it on every worker of its
architecture, so a fork starts without moving the point first. Toggling
`pinned` is an in-place update.

## Keep it tidy

Forking copies are cheap; points hold memory. Destroy points you no longer
fork from, and remember the fork machine itself is an ordinary
`virtax_machine`: `running = false` stops a running fork, `terraform destroy`
removes it. Paused or hibernated forks also read as `false`; their suspended
phase is preserved by unrelated updates. A confirmed resize attempts to restore
it after a fresh read; an ambiguous phase failure instead retains last-known
state without a competing restoration RPC.
