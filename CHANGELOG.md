# Changelog

All notable changes to `terraform-provider-virtax` are recorded here.

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/)
and the project uses [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.3.10] - 2026-12-27

Verified against virtax 0.1.23 at rules 12 (full acceptance suite green,
three runs). No provider changes were needed for the rules raise itself.

### Added

- **`virtax_disk` and `data.virtax_disk` expose the disk's lost state**:
  computed `lost` and `lost_worker`, matching the marker virtax 0.1.23
  rules 12 puts on a disk whose data a worker has lost.

## [0.3.9] - 2026-12-27

Verified against virtax 0.1.22 (in-place cluster upgrade from 0.1.21; full
acceptance suite green). Virtax 0.1.22 refuses a machine made from a point
over a disk that is not the point's, so the old fork recipe — copy the live
boot disk — is rejected.

### Added

- **`virtax_point` and `data.virtax_point` expose the point's frozen
  `boot_disk`**. Forks copy that: `copy_of = virtax_point.<point>.boot_disk`.
  Examples and docs updated to the recipe 0.1.22 accepts.

## [0.3.8] - 2026-12-26

### Fixed

- **An unknown `egress_rules` no longer flips `egress_all` at apply.** When
  `egress_rules` was not known at plan (one that depends on a resource made
  in the same apply) and `egress_all` was not configured, the saved plan and
  the plan Terraform re-made at apply could disagree on `egress_all`, and the
  apply failed with "Provider produced inconsistent final plan". The plan
  now leaves `egress_all` unknown as well, so Terraform refines it at apply
  and one apply converges.

### Changed

- Docs: three resource pages say the plan-time refusal of an unknown-at-plan
  value also happens at apply.

## [0.3.7] - 2026-12-26

### Fixed

- **A disk or machine source that is unknown at plan no longer fails the
  apply.** A `point_id`, `image`, `url` or `copy_of` that Terraform has not
  resolved at plan time (one that depends on a point or disk made in the same
  apply) plans the replacement it may need, instead of an update that failed
  at apply after the new point or disk had been created. A value that
  resolves to the one the resource already has still replaces it, because the
  plan cannot tell the two apart. Import behaviour is unchanged.
- **`egress_all` unknown at plan on a machine that holds rules** now plans
  the removal of those rules, which is what the apply does, instead of
  failing the apply.

### Changed

- Docs and schema descriptions say when a value that is not known at plan
  time plans a replacement, and that an empty `egress_rules` list is refused
  at plan time, or at apply when the list was unknown at plan.

## [0.3.6] - 2026-12-26

### Fixed

- **Egress values that are unknown at plan** (for example one that depends on
  a disk made in the same apply) no longer fail the plan or the apply: the
  plan leaves the value unknown, Terraform refines it at apply, and the checks
  that cannot run at plan run on the resolved value instead.
- **Removing `egress_rules` with `egress_all` unset converges.** Omitting the
  attribute means no rules, on a new machine and on an existing one: the plan
  shows the removal (`egress_all` goes to `true`) and the apply clears the
  policy, so the next plan is clean. Before, every plan reported an update
  that never converged.

## [0.3.5] - 2026-12-26

### Fixed

- **Empty `egress_rules = []` is rejected at plan time** ("Omit egress_rules
  to have no rules") instead of failing the plan. The API has no empty rule
  list to store, and Terraform will not let the provider plan null for a
  value the configuration sets.
- **Import of machines with explicit empty values** (`network_id = ""`,
  `ssh_key.name = ""`, `secret_files[].user = ""`) no longer plans a
  replacement: it plans one in-place update that writes the empties to state,
  and the next plan is clean. Removing an explicit empty from the
  configuration is the same update in reverse.
- **In-progress phase windows.** A machine still starting, stopping, resuming
  or hibernating is waited for until it reaches the phase the plan wants, so
  applying to it no longer fails with "the machine cannot do this in the
  phase it is in". A failed resize's rollback stop is reported instead of
  being silently discarded.

## [0.3.4] - 2026-12-26

### Fixed

- **Resize of a stopped, paused or hibernated machine works.** The machine is
  brought to `running` first (start/resume/wake), resized, and stopped again
  when the plan wants it stopped; a failed resize puts a machine that was
  brought up only for it back to `stopped`. Before, every size change on a
  non-running machine was refused by the cluster.
- **`secret_files[].mode` must be the canonical octal spelling** the API
  reports (`0` plus the shortest octal form), so `"400"` no longer loops
  state between two spellings and forces a replacement on every apply.
- **`public_port.address = ""` is rejected at plan time** (the API always
  reports the address it picked); `egress_rules[].ports = []` and
  `secret_files[].user = ""` are kept as the configured empty value instead
  of forcing a replacement.
- **Import of a targetless `public_port`** seeds `net`/`target_port` from the
  schema defaults, so import plus plan is clean.

## [0.3.3] - 2026-12-26

### Fixed

- **Targetless and detached `public_port` apply cleanly.** A port the API
  reports without a target reads as no target; a targetless create and a
  detach by clearing `machine_id` both leave a clean plan.
- **Explicitly empty machine `inside` collections** (`command = []`,
  `args = []`, `env = {}`, `env_secret = {}`, `env_from = []`,
  `secret_files = []`) stay empty in state instead of forcing an endless
  replacement. An out-of-band clear still shows as drift.
- **Out-of-band label/tag clears are no longer masked** as "No changes".
- **Validators.** `max_cpus`, `max_memory_bytes` and ports are range-checked;
  `machine.kind`, `host.mode` and `public_port.protocol` accept only their
  documented values; empty values on `public_port.from`, `ssh_key.users`,
  `ssh_key.name`, `machine.network_id`, `host.machine_id` and
  `public_port.machine_id` are kept as configured instead of forcing
  replacements. An empty registry `username` is refused at plan time, as the
  cluster refuses it.
- **The `secret_store.secrets` description** no longer claims Terraform
  encrypts local state; it says the values are sensitive and stored in state,
  which should be encrypted at rest.
- **Paused and hibernated machines reconcile.** Applying to a paused machine
  resumes it and to a hibernated one wakes it; removing a paused machine
  stops it first.

## [0.3.2] - 2026-12-26

### Fixed

- **`running = false` on create** is honoured: the machine is stopped right
  after create, with or without an environment.
- **A machine's `inside` configuration is read back** (`command`, `args`,
  `env`, `env_secret`, `env_from`, `secret_files`), so importing a machine
  with one no longer plans a destroy/create and an out-of-band environment
  change shows as drift. `secret_files[].user` reaches the API; before, it
  was silently dropped. Empty collections (`labels = {}`, `tags = []`,
  `name = ""`) clear the old value instead of silently keeping it.
- **A `public_port` detached out of band** reads as no target, so the next
  plan re-points it.
- **Transient gRPC errors are retried** on every read and wait, so one
  `UNAVAILABLE` mid-apply no longer fails the run.
- **`https://host:port` endpoints** dial the port given and honour
  `ca_cert_file`.
- **`ssh_key` `users`/`name` force replacement**, so a configuration that
  differs from an adopted key's values applies instead of leaving a permanent
  diff.
- **A one-shot command plus an environment no longer hangs create**: the
  environment is set while the machine is stopped, which is then started only
  when the plan wants it running.
- **Egress on a cluster that stores no policy** can be set, and a machine
  without a net device reads `egress_all = true` so its plan and state agree.
- **Plan-time validation** for disk sources (exactly one of `size_bytes`,
  `image`, `url`, `copy_of`), sizes, ports, and octal file modes.
- **A fork keeps the point's `cpus`/`memory_bytes`** in state, so an imported
  running fork is no longer planned down to the schema default; `kind` is
  read on import instead of planning a replacement.

### Removed

- Unused client methods and helpers, folded into their single call sites. No
  behaviour change.

## [0.3.1] - 2026-12-26

### Fixed

- **Transient retry actually applies to reads and waits**: one
  `UNAVAILABLE`/`GOAWAY` during a long apply is retried (4 tries, 100 ms
  doubling, transient statuses only) instead of failing the run. The machine
  event stream re-opens from the last kept event after a transient drop
  instead of falling back to polling.

### Removed

- Dead client methods and struct fields no code read; helper bodies folded
  into their single call. Same RPCs, same order, same error text.

## [0.3.0] - 2026-12-26

### Fixed

- **`virtax_ssh_key` import and Read.** Import writes the cluster's real
  `shk_` id, fingerprint, users and name, so the first plan is empty; Read
  refreshes from the cluster, so a key revoked out of band drops from state
  and the next plan recreates it. A gateway that already holds the key is
  adopted instead of failing the apply.
- **`virtax_machine` update order.** The machine is described, then resized,
  then started/stopped, then egress is applied, so one change that both stops
  the machine and changes egress lands the egress against the stopped
  machine.
- **Fork capacity.** A point fork keeps the point's size in state, so the
  schema default can no longer plan a silent resize of a larger fork.
- **`virtax_host` detach.** Clearing `machine_id` detaches the host even when
  `port` is set, so a host can be returned to "not routed" declaratively.

### Added

- Unit tests for state mapping, egress parsing, retry classification and
  SSH-key import parsing.
- Bounded retry with backoff on transient gRPC errors for the idempotent
  reads; creates are not retried.
- `virtax_public_port.target_port` range validator (1–65535).

### Changed

- A non-`https://` endpoint raises a provider warning: the API key and every
  call travel unencrypted (normal inside the cluster network).
- `wait_timeout_seconds = 0` is documented as `600`, not "no wait".

## [0.2.0] - 2026-12-26

### Added

- Secret handling: `virtax_secret_store` (write-only, always `Sensitive`,
  `secret_names` reports names only), `virtax_registry_credential` (the
  password is a secret, so no password enters state), `virtax_ssh_key`
  (authorized at a gateway, revoked on destroy), and `virtax_machine`
  secret reading via `env_secret`, `env_from` and `secret_files` — applied
  before the machine's first start.
- `virtax_machine` resize ceiling (`max_cpus`, `max_memory_bytes`) set at
  create, so a later resize grows in place instead of failing.
- `pinned` on `virtax_disk` and `virtax_point`; toggling is an in-place
  update.
- Import by name (as well as by id) for network, disk, machine, point, public
  port, and registry credential; an ambiguous name is refused, naming the
  candidates.
- CI and manual acceptance workflows, and `examples/web-server`.

### Changed

- `name`, `labels`, and `tags` are computed when omitted, so a point or fork
  that inherits labels from its source keeps them instead of planning a diff.
- The provider keeps one gRPC connection for a run, re-created only when the
  settings change.

### Fixed

- A point captured from a machine that has labels no longer fails the apply
  with "Provider produced inconsistent result after apply".

## [0.1.0] - 2026-12-26

### Added

- Provider for the virtax control API (gRPC) with `endpoint`, `api_key`,
  `ca_cert_file`, and `wait_timeout_seconds` configuration.
- Resources: `virtax_network`, `virtax_disk`, `virtax_machine` (OCI/EFI
  machines and point forks; resize; start/stop; egress policy for net0),
  `virtax_point`, `virtax_host`, and `virtax_public_port`.
- Data sources: `virtax_machine`, `virtax_network`, `virtax_disk`, and
  `virtax_point`, by `id` or `name`.
- Import support for all resources, with immutable-source adoption on import.
- Unit tests, example stacks, Registry-ready documentation under `docs/`, and
  release tooling.
