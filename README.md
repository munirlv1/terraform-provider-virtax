# terraform-provider-virtax

[![CI](https://github.com/munirlv1/terraform-provider-virtax/actions/workflows/ci.yml/badge.svg)](https://github.com/munirlv1/terraform-provider-virtax/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/munirlv1/terraform-provider-virtax?sort=semver)](https://github.com/munirlv1/terraform-provider-virtax/releases/latest)
[![Registry](https://img.shields.io/badge/registry-munirlv1%2Fvirtax-844FBA?logo=terraform)](https://registry.terraform.io/providers/munirlv1/virtax)
[![License](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)

![Architecture: Terraform drives the provider, which calls the virtax control API over gRPC to manage cluster resources](.github/assets/architecture-light.svg#gh-light-mode-only)
![Architecture: Terraform drives the provider, which calls the virtax control API over gRPC to manage cluster resources](.github/assets/architecture-dark.svg#gh-dark-mode-only)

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

**9 resources:**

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

**4 data sources:** `virtax_machine`, `virtax_network`, `virtax_disk`,
`virtax_point` — look up existing cluster objects by `id` or by `name`.

## Quickstart

Prerequisite: a running virtax cluster you can reach, with an API key
(`vx key create`, or the operator key). Terraform 1.5+.

```hcl
terraform {
  required_providers {
    virtax = {
      source = "munirlv1/virtax"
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
    "munirlv1/virtax" = "/path/to/terraform-provider-virtax"
  }
  direct {}
}
TF
export TF_CLI_CONFIG_FILE=/tmp/dev.tfrc
cd examples/demo && terraform apply
```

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

A 54-second terminal-style walkthrough ([`demo.mp4`](https://github.com/munirlv1/terraform-provider-virtax/releases/download/v0.3.10/demo.mp4)):

https://github.com/user-attachments/assets/d1f899ba-a2a4-4070-a13a-41d92b1a1c23

Against a live cluster it declares a network, disk, and
machine, applies, proves the machine is running with nginx answering inside
it, shows a second plan with no changes, captures a point and forks a clone
from it, then destroys everything and verifies the inventories are empty.

## Hackathon scope and verification

This provider was built solo during the **virtax holiday hackathon**
(Dec 2026 – Jan 2027). What it does today stands on its own: 9 resources and
4 data sources over the cluster's gRPC control API, machine egress policy
(`egress_all`/`egress_rules`), write-only secret handling, pins, full CRUD
with wait-for-ready semantics, in-place resize, import (by id and, where
unambiguous, by name), and drift refresh. Registry packaging lives in
[`docs/`](docs/), the manifest, GoReleaser config, CI/release workflows, and
[`CHANGELOG.md`](CHANGELOG.md).

The hackathon served as the verification exercise for all of this. The
evidence, which remains valid after the event:

- Unit tests run in CI on every push
  ([`.github/workflows/ci.yml`](.github/workflows/ci.yml)).
- The live acceptance suite,
  [`scripts/acceptance.sh`](scripts/acceptance.sh) (25 named scenarios plus
  the demo stack), applies real resources against a cluster you provide and
  is run manually
  ([`.github/workflows/acceptance.yml`](.github/workflows/acceptance.yml)) —
  not on every push. Each scenario ends with a clean plan and a destroy, and
  the suite checks the cluster's inventories are empty again.
- The suite was last run green against a single-node virtax **0.1.23**
  cluster with rules 12 active on 2026-12-27 (and against 0.1.21, 0.1.22
  and 0.1.23 during development). Virtax 0.1.22+ refuses a fork whose boot disk does not
  descend from the point's; 0.3.9 exposes the point's frozen `boot_disk`, so
  the fork recipe copies that.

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

- **Resource-shaped, not installer-shaped.** Every API object maps to one
  Terraform resource with CRUD, drift detection, and import.
- **Waits on the API's own readiness.** Disk/point/host creation calls the
  `Ready` RPC; machine phase waits follow the `Cluster/Events` stream (replaying
  kept events for that machine) with a periodic `Get` as fallback.
- **Explicit ownership.** Removing a machine leaves its disks alone, matching
  the API. Terraform destroys the machine first, then the disk resource.
- **Secret handling.** API keys are provider configuration (`api_key` or
  `VIRTAX_API_KEY`) and are marked sensitive. Secret store values are
  write-only and `Sensitive`; the provider never prints them and only ever
  reads back names. Registry passwords point at a secret, never carrying the
  value. Sensitive values still live in your state file — encrypt state at
  rest. A machine's plaintext `env` map is **not** `Sensitive`: its values
  are in state in the clear (use `env_secret` for anything that must not be).
- **Import-aware.** Reads reconstruct discovered fields (boot disk, network,
  and point origin for a fork when the API still reports one); immutable
  source fields can be adopted from config when an API omits them.

## Importing existing resources

All resources support `terraform import <resource_address> <id>` (and, for
some, a name; see the table under "Pins, resize, and import by name"):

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
cluster too, minus values that only come from the boot image. Immutable
creation inputs such as a disk's `image`, a fork's `point_id`, or a machine's
`disk_id` are adopted from the Terraform configuration when the API does not
return them.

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
| `virtax_host` | A DNS host routed to a machine port | Waits until the cluster reports `ready` (name resolves + certificate issued). |
| `virtax_public_port` | A public port allocated from a cluster range | Routes to a machine net port; `from` allowlists source blocks; allocation returns to the range on destroy. |
| `virtax_secret_store` | A store of secret values | Values are write-only and always `Sensitive`; `secret_names` reports names, never values. |
| `virtax_registry_credential` | A private-registry sign-in | The password is a secret in a store; no password ever enters state. |
| `virtax_ssh_key` | A public key at an SSH gateway | Authorized via `Gateway/Authorize`, revoked on destroy; adopts a key the gateway already has; Read refreshes from the cluster. |

All resources expose `name`, and all but `virtax_ssh_key` also expose `labels`
and `tags` (updated in place), computed when omitted so inherited labels are
kept. `virtax_disk` and `virtax_point` also take `pinned` (see below).

`virtax_machine` also exposes net-device egress policy via `egress_all` and
`egress_rules`:

```hcl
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
`egress_all = false` with no rules to let nothing out, set `egress_all = true`
(or omit egress on a new machine) to let everything out, or change
`egress_rules` in place. An empty `egress_rules = []` is rejected at plan
time, or at apply when the list was not known at plan and resolves to empty:
omit the attribute to have no rules. Omitting it on an existing machine
means no rules too, so the rules it holds are cleared and the plan shows that
removal (`egress_all` goes to `true`); declare the policy you want to keep. A
value that is not known at plan time — one that depends on a resource made in
the same apply — is read from the resolved configuration at apply, so the rule
it names is the one applied. A network device made or plugged without a policy
gets everything out and reads as `egress_all = true`; a cluster that stores no
policy at all (an older build) lets nothing out and reads as
`egress_all = false`: set `egress_all = true` to open it.

## Secrets, registry credentials, SSH keys

Secrets are what the API offers: a store of named values, sign-ins for
private-registry pulls, and public SSH keys at a gateway. Sensitive values are
marked `Sensitive` in the schema and never appear in plan output or logs.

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
  public_key = file("~/.ssh/id_ed25519.pub")
  users      = ["ubuntu"]
}
```

The store's `secrets` set exactly the configured values: a
secret left out of the map is removed. Read back only `secret_names`, because
the cluster never returns a value. A machine reads its environment when it
starts, so `terraform apply` sets the environment, then starts the machine, and
the first boot already sees the secret variables and files.

## Pins, resize, and import by name

- **Pins.** `pinned = true` on `virtax_disk` or `virtax_point` keeps it on
  every worker of its architecture (`Disk/Pin`, `Point/Pin`), so a machine or
  fork starts without fetching first. Toggling `pinned` is an in-place update
  (`Unpin`).
- **Resize in place.** Changing `cpus` or `memory_bytes` resizes the machine
  (`Machine/Resize`), not a replace. The cluster resizes a running machine
  only, so a stopped, paused or hibernated machine is started, resumed or
  woken for the resize and stopped again when the plan wants it stopped. A
  machine can grow only up to its ceiling: set `max_cpus` / `max_memory_bytes`
  at create to raise it (the cluster's `Resize` cannot change the ceiling
  afterwards).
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

Apply time is dominated by the cluster, not the provider. The figures below
are **approximate, single-observation numbers**, not a benchmark: they come
from watching individual applies during development, not from a controlled,
repeated measurement.

What was observed, and on what:

- **Cluster under test:** a single-node virtax **0.1.23** cluster (one
  control node and one worker on the same host), December 2026.
- **Topology:** small — the `demo` stack (one network, one image disk, one
  machine) and a 16-resource stack used during development.
- **What was seen:** a `demo` apply took on the order of **20 seconds**,
  almost all of it the disk's OCI image fetch and the VM boot; refreshing and
  planning the 16-resource stack felt **sub-second**. The provider's own RPCs
  are in the millisecond range.
- **Caveats:** these were not timed with a stopwatch across repeated runs,
  the image cache was warm for some observations and cold for others, and no
  cache state was recorded per measurement. Treat them as ballpark figures
  that show where the time goes (the cluster), not as precise numbers.

The provider keeps one gRPC connection (with keepalive) for a run and
re-creates it only when the settings change. To get numbers you can trust for
your own cluster, measure with `scripts/benchmark.sh` against it, and record
the virtax version, cluster size, run count, and cache state alongside them.

## Data sources

Look up objects that already exist on the cluster, by `id` or by `name`:

```hcl
data "virtax_machine" "web" { name = "web" }
data "virtax_network" "net" { name = "demo" }
data "virtax_disk" "boot"   { id   = "dsk_..." }
data "virtax_point" "snap"  { name = "before-upgrade" }

output "web_ip" { value = data.virtax_machine.web.ip_address }
```

Name lookups list and filter through the API; if more than one object has the
same name, the data source returns an error asking for the `id` instead.

## Example stacks

- `examples/demo` — network + nginx image disk + running machine. Copy its
  `main.tf`, export `VIRTAX_API`/`VIRTAX_API_KEY`, apply.
- `examples/web-server` — an nginx machine behind a public port, a point
  captured before a simulated upgrade, and a fork booted from it. `curl` the
  public port and fork from the point. See its README.
- `examples/point-fork` — captures a point of a running machine, copies its
  boot disk, and forks a second machine from the point.
- `examples/host` — shows the `virtax_host` shape; host readiness needs a
  delegated DNS zone (kept commented out so a local cluster demo doesn't hang
  in `Host/Ready`).

## Packaging

- [`docs/`](docs/) — Registry-style index, per-resource, and per-data-source
  pages with examples and import instructions.
- [`terraform-registry-manifest.json`](terraform-registry-manifest.json) —
  declares Terraform plugin protocol `6.0`.
- [`.goreleaser.yml`](.goreleaser.yml) and
  [`.github/workflows/release.yml`](.github/workflows/release.yml) — build,
  checksum, and GPG-sign release archives on a `v*` tag. The workflow expects
  `GPG_PRIVATE_KEY` and `PASSPHRASE` repository secrets; no key is created or
  published by this repository.
- [`CHANGELOG.md`](CHANGELOG.md) — the release history.
- [`LICENSE`](LICENSE) — Apache-2.0, with proto attribution to
  `boxd-sh/virtax` / Azin Tech in `proto/NOTICE`.
- `demo.mp4` — a 54-second terminal-style demo video, in the repository root.

Published on the Terraform Registry as
[`munirlv1/virtax`](https://registry.terraform.io/providers/munirlv1/virtax).

## Limitations

- **The cluster must be reachable.** The provider is a client of a running
  virtax cluster's control API; it does not install or bootstrap a cluster
  (that is `virtaxinstall`'s job).
- **Resource coverage.** Networks, disks, machines, points, hosts, public
  ports, secret stores, SSH keys, and registry credentials are implemented,
  plus `egress_all`/`egress_rules` on `virtax_machine`. Gateways (as their own
  resource), zones, certificates, machine move/back, and EFI-specific options
  are not exposed yet; a gateway is managed with `vx` and its keys with
  `virtax_ssh_key`.
- **Host readiness requires DNS + certificate issuance.** A local cluster
  without a delegated zone creates the host but `Ready` remains pending; the
  provider deliberately waits rather than claiming success.
- **Fork provenance after start.** The API clears `machine.from` once a fork
  runs, so importing a running fork cannot recover `point_id` from the API;
  the provider adopts it from configuration when present.
- **Sensitive values live in state.** `api_key` and secret-store values are
  `Sensitive` (never in plan output or logs) but are stored in your state
  file; encrypt state at rest.
- **Live scenarios are manual.** The unit tests run in CI on every push; the
  live-cluster scenarios in `scripts/acceptance.sh` run against a cluster you
  provide, not on every push.

## Development

```sh
go build ./...
go test ./...
go vet ./...

# Regenerate the gRPC clients from the vendored protos (optional; internal/gen
# is committed, so this is only needed after a proto change)
go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.6
go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.6.2
./scripts/gen-proto.sh

# Full live acceptance suite against a cluster (manual; needs VIRTAX_API +
# VIRTAX_API_KEY + terraform + vx; see .github/workflows/acceptance.yml)
./scripts/acceptance.sh
```

Protos under `proto/` are vendored from the Apache-2.0 edge of
[boxd-sh/virtax](https://github.com/boxd-sh/virtax); see `proto/NOTICE`.
Generated clients live in `internal/gen/` and are regenerated by
`scripts/gen-proto.sh`.

## License

Apache-2.0.
