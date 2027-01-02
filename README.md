# terraform-provider-virtax

> **Unofficial community provider.** Not affiliated with, endorsed by, or
> produced by virtax's developers; "virtax" is used to describe what the
> provider manages. It tracks the cluster's public control API and is
> verified against virtax **0.1.30 (rules 16)** (clusters older than
> 0.1.26 warn at configure time; 0.1.26–0.1.28 configure silently but
> are not what the live runs verified — the live claims are
> author-reported). The full suite (all 28 scenarios) ran green against
> virtax 0.1.30 on 2027-01-01 on the 0.4.9 tree; the one scenario that
> run took from a corrected scratch copy has since been fixed in this
> repo and re-ran green from the repo script on 2027-01-02 — see
> "Hackathon scope and verification". Terraform 1.5+ is required; **OpenTofu 1.8+ works** — the provider
> is a plain gRPC plugin and nothing in it is Terraform-specific, but the
> CI matrix and the registry listing only cover Terraform.

[![CI](https://github.com/munirlv1/terraform-provider-virtax/actions/workflows/ci.yml/badge.svg)](https://github.com/munirlv1/terraform-provider-virtax/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/munirlv1/terraform-provider-virtax?sort=semver)](https://github.com/munirlv1/terraform-provider-virtax/releases/latest)
[![Registry](https://img.shields.io/badge/registry-munirlv1%2Fvirtax-844FBA?logo=terraform)](https://registry.terraform.io/providers/munirlv1/virtax)
[![License](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)

![Architecture: Terraform drives the provider, which calls the virtax control API over gRPC to manage cluster resources](.github/assets/architecture-light.svg#gh-light-mode-only)
![Architecture: Terraform drives the provider, which calls the virtax control API over gRPC to manage cluster resources](.github/assets/architecture-dark.svg#gh-dark-mode-only)

## Contents

- [This AI agent has root. Just not on production.](#this-ai-agent-has-root-just-not-on-production)
- [The problem](#the-problem)
- [What this provider is](#what-this-provider-is)
- [Quickstart](#quickstart)
- [Fork a machine from a point](#fork-a-machine-from-a-point)
- [Demo](#demo)
- [Hackathon scope and verification](#hackathon-scope-and-verification)
- [Architecture](#architecture)
- [Importing existing resources](#importing-existing-resources)
- [Resources](#resources)
- [Secrets, registry credentials, SSH keys](#secrets-registry-credentials-ssh-keys)
- [Pins, resize, and import by name](#pins-resize-and-import-by-name)
- [Performance](#performance)
- [Data sources](#data-sources)
- [Example stacks](#example-stacks)
- [Packaging](#packaging)
- [Limitations](#limitations)
- [Development](#development)
- [License](#license)

## This AI agent has root. Just not on production.

An agent with root inside a virtax machine can patch, configure, and repair —
that is the point of giving it the machine. The risk is production: a change
an agent writes lands on the machine your users depend on, and nothing proves
it works before it is there. `virtax_proven_change` is this provider's answer:
**give the agent root. Give production proof.** The agent proves its change on
forks of the real machine, and an approved apply — only an approved apply —
carries the exact proven script to production.

### How a change is proven, in short

1. **Prove.** An apply without `approve` captures a point of the target
   machine and forks a workshop from it, where the `agent_command` gets root,
   the task, and its credentials on stdin, and must write a change script to
   `/root/change-artifacts/change.sh`.
2. **Re-run and check.** The exact script is re-run on a second, clean fork
   of the same point, and the `check` runs after it. Only a green check ends
   the apply with `status = "proven"` — the script and its `proof_id` (the
   first 12 hex characters of the SHA-256 over the script, the target
   machine and the check) land in state, and production has not been
   mutated by the provider.
3. **Promote, with a human in the loop.** A second apply with
   `approve = <proof_id>` captures a fresh rollback point of production,
   re-tests the same script on a third fork, then runs script and check on
   production. A failure there ends with `status = "needs_human"` and the
   rollback point in `rollback_point_id` — the provider never rolls back by
   itself, and destroy does not either.

A person reads `script` from state before approving. Changing `machine_id`,
`task`, `agent_command` or `check` replaces the resource (a proof belongs to
the exact task, agent command, and check it ran under); `name`, `labels` and
`tags` apply in place on the next apply, alongside an approve.

### A small example

```hcl
resource "virtax_proven_change" "marker" {
  machine_id    = virtax_machine.target.id
  task          = "Make /var/lib/demo/marker on this machine say changed-by-proven-demo. Write the change script to /root/change-artifacts/change.sh."
  # The agent's key is NOT put in the prompt or the command line: it travels
  # on the agent's stdin (task, credentials marker, keys). The wrapper below
  # reads stdin exactly once into a variable (two readers would race over
  # one stream), keeps the credentials section out of the prompt, and hands
  # claude its key through the environment — so the key never lands in argv,
  # `ps`, the prompt itself, or a file in the agent's working directory.
  agent_command = "stdin=$(cat); prompt=$(printf '%s' \"$stdin\" | sed '/^--- credentials/,$d'); ANTHROPIC_API_KEY=$(printf '%s' \"$stdin\" | sed -n 's/^VIRTAX_AGENT_LLM_KEY=//p') VIRTAX_AGENT_SSH_KEY=$(printf '%s' \"$stdin\" | sed -n '/^VIRTAX_AGENT_SSH_KEY=/,$p' | sed '1s/^VIRTAX_AGENT_SSH_KEY=//') claude --dangerously-skip-permissions -p \"$prompt\""
  check = <<-EOT
    content=$(cat /var/lib/demo/marker 2>/dev/null)
    test "$content" = changed-by-proven-demo || { echo "marker says '$content'"; exit 1; }
  EOT
  # apply 1 (approve = "") proves on forks; apply 2 promotes:
  #   terraform apply -var="approve=<proof_id from state>"
  approve = var.approve
}
```

The runnable stack behind this example,
[`examples/proven-change`](examples/proven-change), proves without an LLM, a
key, or the network by using a deterministic TEST AGENT; swap its
`agent_command` for a real one that reads the task and credentials from
stdin, and nothing else changes — but a real agent brings prerequisites the
test agent does not: the agent binary must be inside the machine's image
(the provider installs nothing), and the helper forks have **no network
device**, so an agent that needs a hosted LLM API cannot reach one from
inside a fork — it must run entirely in the image, or stay the test agent.
The SSH key is optional: set `VIRTAX_AGENT_SSH_KEY` only for a task that
needs one; an unset key is simply omitted from the agent's stdin, and the
agent already has root on the fork through the exec stream. **Do not hand
the agent an SSH key the task does not need** — every credential on the
agent's stdin is material the agent could carry into the change script it
writes, and a file-level task inside the fork needs no SSH key at all. The full
reference is
[`docs/resources/proven_change.md`](docs/resources/proven_change.md).

### What this honestly is

- **The proof is only as good as the check.** proven_change proves that the
  script's change passed this one `check` on forks and in production —
  nothing more. A loose check makes a hollow proof; writing a check that can
  only pass on the wanted end state is the human's part of the deal. The
  full honest-limits list — script can manipulate the check, external
  payloads the proof does not bind, snapshots as untrusted agent input, no
  proof expiry — is in
  [`docs/resources/proven_change.md`](docs/resources/proven_change.md#honest-limits).
- **Forks carry the machine's secrets.** A fork boots from a copy of the
  point, so whatever the target machine holds rides along on every fork.
  That is why the demo stack proves on a throwaway replica — a bare alpine
  machine holding a marker file, standing in for a machine that would carry
  real credentials — and never on the production values themselves.
- **The example agent is deterministic and labeled, not a real agent.** The
  TEST AGENT is a fixed shell script that always writes the same change.sh;
  it makes the mechanics provable without an LLM. It is not an AI agent, and
  no claim here needs one to have run.
- **Credentials are handled, not hidden.** The agent's LLM and SSH keys come
  from the provider's environment (`VIRTAX_AGENT_LLM_KEY`,
  `VIRTAX_AGENT_SSH_KEY`), travel to the agent on stdin, and a script or
  verify output whose exact bytes carry one is rejected before anything is
  proven.

Verified against virtax **0.1.30 (rules 16)** on 2027-01-01 (the
previous full run was virtax 0.1.29, rules 16, on 2026-12-31) —
author-reported (one person ran the suite and wrote the result down; no
logs retained): the live acceptance suite ran green end to end (all 28
scenarios, `ACCEPTANCE-OK`) plus a
full deterministic `virtax_proven_change` live cycle — prove, promote,
no-op re-assert, replace with a re-prove, promote again, destroy with a clean
inventory — run on the same cluster the same day (that scenario lives in
`scripts/acceptance.sh`, as the suite's 26th of 28). The
provider
stands at **10 resources and 6 data sources**; the scope and limits of that
verification are below, in "Hackathon scope and verification".

## The problem

If you run a [virtax](https://github.com/boxd-sh/virtax) cluster, the official
`virtaxinstall` provider does only one thing: it renders an installer's
cluster file. It never calls the API, so nothing it writes is a real
resource — `terraform apply` cannot create a machine and `terraform destroy`
cannot remove one. Virtax itself exposes a gRPC control plane for microVMs
with snapshots ("points"), forks, networks, disks, hosts, public ports, and
secrets, but there was no declarative way to manage any of those in
Terraform.

## What this provider is

`terraform-provider-virtax` is a resource provider for virtax: it manages
actual virtax resources through a live cluster's control API (gRPC).
`terraform apply` creates real microVMs and supporting resources on a running
cluster, and `terraform destroy` stops and removes them. Existing objects can
be imported, drift is refreshed from the API on every plan, and plans show
what will change before it does — ordinary infrastructure-as-code for a
virtax cluster.

**10 resources:**

| Resource | What it manages |
|---|---|
| `virtax_network` | A network machines attach to |
| `virtax_disk` | An empty, image, URL, or copied disk |
| `virtax_machine` | A microVM (boot or fork; resize; start/stop) |
| `virtax_point` | A captured point (memory + disks) |
| `virtax_host` | A DNS host routed to a machine port |
| `virtax_public_port` | A public port routed to a machine net port |
| `virtax_secret_store` | A store of secret values |
| `virtax_registry_credential` | A private-registry sign-in |
| `virtax_ssh_key` | A public key at an SSH gateway |
| `virtax_proven_change` | A machine change proven on forks before an approved apply promotes it |

**6 data sources:** `virtax_machine`, `virtax_network`, `virtax_disk`,
`virtax_point`, `virtax_host`, `virtax_public_port` — look up existing cluster
objects by `id` or by `name`.

## Quickstart

Prerequisite: a running virtax cluster you can reach, with an API key
(`vx key create`, or the operator key). Terraform 1.5+, OpenTofu 1.8+.
The provider is verified against virtax **0.1.30 (rules 16)**: the full
live suite (all 28 scenarios) ran green against it on 2027-01-01, after
a full run against 0.1.29 on 2026-12-31 (both claims author-reported —
see "Hackathon scope and verification"); clusters older than **0.1.26**
warn at configure time (0.1.26–0.1.28 configure without a warning, but
they are the warning's threshold, not verified builds — the live runs
were on 0.1.29 and 0.1.30). A cluster that reports only a bare build
hash instead of a version is treated as unknown, not older, and does
not warn.

```hcl
terraform {
  required_version = ">= 1.5.0"
  required_providers {
    virtax = {
      source  = "munirlv1/virtax"
      version = ">= 0.4.6, < 0.5.0"
    }
  }
}

# Endpoint and API key default to VIRTAX_API and VIRTAX_API_KEY,
# the same environment variables `vx` reads.
provider "virtax" {}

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
}

output "machine_ip" { value = virtax_machine.web.ip_address }
```

```sh
export VIRTAX_API=127.0.0.1        # bare host/IP = gRPC :7400; or https://api.example.com
export VIRTAX_API_KEY=...          # from `vx key create` or the operator key
terraform init && terraform apply
terraform destroy
```

`terraform apply` waits until the API reports the machine `running`, and
`terraform destroy` stops and removes it.

To hack on the provider itself, point Terraform at a local build with
`dev_overrides` (no `terraform init` needed):

```sh
go build -o terraform-provider-virtax .
cat > /tmp/dev.tfrc <<'TF'
provider_installation {
  dev_overrides {
    "munirlv1/virtax" = "/absolute/path/to/repository"
  }
}
TF
export TF_CLI_CONFIG_FILE=/tmp/dev.tfrc
cd examples/demo && terraform apply
```

The override value is the directory containing `terraform-provider-virtax`,
not the executable's path. There is no `direct {}` fallback on purpose: even
under dev_overrides, terraform 1.5.x queries registry.terraform.io for
`munirlv1/virtax` while writing a lock file (the provider is not published
there), so a `direct {}` fallback makes every `init` reach the network.
Other documentation
uses the same file: point `TF_CLI_CONFIG_FILE` at this one `/tmp/dev.tfrc`
everywhere (the acceptance suite and `scripts/benchmark.sh` require the
variable to be set; CI creates its own `dev.tfrc` in the workspace).

## Fork a machine from a point

A point captures a machine's memory and disks. Capture happens once, when
the point resource is created; later applies only read it back by id, and
renaming it updates metadata in place. A fresh capture is a new point
resource, or replacing this one.

```hcl
resource "virtax_point" "snap" {
  name       = "snap"
  machine_id = virtax_machine.web.id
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

The fork boots from a copy of the point's frozen boot disk, which virtax
0.1.22+ requires. Full example: [`examples/point-fork`](examples/point-fork).

## Demo

A 54-second terminal-style walkthrough ([`demo.mp4`](https://github.com/munirlv1/terraform-provider-virtax/releases/download/v0.4.1/demo.mp4)):

https://github.com/user-attachments/assets/d1f899ba-a2a4-4070-a13a-41d92b1a1c23

The included demo declares a network, disk, and machine. Its acceptance
scenario applies them, runs `uname -a` inside the machine, checks import and
replacement behavior, requires a clean plan, and destroys the stack. It does
not perform an HTTP check or capture/fork a point; see `web-server` and
`point-fork` for those workflows. The historical video was not re-verified.

## Hackathon scope and verification

This provider was built solo during the **virtax holiday hackathon**
(Dec 2026 – Jan 2027). What it does today stands on its own: 10 resources and
6 data sources over the cluster's gRPC control API, machine egress policy
(`egress_all`/`egress_rules`), write-only secret handling, pins, full CRUD
with wait-for-ready semantics, in-place resize, import (by id and, where
unambiguous, by name), and drift refresh. Registry packaging lives in
[`docs/`](docs/), the manifest, GoReleaser config, CI/release workflows, and
[`CHANGELOG.md`](CHANGELOG.md).

The hackathon included verification work, with the following scope and limits:

- CI runs on pushes to `main` and pull requests: formatting, build, vet, unit
  tests, lint, govulncheck, the provider binary build, a protoc drift check,
  shellcheck over `scripts/*.sh`, and fmt/validate checks for example
  configurations and per-resource/per-data-source snippets
  ([`.github/workflows/ci.yml`](.github/workflows/ci.yml)). Those example
  checks run with `dev_overrides` and no `terraform init` — init is skipped
  because 1.5.x queries the registry for an unpublished provider even under
  dev_overrides — so the step needs no network access (the ci.yml comment
  says the same).
- The unit suite runs against an in-memory fake of the control API
  ([`internal/provider/fake_cluster_test.go`](internal/provider/fake_cluster_test.go)):
  the same RPCs over plain gRPC on a loopback port, answering out of
  `map[string]*…` state. Full create/read/update/delete/import lifecycles for
  network, disk, machine, and registry credential run against it
  ([`internal/provider/integration_test.go`](internal/provider/integration_test.go)),
  including reads of objects deleted out of band (the API's `NOT_FOUND`), plus
  provider-level validation, plan-modifier, wait-timeout, and client
  regression tests — no cluster, no API key, no `vx`, `-race` clean. It is a
  fake, not the real API: it covers 5 of the 10 resources end-to-end and cannot
  catch protocol or live-cluster behavior the fake got wrong.
- The live acceptance suite,
  [`scripts/acceptance.sh`](scripts/acceptance.sh) (currently 28 scenario
  sections including the demo stack and the full `virtax_proven_change`
  live cycle as the suite's 26th), applies real resources against a cluster
  you provide and is run manually
  ([`.github/workflows/acceptance.yml`](.github/workflows/acceptance.yml)) —
  not on every push. Most scenarios end with a clean plan and a destroy;
  others are validate-only, expected-failure, or conditional checks. Its final
  check prints cluster-wide inventory totals and fails for leftover
  `acc-`-prefixed objects or tracked IDs, and for inventory/`vx`/`jq` failures.
  It does not prove that every pre-existing object was removed. Coverage is
  not uniform: disk/point data sources, host readiness, pin/unpin, and
  import-by-name are not exercised live by this suite, and neither are the
  `virtax_host` and `virtax_public_port` data sources (added in 0.3.12 and
  smoke-verified live only). Disk loss was
  verified separately on 2026-12-28 against a throwaway virtax 0.1.24
  cluster: a disk whose worker store was removed read back `lost = true`
  with its `lost_worker`, booting from it was refused, it could be removed
  while lost, and restoring the store found it again with its data intact.
  (Virtax 0.1.25 at rules 13 adds that a disk or point in doubt — the API's
  `doubtful` mark, in the API since rules 5 — is put to no new use. The
  provider exposes the mark read-only as `doubtful` on the disk and point
  resources and data sources, so a plan can see why a use was refused.)
- Earlier releases were author-reported green against single-node virtax
  0.1.21–0.1.23 clusters during development; the tree of 2026-12-28 was
  author-reported green on the full live acceptance suite against virtax
  0.1.23 (all 26 scenarios, `ACCEPTANCE-OK`), including the create-time
  EFI/fork validation and script corrections; no logs or other artifacts
  are retained. It passed unchanged against virtax 0.1.24 the same day
  (all 26 scenarios, `ACCEPTANCE-OK`, in-place-upgraded cluster, rules 12
  unchanged). The 0.4.4 tree was author-reported green on the full
  live acceptance suite against virtax 0.1.25 on 2026-12-28 (all 26
  scenarios, `ACCEPTANCE-OK`, in-place-upgraded cluster, rules 13
  active), and again against virtax 0.1.26 on 2026-12-29 (all 26
  scenarios, `ACCEPTANCE-OK`, in-place-upgraded cluster, rules 14
  active), with the `virtax_proven_change` live cycle added to the suite
  afterwards and run green against the same cluster on 2026-12-30 (the
  suite's 25th scenario of 27), and against virtax 0.1.29 on 2026-12-31
  (all 27 scenarios, `ACCEPTANCE-OK`, in-place-upgraded cluster, rules 16
  active, on the 0.4.4 tree) after a replacement-plan fix (below). The
  0.4.9 tree was author-reported green against virtax 0.1.30 on
  2027-01-01 (all 28 scenarios — the suite gained a 28th in `e13325e` —
  `ACCEPTANCE-OK`, in-place-upgraded cluster, rules 16 active, plus the
  full deterministic `virtax_proven_change` live cycle and live checks of
  the 0.4.9 approve-null and stopped-machine Read behaviour); no
  logs or
  other artifacts are retained. **Every live-run claim in this README and
  the CHANGELOG is author-reported: one person ran the suite, read the
  output and wrote the result down — no logs, recordings or other
  artifacts are retained, and nothing here was verified by a second
  party or a machine.** One scenario of that 2027-01-01 run needs its
  history stated plainly: `unknown-env-egress` (added in `e13325e` after
  the previous full run) was unrunnable as then committed — it planned a
  required variable that was never set, so Terraform aborted before the
  provider's behaviour could appear — and that run took the scenario
  from a corrected scratch copy asserting the live-true behaviour
  (resolvable unknown env/egress values plan clean, verified live with
  `uuid()`; the refusal itself is covered by unit tests). That is
  history, not the current state: the scenario has since been fixed in
  this repo — the unknown now comes from a value made in the same apply,
  so the plan shows it known after apply — and re-ran green from the
  repo script against virtax 0.1.30 (rules 16) on 2027-01-02,
  author-reported like every live claim here. The same re-run confirmed
  the configure-time warning no longer fires on a cluster that reports
  only a bare build hash. Virtax 0.1.22+
  refuses a fork whose boot disk does not descend from the point's; 0.3.9
  exposes the point's frozen `boot_disk`, so the fork recipe copies that.

## Architecture

```
Terraform CLI
   |  plugin protocol v6
   v
terraform-provider-virtax (Go, Plugin Framework)
   |-- internal/provider/   resource schemas, CRUD, import, plan modifiers
   |-- internal/client/     provider-facing types + gRPC adapter
   |-- internal/gen/        generated protobuf/gRPC clients (vendored protos)
   `-- proto/               Apache-2.0 virtax "edge" protos (see proto/NOTICE)
   |  gRPC / HTTP2 + Bearer API key
   v
virtax control API (control node :7400 or ingress :443)
```

Design choices:

- **Resource-shaped, not installer-shaped.** Each exposed API object maps to
  one Terraform resource with CRUD, drift detection, and import; unexposed API
  objects are listed under Limitations.
- **Waits on the API's own readiness.** Disk/point/host creation calls the
  `Ready` RPC; machine phase waits follow new `Cluster/Events` events with a
  periodic `Get` as fallback. The initial `Cluster/Events` request omits `After`.
  Reconnect requests set `After` from the last received position, and the client
  deduplicates overlapping events by content, excluding timestamps. Actual
  server replay behavior was not live-verified.
- **Explicit ownership.** Removing a machine leaves its disks alone, matching
  the API. Terraform destroys the machine first, then the disk resource.
- **Secret handling.** API keys are sensitive provider configuration
  (`api_key` or `VIRTAX_API_KEY`), not resource-state attributes. Secret store
  values are write-only and `Sensitive`; the API reads back names only.
  Registry credentials store a secret reference, not its password. Secret-store
  values still live in Terraform state — encrypt state at rest, and put state
  in a remote backend with locking before the first apply (the
  [getting-started guide](docs/guides/getting-started.md) walks through the
  setup). `Sensitive`
  controls Terraform's normal rendering, not arbitrary server errors or debug
  logs. A machine's plaintext `env` map is **not** `Sensitive`: its values are
  in state in the clear (use `env_secret` for anything that must not be).
- **Import-aware.** Reads reconstruct discovered fields (boot disk, network,
  and point origin for a fork when the API still reports one). Immutable
  source fields are not adopted from config on import; adding or changing one
  on an existing object requires replacement. The fork's origin is the
  exception: the cluster clears it once the fork has run, so a configured
  `point_id` an import left null is adopted in place.

## Importing existing resources

All resources support `terraform import <resource_address> <id>` except
`virtax_proven_change` (its proof lives in its state and cannot be re-derived
from the cluster; apply a new capture instead) — and, for some, a name; see
the table under "Pins, resize, and import by name":

```sh
terraform import virtax_network.app net_...
terraform import virtax_disk.nginx dsk_...
terraform import virtax_machine.web mch_...
terraform import virtax_point.snap pnt_...
terraform import virtax_host.app hst_...
terraform import virtax_public_port.http prt_...
```

Fields the API reports (phase, worker, address, size, readiness, labels/tags)
are refreshed automatically, and a machine's inside configuration (`command`,
`args`, `env`, `env_secret`, `env_from`, `secret_files`) is read back from the
cluster too, minus values that only come from the boot image. Import-time
adoption of immutable creation inputs is not supported: when the API does not
return a disk's `image`, or another immutable source and configuration
supplies one, the existing object requires replacement. Adding or changing an
immutable source also requires replacement, including when import left that
source null. The fork's `point_id` is the exception: the cluster clears a
fork's origin once it has run, so a configured `point_id` the import could not
recover is the machine's real origin and is adopted in place.

An import holds no value for an attribute the configuration sets to an
explicit empty (`command = []`, `network_id = ""`, `secret_files[].user = ""`,
an SSH key's `name = ""`), because the cluster reports no such value: empty
and omitted mean the same to it. Terraform will not let a provider plan null
for a value the configuration sets, so that import plans one in-place update
that writes the empty value to state — never a replacement — and the next
plan is clean. Removing such an empty from the configuration is the same
in-place update in reverse.

## Resources

Per-resource details, examples, and import formats live in
[`docs/resources/`](docs/resources/). Summary:

| Resource | What it manages | Notes |
|---|---|---|
| `virtax_network` | A network machines attach to | Optional IPv4 `range` fixed at create. |
| `virtax_disk` | An empty, image, URL, or copied disk | Creation waits `Ready`; `size_bytes` grows in place, never shrinks. `lost`/`lost_worker` report a disk whose worker lost its local store (virtax rules 12). |
| `virtax_machine` | A microVM | Boots from `disk_id` (`oci`/`efi`) or forks from `point_id`; `cpus`/`memory_bytes` resize; `running` starts/stops. |
| `virtax_point` | A captured point (memory + disks) | Created via `Machine/Capture`; waits `Ready`; fork with `virtax_machine.point_id` + a copy of the point's `boot_disk` (from virtax 0.1.22 the fork's boot disk must descend from the point's disk). |
| `virtax_host` | A DNS host routed to a machine port | Waits until the cluster reports `ready` (name resolves and, for `mode = "tls"`, certificate issued). |
| `virtax_public_port` | A public port allocated from a cluster range | Routes to a machine net port; `from` allowlists source blocks; allocation returns to the range on destroy. |
| `virtax_secret_store` | A store of secret values | Values are write-only and always `Sensitive`; `secret_names` reports names, never values. |
| `virtax_registry_credential` | A private-registry sign-in | Stores a secret reference, not the password; a referenced secret store still retains its values in Terraform state. |
| `virtax_ssh_key` | A public key at an SSH gateway | Authorized via `Gateway/Authorize`, revoked on destroy; a typed `KeyTwice` duplicate is refused rather than adopted during create; key identity ignores comments; Read is ID-first with public-key fallback. |
| `virtax_proven_change` | A machine change proven on forks before an approved apply promotes it | No import (the proof lives in its state); `approve` promotes, `rollback_point_id` is the escape hatch. |

All resources expose `name`, and all but `virtax_ssh_key` also expose `labels`
and `tags` (updated in place), computed when omitted so inherited labels are
kept. `virtax_disk` and `virtax_point` also take `pinned` (see below).

`virtax_machine` also exposes net-device egress policy via `egress_all` and
`egress_rules`:

```hcl
# This is NOT an allowlist: rules run in order and traffic no rule matches is
# LET OUT. The two rules below deny SMTP and pin inside traffic — everything
# else still leaves. To restrict for real, end the list with a deny to
# 0.0.0.0/0 (egress_all cannot be set beside rules, and egress_all = false
# on its own is deny-everything, not an allow-list).
resource "virtax_machine" "web" {
  name       = "web"
  disk_id    = virtax_disk.nginx.id
  network_id = virtax_network.demo.id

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

Rules are tried in order; traffic no rule matches is let out. Set
`egress_all = true`
(or omit egress on a new machine) to let everything out, or change
`egress_rules` in place. An empty `egress_rules = []` is rejected at plan
time, or at apply when the list was not known at plan and resolves to empty:
omit the attribute to have no rules.

~> **Warning:** omitting both `egress_all` and `egress_rules` on an **existing**
machine that holds rules clears its policy to allow-all. "Neither attribute
set" means no rules, so the plan shows the rules' removal and `egress_all`
going to `true` — the apply really sends that clear. To keep a machine's
rules, declare them in configuration. A new machine with neither attribute
set simply gets the default allow-all.

A value that is not known at plan time — one that depends on a resource made in
the same apply — is read from the resolved configuration at apply, so the rule
it names is the one applied. A network device made or plugged without a policy
gets everything out and reads as `egress_all = true`; a cluster that stores no
policy at all (an older build) lets nothing out and reads as
`egress_all = false`: set `egress_all = true` to open it.

## Secrets, registry credentials, SSH keys

The following is a standalone replacement example, separate from the quickstart
stack. Define the referenced `virtax_network.app` and `virtax_disk.nginx`
resources, or replace those references with your own.

Secrets are what the API offers: a store of named values, sign-ins for
private-registry pulls, and public SSH keys at a gateway. Sensitive values are
marked `Sensitive` in the schema to hide them from Terraform's normal plan and
output rendering. That marking does not sanitize arbitrary server errors or
debug logs.

```hcl
resource "virtax_secret_store" "app" {
  name = "app"
  secrets = {
    DB_PASSWORD = var.db_password          # write-only, Sensitive
    API_KEY     = var.api_key
  }
}

# The machine reads a secret as a variable and as a file.
resource "virtax_machine" "web" {
  name         = "web"
  disk_id      = virtax_disk.nginx.id
  network_id   = virtax_network.app.id
  env_secret   = { DB_PASSWORD = "${virtax_secret_store.app.id}/DB_PASSWORD" }
  secret_files = [
    { path = "/run/secrets/api-key", secret = "${virtax_secret_store.app.id}/API_KEY", mode = "0400" },
  ]
  # env_from = [virtax_secret_store.app.id]      # every secret becomes a variable
}

resource "virtax_registry_credential" "ghcr" {
  registry     = "ghcr.io"
  username     = "ci"
  secret_store = virtax_secret_store.app.id       # the password is a secret
  secret_name  = "API_KEY"
}

resource "virtax_ssh_key" "deploy" {
  gateway_id = "gtw_..."                           # vx gateway create
  # Your own public key — the example below is a placeholder: replace it,
  # or read it from a file with file(pathexpand("~/.ssh/id_ed25519.pub")).
  # Never paste a PRIVATE key here; the schema refuses private key material.
  public_key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFkHtcPEaCWOZkHX3zEbj0s3xE2gy4wHdH5eWhTpamEU my-key"
  users      = ["ubuntu"]
}
```

Creation sends the store's initial `secrets` map; updates use `SetAll` to set
exactly the configured names, so a secret left out of the map is removed. Read
back only `secret_names`, because the cluster never returns a value: refresh
detects membership changes, not value-only rotation with unchanged names. A direct OCI create sends the complete
`Inside` configuration — command, args, environment, and secret files — in the
create request, including when `running = false`. Point-fork and EFI create
requests have no `Inside` field. Create rejects non-empty `command` and `args`
on those requests before any RPC, and EFI creates and EFI forks also reject
`env`, `env_secret`, `env_from`, and `secret_files`. An OCI fork applies its
environment after create with stop/set/start (starting again when
`running = true`), so its initial create request does not contain those
settings. `running = false` is not create-stopped: it stops only after creation
and an initial boot may already have occurred. These are code-derived request
ordering guarantees, not live first-boot workload verification.

## Pins, resize, and import by name

- **Pins.** `pinned = true` on `virtax_disk` or `virtax_point` keeps it on
  every worker of its architecture (`Disk/Pin`, `Point/Pin`), so a machine or
  fork starts without fetching first. Toggling `pinned` is an in-place update:
  `Pin` when enabling and `Unpin` when disabling.
- **Resize in place.** Changing `cpus` or `memory_bytes` resizes the machine
  (`Machine/Resize`), not a replace. The cluster resizes a running machine
  only. With `running = false`, a stopped, paused or hibernated machine is
  temporarily started, resumed or woken for the resize. After a confirmed
  resize, restoration of the original phase is attempted after a fresh read.
  Resize failures also attempt restoration, but an ambiguous phase failure does
  not trigger a competing restoration RPC; the last-known state is retained and
  the phase is reported as unconfirmed. Restoration is not guaranteed, and any
  restoration failure is reported. A point fork inherits the point's size when `cpus`/`memory_bytes`
  are omitted (explicit values must match), and rejects nonzero
  `max_cpus`/`max_memory_bytes` at create. On a direct boot, a machine can grow
  only up to its ceiling: set `max_cpus` /
  `max_memory_bytes` at create to raise it (the cluster's `Resize` cannot change
  the ceiling afterwards).
- **Import by name.** `terraform import` takes a name as well as an id, where
  the name is unambiguous, for `virtax_network`, `virtax_disk`,
  `virtax_machine`, `virtax_point`, `virtax_public_port`, and
  `virtax_registry_credential`: `terraform import virtax_machine.web web`. A
  name shared by more than one object is refused, naming the candidates.

Import formats per resource (the `docs/resources/*.md` pages repeat each):

| Resource | Import ID | By name? |
|---|---|---|
| `virtax_network` | `net_...` | yes |
| `virtax_disk` | `dsk_...` | yes |
| `virtax_machine` | `mch_...` | yes |
| `virtax_point` | `pnt_...` | yes |
| `virtax_public_port` | `prt_...` | yes |
| `virtax_registry_credential` | `rgc_...` | yes |
| `virtax_secret_store` | the store's id | no (by id) |
| `virtax_host` | `hst_...` | no (by id) |
| `virtax_ssh_key` | `GATEWAY_ID\|PUBLIC_KEY` or `GATEWAY_ID\|shk_...` | n/a |

## Performance

The author's observations indicate that apply time is dominated by the
cluster, not the provider. The figures below are **author-reported,
approximate, single-observation numbers**, not a
benchmark: they come from watching individual applies during development, not
from a controlled, repeated measurement, and no timing artifacts are retained.

What the author reported, and on what:

- **Cluster under test:** a single-node virtax **0.1.23** cluster (one
  control node and one worker on the same host), December 2026.
- **Topology:** small — the `demo` stack (one network, one image disk, one
  machine) and a 16-resource stack used during development.
- **What was reported:** a `demo` apply took on the order of **20 seconds**,
  almost all of it the disk's OCI image fetch and the VM boot; refreshing and
  planning the 16-resource stack felt **sub-second**. The claim that the
  provider's own RPCs are in the millisecond range was not separately measured.
- **Caveats:** these were not timed with a stopwatch across repeated runs,
  the image cache was warm for some observations and cold for others, and no
  cache state was recorded per measurement. Treat them as ballpark figures,
  not as precise numbers.

The provider retains cached clients per distinct endpoint/key/CA configuration
and wait timeout for the provider process lifetime, without eviction or close.
For HTTPS endpoints, CA contents also participate in cache identity; plaintext
endpoints ignore the CA file. gRPC channels are lazy and reconnectable, so this
is retained-client reuse, not a guarantee that one connection lasts for the
process lifetime or evidence of credential disclosure. `scripts/benchmark.sh` measures
aggregate wall-clock time for each stack's apply, refresh-plan, and destroy;
it does **not** measure individual provider RPC latency. To get aggregate
numbers for your own cluster, run it against that cluster and record the
virtax version, cluster size, run count, and cache state alongside them.

## Data sources

Look up objects that already exist on the cluster, by `id` or by `name`:

```hcl
data "virtax_machine" "web" { name = "web" }
data "virtax_network" "net" { name = "demo" }
data "virtax_disk" "boot"   { id   = "dsk_..." }
data "virtax_point" "snap"  { name = "before-upgrade" }
data "virtax_host" "app"    { name = "app" }
data "virtax_public_port" "p" { id = "prt_..." }

output "web_ip" { value = data.virtax_machine.web.ip_address }
```

Name lookups list and filter through the API; if more than one object has the
same name, the data source returns an error asking for the `id` instead.

## Example stacks

- `examples/demo` — network + nginx image disk + running machine. Copy its
  `main.tf`, export `VIRTAX_API`/`VIRTAX_API_KEY`, apply.
- `examples/proven-change` — a deterministic TEST AGENT proves a marker-file
  change on forks; the approve promotes it. Runs with no LLM, key, or network.
- `examples/web-server` — an nginx machine behind a public port, a point
  captured before a simulated upgrade, and a fork booted from it. `curl` the
  public port and fork from the point. See its README.
- `examples/point-fork` — captures a point of a running machine, copies its
  boot disk, and forks a second machine from the point.
- `examples/incident-fork` — preserves an affected machine as a point, forks
  an analysis machine from it, and keeps the machine's public port a
  detachable resource a second read-only configuration can check by name
  (the fork is NOT put on the affected machine's public address; see the
  note in its main.tf).
- `examples/migration-dry-run` — captures the app machine before a migration
  and rehearses the steps on a fork, leaving the app machine unmutated.
- `examples/pr-preview` — a per-PR preview machine behind a public port, with
  a fork of the last known-good build to compare against; one stack per PR
  number.
- `examples/host` — shows the `virtax_host` shape; host readiness needs a
  delegated DNS zone and, for `mode = "tls"`, certificate issuance (kept
  commented out so a local cluster demo doesn't hang in `Host/Ready`).

## Packaging

- [`docs/`](docs/) — Registry-style index, per-resource, and per-data-source
  pages with examples and import instructions.
- [`terraform-registry-manifest.json`](terraform-registry-manifest.json) —
  declares Terraform plugin protocol `6.0`.
- [`.goreleaser.yml`](.goreleaser.yml) and
  [`.github/workflows/release.yml`](.github/workflows/release.yml) — build,
  archives and a checksum file, and GPG-sign that checksum file on a `v*` tag.
  The workflow expects `GPG_PRIVATE_KEY` and `PASSPHRASE` repository secrets; no
  key is created or published by this repository.
- [`CHANGELOG.md`](CHANGELOG.md) — the release history.
- [`LICENSE`](LICENSE) — Apache-2.0, with proto attribution to
  `boxd-sh/virtax` / Azin Tech in `proto/NOTICE`.
- `demo.mp4` — a 54-second terminal-style demo video, in the repository root.
  It is a historical recording, not re-verified against the current provider.
  To replace it: run `scripts/acceptance.sh` (its `demo` scenario is the
  scripted walkthrough), capture the run with a terminal recorder
  (`asciinema rec` + `agg demo.cast demo.mp4`, or `ffmpeg -f x11grab` over a
  tmux pane), keep it under ~10 MiB, and attach it to the GitHub release when
  tagging (a `gh release upload v0.x.y demo.mp4 --clobber` after GoReleaser's
  step, or as part of the same release draft). The README embeds the release
  asset URL, so the new file must carry the same name.

Published on the Terraform Registry as
[`munirlv1/virtax`](https://registry.terraform.io/providers/munirlv1/virtax).

## Limitations

- **The cluster must be reachable.** The provider is a client of a running
  virtax cluster's control API; it does not install or bootstrap a cluster
  (that is `virtaxinstall`'s job).
- **Resource coverage.** Networks, disks, machines, points, hosts, public
  ports, secret stores, SSH keys, registry credentials, and proven changes
  are implemented,
  plus `egress_all`/`egress_rules` on `virtax_machine`. Gateways (as their own
  resource), zones, certificates, machine move/back, and EFI-specific options
  are not exposed yet; a gateway is managed with `vx` and its keys with
  `virtax_ssh_key`.
- **Host readiness requires DNS; TLS also requires certificate issuance.** A
  local cluster without a delegated zone creates the host but `Ready` remains
  pending; for `mode = "tls"`, certificate issuance is also required. The
  provider deliberately waits rather than claiming success.
- **Fork provenance after start.** The API clears `machine.from` once a fork
  runs, so importing a running fork cannot recover `point_id` from the API.
  A configured `point_id` on such a machine is its real origin and is adopted
  in place on the next apply.
- **Omitting an Optional+Computed attribute keeps the old value.** On every
  resource, an attribute you leave out of the configuration keeps the value
  the resource already holds — the cluster is not asked to clear it. This is
  Terraform's plan behavior for Optional+Computed, and it matters where a
  clear is meaningful: removing `users` from a `virtax_ssh_key` leaves the
  authorized users in place (and an *omitted* `users` on a new key means ANY
  user may sign in — an explicit `users = []` authorizes no one; write the
  users you mean); clearing `env` on a `virtax_machine` is a
  replacement whose new request carries no variables, but omitting
  `secret_files` keeps the mounts. To clear, set the empty value explicitly
  where the API accepts one (`users = []`, `machine_id = ""` on a host or
  public port), or remove the resource.
- **Some replaces are chosen over in-place RPCs.** `env`/`env_secret`/
  `env_from`/`secret_files`/`network_id` on `virtax_machine`, `mode`/`wakes`/
  `proxy_protocol`-adjacent fields on `virtax_host` force replacement even
  where the cluster has an RPC for parts of the change, so the running value
  stays provable from configuration. `proxy_protocol` itself is the
  exception: it is switched in place through the cluster's
  `Host/ProxyProtocol` RPC.
- **Sensitive values live in state.** Secret-store values are `Sensitive` and
  stored in Terraform state; encrypt state at rest. The provider `api_key` is
  sensitive configuration, not a resource-state attribute. `Sensitive` does
  not sanitize arbitrary server errors or debug logs.
- **Live scenarios are manual.** CI runs formatting, build, vet, unit tests,
  lint, govulncheck, the provider binary build, a protoc drift check,
  shellcheck over `scripts/*.sh`, and fmt/validate checks for example
  configurations and per-resource/per-data-source snippets on pushes to
  `main` and pull requests; the
  live-cluster scenarios in
  `scripts/acceptance.sh` run against a cluster you provide, manually.
- **Unit tests are end-to-end for 5 of the 10 resources.** The in-memory fake
  of the control API drives full create/read/update/delete/import lifecycles
  for network, disk, machine, and registry credential (whose fake server also
  covers drift and read-of-removed), and the proven-change resource runs its
  whole prove/promote/destroy story against the same fake's exec streams and
  a small modeled filesystem; the other resources are covered by
  mapping, validation, and plan-modifier unit tests rather than end-to-end
  runs, and no fake can catch protocol or live-cluster behavior it got wrong.

## Development

```sh
go build ./...
go test ./...
go vet ./...

# Regenerate the gRPC clients from the vendored protos (optional; internal/gen
# is committed, so this is only needed after a proto change). Requires protoc
# and the Google well-known includes (google/protobuf/*.proto). The script
# checks standard include locations; set PROTOC_INCLUDE to their directory for
# a nonstandard protoc installation.
go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.6
go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.6.2
./scripts/gen-proto.sh

# Full live acceptance suite against a cluster (manual). Requires VIRTAX_API,
# VIRTAX_API_KEY, TF_CLI_CONFIG_FILE, and terraform, vx, jq, openssl, python3,
# ssh-keygen on PATH; see .github/workflows/acceptance.yml.
./scripts/acceptance.sh
```

Protos under `proto/` are vendored from the Apache-2.0 edge of
[boxd-sh/virtax](https://github.com/boxd-sh/virtax); see `proto/NOTICE`.
Generated clients live in `internal/gen/` and are regenerated by
`scripts/gen-proto.sh`.

## License

Apache-2.0.
