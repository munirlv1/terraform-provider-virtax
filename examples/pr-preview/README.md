# PR preview example

A per-pull-request preview environment on a virtax cluster: one machine with
the PR's build, an outsider address reviewers can reach it on, and a fork of
the last known-good build to compare against — all named and labeled by PR
number, so several previews coexist on one cluster.

```
provider ── network "pr-<n>-net" (10.75.0.0/24)
         ├─ disk    "pr-<n>-boot"          the PR's build (an image disk)
         ├─ machine "pr-<n>-app"           the preview machine
         ├─ public_port "pr-<n>-preview"   reviewer's address:port ──► app :80
         ├─ data    "virtax_public_port"   reads the reviewer's port by name
         ├─ point   "pr-<n>-known-good"    captured from the first apply's build
         ├─ disk    "pr-<n>-baseline-boot" copy of the point's boot disk
         ├─ machine "pr-<n>-baseline"      fork of the known-good build
         └─ data    "virtax_point"         reads the baseline capture by name
```

The two data sources show the read side: a CI job's read-only configuration
looks the preview's port and the baseline capture up by name — to check where
the exposure points, or to fork another baseline — without managing those
objects in its own stack.

## The problem this answers

Reviewing a PR that changes infrastructure needs the changed thing running,
not described. Spinning it up by hand drifts: nobody remembers to tear it
down, ports leak, and "what did we test this against?" has no answer. Here
Terraform owns the environment's whole life: `terraform apply` with
`-var=pr=…` creates it, re-applying with a new image replaces the build, and
`terraform destroy` with the same `pr` value removes exactly that PR's
objects — names and labels make the set unambiguous on a shared cluster.

## Run it

Prerequisites are the main README's: a reachable cluster, `VIRTAX_API` /
`VIRTAX_API_KEY`, and Terraform 1.5+.

`terraform init` is not needed with `dev_overrides`, which is how the main
README sets up a local build; with a registry-installed provider, run
`terraform init` first (the command block below assumes it has run).

```bash
set -euo pipefail

export VIRTAX_API=…          # e.g. 127.0.0.1 for a cluster on this host
export VIRTAX_API_KEY=…      # vx key create
export TF_CLI_CONFIG_FILE=…  # a dev_overrides config pointing at the built provider

terraform init
terraform apply -var=pr=1234
terraform output preview_url   # give this to reviewers
```

The stack is self-contained but **not** parallel-safe per PR: one run per
`pr` value. The fixed CIDR (10.75.0.0/24) collides between two PRs applied
at the same time — rename the range per PR for parallel previews.

## Rebuild the preview when the PR changes

Change the image (or any create-replacing attribute) and apply again:

```bash
sed -i 's|docker.io/library/nginx:1.29|docker.io/library/nginx:1.27|' main.tf
terraform apply -var=pr=1234
```

The disk and machine are replaced — a fresh preview build at the same
`preview_url`. The known-good point and the baseline fork are not replaced:
the point was captured once and later applies only read it back, so the
baseline stays the build the reviewers last approved while the preview moves
on.

Re-baselining is a replace chain, though: the point's `machine_id` is
immutable, so pointing the capture at a new build replaces the point — and
the baseline disk (`copy_of` the point's frozen boot disk) and the baseline
fork (`point_id` the point) are replaced with it. The capture that replaces
runs against the new machine, so the new baseline is the new build, as
captured at that apply. Rebuild with a new image and re-baseline in the same
apply only when the new build is itself known-good.

## Compare against the known-good baseline

```bash
PREVIEW_ID=$(terraform output -raw preview_machine_id)
BASELINE_ID=$(terraform output -raw baseline_machine_id)

vx machine exec "$PREVIEW_ID"   -- uname -a
vx machine exec "$BASELINE_ID"  -- uname -a
```

Both machines are on the same shared network, so a comparison test can reach
each by address (`terraform output`, or `vx machine get`). The baseline is a
fork of the capture: it carries on where the captured build was.

## Limits

- **One run per PR value; one CIDR total.** Two PRs applied concurrently
  collide on the network's range. Rename the range (and keep per-PR state)
  for parallel previews.
- **The capture is a moment, not a live link.** The baseline fork reflects
  the first apply's build only, and the point is not re-captured by later
  applies. When the known-good build itself changes, set the point's
  `machine_id` to the new machine: `machine_id` is immutable, so that
  replaces the point, and the baseline disk and fork — `copy_of` and
  `point_id` of the point — are replaced with it.
- **A fork's boot disk is a copy-on-write clone of the point's frozen disk.**
  Deleting the point or the copy while the fork still runs can be refused or
  degrade the fork; destroy the fork machine first (this example's destroy
  order does).
- **Fork sizes are inherited.** The baseline must omit `cpus`/`memory_bytes`
  (and inherits the point's) or set them to exactly the point's values; this
  example omits them.
- **Ports come from a finite cluster range.** Many concurrent previews can
  exhaust it; `vx port list` shows what is allocated. Destroy previews when
  their PR merges or closes.
- **State is per PR.** `-var=pr=…` is part of every name, but Terraform state
  is where the linkage lives: use one state per PR (workspaces, `-backend-config`,
  or separate directories), or destroying PR 7's environment from PR 8's
  state destroys the wrong objects.

## Cleanup

```bash
terraform destroy -var=pr=1234
```

Terraform destroys in dependency order: the baseline fork, its copied boot
disk, the point, the reviewer's port, the preview machine, the preview disk,
then the network. (The port's `machine_id` is a dependency of the machine,
so the port goes first — releasing it before the machine it points at.) If
an apply or destroy was interrupted, inspect
`terraform state list` and `vx machine list --json` (and the disk, point,
port and network inventories) before removing anything by hand; remove only
objects you have positively identified as orphans, fork machines before
their copied disks, and disks before the point they were copied from.
