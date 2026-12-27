# Changelog

All notable changes to `terraform-provider-virtax` are recorded here.

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/)
and the project uses [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [0.3.9] - 2026-12-27

Verified against virtax 0.1.22 (in-place cluster upgrade from 0.1.21; full
acceptance suite green). 0.1.22 / rules 11 refuses a machine made from a
point over a disk that is not the point's, so the old fork recipe — copy
the live boot disk — is rejected with "the devices do not line up with
the point the machine is to start from".

### Added

- **`virtax_point` and `data.virtax_point` expose computed `boot_disk`**,
  the point's frozen boot disk. Forks copy that:
  `copy_of = virtax_point.<point>.boot_disk`. Examples and docs updated
  to the recipe 0.1.22 accepts.

## [0.3.8] - 2026-12-26

A fix-first round (REVIEW-GLM7.md): closes §2, another unknown-at-plan edge in
the egress policy that the 0.3.7 round's own acceptance did not reach, and
takes the review's zero-risk notes in the same round. The 0.3.7 release called
§2.1 "the last unknown-at-plan edge"; it was not, and this round's finding is
the proof.

### Fixed

- **An unknown `egress_rules` no longer flips `egress_all` at apply.** When
  `egress_rules` was not known at plan and `egress_all` was not configured,
  `ModifyPlan` left `egress_all` at the prior value, but the resolved rule
  list decides it at apply: a non-empty list means `false`, null means the
  default `true`. The saved plan and the plan Terraform re-made at apply then
  disagreed on a known primitive, and the apply failed with "Provider produced
  inconsistent final plan" on two shapes: adding an unknown rule list to a
  machine that holds none (`was cty.True, but now cty.False`) and an unknown
  list that resolves to null on a machine that holds rules (`was cty.False,
  but now cty.True`). `ModifyPlan` now plans `egress_all` unknown as well, so
  Terraform refines it at apply and one apply converges.

### Changed

- Acceptance: a new scenario applies an unknown rule list to a machine that
  holds no rules, asserting `~ egress_all = true -> (known after apply)`, one
  clean apply and a clean plan, then the mirror shape, a conditional list that
  is unknown at plan and resolves to null on a machine that holds rules,
  asserting `~ egress_all = false -> (known after apply)`, one clean apply and
  a clean plan.
- Acceptance: the exit trap's by-ID fallback now knows secret stores and
  registry credentials, and removes a store last, once nothing refers to it.
- Docs: `docs/resources/disk.md`, `docs/resources/public_port.md` and
  `docs/resources/registry_credential.md` say the plan-time refusal also
  happens at apply when the value was not known at plan. The `point_id`,
  `image`, `url` and `copy_of` schema descriptions mention the
  unknown-at-plan replacement, as `docs/resources/machine.md` and
  `docs/resources/disk.md` already did.

## [0.3.7] - 2026-12-26

A fix-first round (REVIEW-GLM6.md): closes §2.1, one unknown-at-plan edge,
and one more of the same class found while extending the acceptance; the
review's zero-risk notes are taken in the same round.

### Fixed

- **Source values unknown at plan (§2.1).** A `point_id`, `image`, `url` or
  `copy_of` that Terraform has not resolved at plan time (for example one that
  depends on a point or a disk made in the same apply) on an existing machine
  or disk plans the replacement it may need, instead of an update that failed
  at apply with "inconsistent final plan" after the new point or disk had been
  created. This is what the framework's own `RequiresReplace` does with an
  unknown value, and a value that resolves to the one the resource already has
  still replaces it, because the plan cannot tell the two apart. The import
  behaviour is unchanged: a known configured value on a state that holds none
  is still adopted in place, and an unknown one is adopted at apply, once it
  is known, so an imported disk whose source is made in the same apply is not
  replaced.
- **`egress_all` unknown at plan on a machine that holds rules.** Found while
  pinning the acceptance of the 0.3.6 round to `(known after apply)`:
  `egress_all` configured on its own and not known at plan kept the rules the
  machine held, and the apply then failed with "inconsistent final plan" once
  the value resolved and the rules were dropped. The plan now shows that
  removal too (`- egress_rules … -> null`, `~ egress_all: false -> (known after
  apply)`), which is what the apply does.

### Changed

- Docs: the schema description, the README and `docs/resources/machine.md` say
  an empty `egress_rules` list is rejected at plan time, or at apply when the
  list was not known at plan and resolves to empty. The `point_id` and disk
  `image`/`url`/`copy_of` docs say a value that is not known at plan plans the
  replacement.
- Acceptance: the egress scenarios of the 0.3.6 round assert `(known after
  apply)` in the plan before each apply, and the `egress_all` one now depends
  on a disk made in that apply, so the value really is unknown at plan. A new
  scenario changes an existing disk's `copy_of` and a fork's `point_id` to
  sources made in the same apply, and asserts `# forces replacement`, a clean
  apply and a clean plan after it. A new scenario applies a rule list that is
  unknown at plan and resolves to `[]`, asserts the refusal at apply with no
  machine created, and destroys the disks and the network it made. The exit
  trap also removes by ID whatever a failed scenario still holds in state,
  since a configuration that is refused at apply refuses its destroy too.

## [0.3.6] - 2026-12-26

A fix-first round (REVIEW-GLM5.md): closes §2.1–§2.5, the plan-time edges the
0.3.5 round left, with a live acceptance scenario for every behaviour fix.

### Fixed

- **Egress values unknown at plan (§2.1).** A configured `egress_rules` or
  `egress_all` that Terraform has not resolved at plan time (for example one
  that depends on a disk made in the same apply) no longer fails the plan with
  "Provider produced invalid plan" or the apply with "inconsistent final
  plan". The plan leaves the value unknown and Terraform refines it at apply,
  where the provider reads the resolved configuration and applies the rule it
  names — before, the rule was dropped and the machine got the default policy.
  The checks that could not run at plan run on the resolved value instead, so
  a list that resolves to `[]`, or one set next to `egress_all`, is refused at
  apply rather than silently meaning something else.
- **Removing `egress_rules` with `egress_all` unset (§2.2).** Omitting the
  attribute means no rules, on a new machine and on an existing one: the plan
  now shows the removal (`egress_all` goes to `true`) and the apply clears the
  policy, so the next plan is clean. Before, the provider kept the prior
  policy in the plan, which hid the difference the configuration had made and
  left every plan reporting an update that never converged. The schema
  description, the README and `docs/resources/machine.md` say that an existing
  machine's rules are cleared when the attribute is omitted.
- **Inside values unknown at plan (§2.3).** A `command`, `args`, `env`,
  `env_secret`, `env_from`, `secret_files`, `network_id` or SSH-key `name` that
  is not known at plan time plans the replacement it may need, instead of an
  update that failed at apply with "inconsistent final plan" when the resolved
  value differed. This is what the framework's own `RequiresReplace` does with
  an unknown value; a value that resolves to the one the machine already has
  still replaces it, because the plan cannot tell the two apart.
- **Docs (§2.4).** This changelog and `REPORT.md` no longer say the empty
  `egress_rules` list is rejected at `terraform validate` time: `validate`
  does not see a value that arrives through a variable, so the rejection is at
  plan time. The report's line count for the 0.3.5 round is corrected.

### Changed

- Acceptance: the exit trap also removes the resources a scenario took out of
  state for an import test, by the ID recorded before the `state rm`, so a
  failed import no longer strands them. The starting phase window is asserted
  (and caught again if the start already settled), the SSH-key reverse
  direction is covered live, and new scenarios cover the egress values unknown
  at plan (new machine, existing machine and `egress_all`), the `egress_rules`
  removal and the inside values unknown at plan.

## [0.3.5] - 2026-12-26

A fix-first round (REVIEW-GLM4.md): closes §2.1–§2.5, the edges the 0.3.4
round left partial, with a live acceptance scenario for every behaviour fix.

### Fixed

- **Empty `egress_rules` (§2.1).** `egress_rules = []` no longer reaches plan
  and fails there with "Provider produced invalid plan". Terraform will not
  let the provider plan null for a value the configuration sets, and the API
  has no empty rule list to store, so the empty list is rejected at plan time
  with "Omit egress_rules to have no rules", the same shape as the rejected
  empty `public_port.address` (`terraform validate` does not see a value that
  arrives through a variable). Omit the attribute and let `egress_all` decide.
- **Remaining explicit-empty imports (§2.2).** `machine.network_id = ""`,
  `ssh_key.name = ""` and `secret_files[].user = ""` no longer plan a
  replacement on import: the plan modifier skips the replacement when the only
  difference is an explicitly empty value the API reports as absent, and the
  in-place update writes it to state. The reverse direction is fixed too:
  removing an explicit empty (`command = []`, `network_id = ""`,
  `secret_files[].user = ""`) plans the in-place update that drops it from
  state instead of a replacement.
- **In-progress phase windows (§2.3).** A machine still starting, stopping,
  resuming or hibernating is waited for until it reaches the phase it is
  wanted in, instead of being stopped or started mid-transition. Before, a
  plan that wanted a starting machine stopped and resized failed with "the
  machine cannot do this in the phase it is in", and a plan that wanted a
  stopping machine running failed with "Change machine phase failed". A
  rollback stop that fails after a failed resize is now reported instead of
  being discarded.
- **Docs (§2.4).** The `insideInto` comment, the README and
  `docs/resources/machine.md` import wording, the `egress_rules = []` rule and
  the `user = ""` behaviour describe the one-time in-place convergence. The
  report's resize wording no longer says the paused and hibernated cases end
  stopped.

### Changed

- Acceptance: the exit trap destroys the scenario that was running when a
  check failed, so a failed run leaves no `acc-*` resources behind. New
  scenarios cover the empty `egress_rules` rejection, the three remaining
  import shapes and their reverse, both in-progress phase windows and the
  resize failure rollback.

## [0.3.4] - 2026-12-26

A fix-first round (REVIEW-GLM3.md): closes §2.1–§2.5, the edges the 0.3.3
round left partial, with a live acceptance scenario for every behaviour fix.

### Fixed

- **Resize ordering (§2.1, Major).** A `cpus`/`memory_bytes` change on a
  stopped, paused or hibernated machine brings it to `running` first
  (start/resume/wake), resizes, and stops it again when the plan wants it
  stopped. A machine that already runs keeps the resize-then-stop order, and a
  failed resize puts a machine that was brought up only for it back to
  stopped. Before, every size change on a non-running machine failed with
  `FailedPrecondition: the machine cannot do this in the phase it is in`.
- **Canonical octal modes (§2.2, G4).** `secret_files[].mode` must be the
  canonical spelling the API reports (`0` plus the shortest octal form):
  `"00400"`, `"0001"` and `"0000"` are rejected at plan time instead of
  looping state between two spellings and forcing a replacement on every
  apply.
- **Empty address, egress ports and secret-file user (§2.3, G5).** A public
  port's `address = ""` is rejected at plan time with "omit address to have
  the cluster pick one": the API always reports the address it picked, so an
  empty one could never match state. `egress_rules[].ports = []` and
  `secret_files[].user = ""` are kept as the configured empty value instead of
  reading back null and forcing a replacement; `ports = []` is the documented
  shape for `icmp`.
- **Import of explicit empties (§2.4, G1/G2).** A targetless `public_port`
  import seeds `net`/`target_port` from the schema defaults, so import + plan
  is clean. Importing a machine configured with the six explicitly empty
  inside collections no longer plans a replacement: Terraform will not let a
  provider null a configured value, so the import plans one in-place update
  that writes the empties to state, and the next plan is clean.
- **Docs and release hygiene (§2.5).** `README.md` now says the code here is
  `0.3.4` (it said `0.3.2`), and the built provider binary used for validation
  is removed from the tree.

### Changed

- Docs: the resize order for a stopped, paused or hibernated machine, the
  canonical octal mode, and the rejected empty `public_port.address`.

## [0.3.3] - 2026-12-26

A fix-first round (REVIEW-GLM2.md): closes G1–G8, three of them regressions
from the 0.3.2 round, with a live acceptance scenario for every behaviour fix.

### Fixed

- **Targetless and detached `public_port` (G1).** A port the API reports
  without a target nulls only `machine_id` and keeps `net`/`target_port` from
  the plan or prior state, so a targetless create and a detach by clearing
  `machine_id` both apply and leave a clean plan (before, both failed
  "inconsistent result after apply").
- **Explicitly empty machine `inside` collections (G2).** `command = []`,
  `args = []`, `env = {}`, `env_secret = {}`, `env_from = []` and
  `secret_files = []` stay empty in state instead of being nulled and
  forcing an endless replacement. Only an explicitly empty prior is adopted,
  so an out-of-band clear still shows as drift.
- **Out-of-band label/tag clears (G3).** `adoptEmpty` requires the prior
  collection to be empty, so `vx network update --no-labels --no-tags` is no
  longer masked as "No changes".
- **Validators (G4).** `max_cpus` is 1–`2^32-1`, `max_memory_bytes` is
  1–`2^63-1`, `public_port.port` is 1–65535, and `secret_files.mode` must be
  a canonical `0`-prefixed octal (so `"400"`/`"7777"` are rejected instead of
  looping state between `"0400"` and `"400"`).
- **Empty values on other attributes (G5).** `public_port.from = []`,
  `ssh_key.users = []`/`name = ""`, `machine.network_id = ""`,
  `host.machine_id = ""` and `public_port.machine_id = ""` are kept as the
  configured empty value instead of reading back null. The cluster refuses an
  empty registry `username` (it reads one as a missing field), so the
  provider now rejects it at plan time instead of silently keeping the old
  username and planning a permanent diff.
- **`machine.kind` and friends (G6).** `kind` accepts only `oci` or `efi`
  (case-sensitive), `host.mode` only `http`, `tls` or `pass`, and
  `public_port.protocol` only `tcp` or `udp`.
- **`secret_store.secrets` description (G7).** The schema no longer claims
  Terraform encrypts local state; it says the values are sensitive, stored in
  state, and the state should be encrypted at rest.
- **Paused and hibernated machines (G8).** Update resumes a paused machine
  and wakes a hibernated one instead of calling Start (which the cluster
  refuses), and Delete stops a paused machine before removing it (hibernated
  machines are removed as they are). A hibernation checkpoint the cluster
  reports in `Placed.from` is no longer adopted into `point_id`, which forced
  a replacement.
- **Ponytail cuts.** The unused `grpcClient.conn` field, a malformed test
  comment, the `dialTarget` error text (now names `https://host:port`), and
  the "Conflict" wording in `TestAlreadyThere` (the test uses
  `FailedPrecondition`).

### Changed

- Docs: a targetless/detached public port keeps `net`/`target_port`; paused
  and hibernated machines are reconciled; the registry `username` cannot be
  empty.
- `scripts/acceptance.sh` covers G1 (targetless port, attach, detach), G2
  (all six empty inside collections), G3 (out-of-band clear), G5 (empty
  values elsewhere), G8 (pause/resume, hibernate/wake, destroy from paused)
  and the G4/G6/G7 validators and schema text.

## [0.3.2] - 2026-12-26

A fix-first round (REVIEW-GLM.md): the four Majors, the minors and the
remaining zero-risk ponytail cuts, with a live acceptance scenario for every
behaviour fix.

### Fixed

- **`running = false` on create.** A machine created with `running = false` is
  stopped right after create, with or without an environment, so the declared
  phase is the one the cluster holds.
- **Machine `inside` is read back.** `command`, `args`, `env`, `env_secret`,
  `env_from` and `secret_files` are taken from the API (less what the boot
  image alone says) on import and on every read. Importing a machine with an
  inside configuration no longer plans a destroy/create, and an out-of-band
  `vx machine env` shows as drift.
- **`secret_files.user` reaches the API.** The configured owner is sent and
  reported back; before, it was silently dropped and the file kept the
  cluster's default ownership.
- **Empty collections clear.** `labels = {}`, `tags = []` and `name = ""` are
  sent as a present-but-empty value, so they clear the old value instead of
  silently keeping it; state keeps an explicitly empty collection so the plan
  stays clean.
- **`public_port` detach.** An API-detached target (`vx port route ID`) reads
  as no target instead of the prior one, so the next plan re-points the port.
- **Retry gaps.** `GetNetwork`, `GetSecretStore`, `GetRegistryCredential` and
  every `List*` call retry a transient `UNAVAILABLE`/`GOAWAY`, like the other
  reads.
- **`https://host:port` endpoints.** The port is split from the host before
  the TLS config is built, so `https://host:8443` dials `host:8443` with
  `ServerName = host` and honours `ca_cert_file`.
- **`ssh_key` `users`/`name`.** Both force replacement, so a configuration
  that differs from an adopted key's values applies instead of leaving a
  permanent diff.
- **Machine update phase.** `Update` starts/stops only when the wanted phase
  differs and otherwise waits, so applying to a machine that is already
  starting or stopping is not refused as `WrongPhase`.
- **A one-shot command plus an environment.** Create no longer waits for the
  machine to reach `running` before setting its environment: it stops the
  just-created machine first, sets the environment, then starts it only when
  the plan wants it running, so a command that exits at once no longer makes
  create wait out the full timeout.
- **Egress.** A cluster that stores no policy (`Egress::Unsaid`) can be given
  one: `egressChanged` compares both `egress_all` and `egress_rules` with the
  API's answer. A machine without a net device reads `egress_all = true`, so
  its plan and state agree.
- **Disk sources.** Exactly one of `size_bytes`, `image`, `url`, `copy_of` is
  enforced at plan time, and `size_bytes` must be greater than zero.
- **Numeric validation.** `cpus` and `memory_bytes` must be at least 1,
  `host.port` is 1–65535, and `secret_files.mode` must be octal; an invalid
  value is an error instead of being silently dropped.
- **Secret-store conflicts.** `alreadyThere` matches the gRPC status
  (`FailedPrecondition`) instead of an error-message substring.
- **Fork size.** A fork's `cpus`/`memory_bytes` come from the point, so an
  imported running fork is no longer planned down to the schema default; an
  unset size on a fork stays unknown until the create answer reports the
  point's.
- **`kind` on import.** Import reads the machine's kind from the API instead
  of leaving it null, which planned a replacement.

### Changed

- Docs: a network device made or plugged without a policy gets everything out
  and reads `egress_all = true`; a cluster that stores no policy at all
  (`Egress::Unsaid`) reads `false`. The provider accepts `https://host:port`;
  `secret_files.user` is honoured; import reads a machine's inside
  configuration; `ssh_key` exposes `name` only; `disk` rejects a configuration
  with none or more than one source.
- `scripts/acceptance.sh` exercises each fix live: stopped create and
  start/stop, a one-shot command with an environment, the full inside stack
  with the secret file's owner, import with an empty plan, out-of-band
  environment drift, label/tag clearing, public port detach, egress
  false/true, a fork import that keeps the point's size, disk and size
  validators, data-source lookups, and an `https://host:port` endpoint through
  a TLS proxy.

### Removed

- Zero-risk ponytail cuts: the unused `Client.Close`, `sortedCopy` and
  `int64StateOrPrior` (each folded into its call), and `envFromProto` (its
  job is done by the `insideFromProto` decode).

## [0.3.1] - 2026-12-26

A shrink-only round (REVIEW2.md): the hand-written provider drops from 5,063
to 4,857 lines with the same schemas, state shape and user-facing errors,
plus a small fix to the transient-retry wiring the 0.3.0 round left half done.

### Fixed

- **Transient retry actually applies to reads and waits.** The bounded retry
  (4 tries, 100 ms doubling, transient statuses only) now wraps `GetMachine`,
  `GetHost`, `GetPoint`, the `GetSSHKey` gateway read and the disk, host and
  point `Ready` waits, so one `UNAVAILABLE`/`GOAWAY` during a long apply is
  retried instead of failing the run. Creates stay unretried. The machine
  event stream re-opens from the last kept event after a transient drop
  instead of falling back to polling.

### Removed

- Dead client methods `ListSecretStores` and `GetSecret` (and the unused
  `SecretSeen` type) — REVIEW2 A1.
- Client struct fields no code read: `CreatedAt`, `PinnedOn`, `PinnedTo`
  everywhere, and `Machine.Env` with its per-read `envFromProto` decode —
  REVIEW2 A3.
- Helpers folded into their single call: `importByID`, `newOneOfString`, the
  `baseResource.configure`/`baseDataSource.Configure` bodies (now one
  `clientOf`) and the unreachable `idPrefixes` re-check — REVIEW2 A6, A7, A9.

### Changed

- Resource `Read`/`Delete` and data-source `Read` bodies share one driver
  (`read`, `trackedDelete`, `lookup`); single-answer and list client methods
  share `getOne`/`listAll`. Same RPCs, same order, same error text — REVIEW2
  A2, A4, A5. New: `TestCallRetries` (a transient error is retried, a real one
  is not).

## [0.3.0] - 2026-12-26

A review-fix round. Correctness fixes to the machine update path, egress
schema, fork capacity, host detach and SSH-key import, plus unit tests,
docs and an acceptance fix.

### Fixed

- **`virtax_ssh_key` import and Read.** Import no longer synthesizes an `id`:
  it finds the key at its gateway (`Gateway/Get`, by public key text or by
  `shk_` id) and writes the cluster's real `shk_` id, SHA256 fingerprint,
  users and name, so the first plan is empty. Read now refreshes the key from
  the cluster, so a key revoked with `vx gateway revoke` drops from state and
  the next plan recreates it. A gateway that already holds the key is adopted
  (the cluster refuses a second copy) instead of failing the apply.
- **`virtax_machine` update order.** `Update` now describes the machine, then
  resizes, starts/stops it by its API phase, and only then applies egress from
  the value the API returned, so a single change that both stops the machine
  and changes egress lands egress against the stopped machine.
- **Fork capacity.** A point fork keeps the point's `cpus`/`memory_bytes` in
  state, so the 1 vCPU / 1 GiB schema default can no longer plan a silent
  resize of a larger fork (a 2 vCPU / 4 GiB point now forks 2/4 GiB with a
  clean plan).
- **`virtax_host` detach.** Clearing `machine_id` sends `PointHost` with no
  target (detach) independent of `port`, so a host can be returned to "not
  routed" declaratively.
- **Egress semantics docs.** The `egress_all`/`egress_rules` attributes are a
  plain `Optional+Computed` pair (no mixed default; `ModifyPlan` alone makes
  them definite). Docs and descriptions now say truthfully that a network
  made with no policy stores `Egress::Unsaid`, which lets nothing out, while
  traffic no rule matches (in rules mode) is let out.
- **Acceptance workflow.** `.github/workflows/acceptance.yml` installs `vx`
  on a clean runner and checks `vx` and `jq` before running, instead of
  exiting 1 when `vx` is absent.

### Added

- Unit tests for `machineState`, `hostState`, `diskState`, `egressChanged`,
  `dialTarget`, `transient` retry classification, and SSH-key import parsing.
- Bounded retry with backoff (4 tries, 100 ms doubling) on transient gRPC
  errors (`Unavailable`, `DeadlineExceeded`, `ResourceExhausted`) for the
  idempotent reads only; creates are not retried.
- `virtax_public_port.target_port` range validator (1–65535).

### Changed

- A non-`https://` endpoint now raises a provider warning: the API key and
  every call travel unencrypted (normal inside the cluster network).
- `wait_timeout_seconds = 0` is documented as `600`, not "no wait".
- `Running` and `NetworkID` in machine state reflect the API, not prior state.
- Removed unused interface methods (`RemoveSecret`, `ReadMachineEnvironment`)
  and the duplicate `stringsValue`/`tagsValue` helper (`listValue`).

## [0.2.0] - 2026-12-26

### Added

- Resources:
  - `virtax_secret_store` — a store of named secret values. `secrets` is
    write-only and always `Sensitive` and is written with `Secret/SetAll`;
    `secret_names` reports names only. The cluster never returns values.
  - `virtax_registry_credential` — a private-registry sign-in whose password
    is a secret in a store, so no password enters state.
  - `virtax_ssh_key` — a public key authorized at an SSH gateway
    (`Gateway/Authorize`), revoked on destroy. Key management is keyed by the
    key id the cluster returns.
- `virtax_machine` reads secrets: `env_secret` (variables whose value is a
  secret), `env_from` (whole stores as variables), and `secret_files` (secrets
  as files with mode and user). A machine's environment is applied before its
  first start, so the first boot already sees the secret variables and files.
- `virtax_machine` exposes the resize ceiling: `max_cpus` and
  `max_memory_bytes` set `Size.most` at create, so a later `cpus`/`memory_bytes`
  change resizes in place instead of failing "more than the machine can be
  grown to".
- `pinned` on `virtax_disk` and `virtax_point`, wired to `Disk/Pin`/`Unpin` and
  `Point/Pin`/`Unpin`; toggling is an in-place update.
- Import by name (as well as by id) for network, disk, machine, point, public
  port, and registry credential. A name shared by more than one object is
  refused, naming the candidates.
- `.github/workflows/ci.yml` — build, gofmt, vet, and race unit tests on push
  and pull request, with no secrets.
- `.github/workflows/acceptance.yml` — a manual (workflow_dispatch) live
  acceptance run using `scripts/acceptance.sh`.
- `examples/web-server` — the flagship example: an nginx machine behind a
  public port, a point captured before a simulated upgrade, and a fork booted
  from it.

### Changed

- `name`, `labels`, and `tags` are now computed when omitted, so a machine,
  point, or fork that inherits labels from its source keeps them instead of
  planning a diff (this fixes "inconsistent result after apply" for a point
  captured from a labeled machine).
- The provider keeps one gRPC connection for a run (`DialCached`), with client
  keepalive, re-created only when the settings change.

### Fixed

- A point captured from a machine that has labels no longer fails the apply
  with "Provider produced inconsistent result after apply".

## [0.1.0] - 2026-12-26

### Added

- Provider for the virtax control API (gRPC) with `endpoint`, `api_key`,
  `ca_cert_file`, and `wait_timeout_seconds` configuration.
- Resources:
  - `virtax_network` — network creation, range, labels/tags, import.
  - `virtax_disk` — empty, OCI image, URL, or copied disk; wait for ready;
    in-place growth; import.
  - `virtax_machine` — OCI/EFI machines and point forks; resize; start/stop;
    `egress_all` and `egress_rules` for net0; event-stream phase waits with
    polling fallback; import.
  - `virtax_point` — capture a machine's memory and disks; wait for ready;
    import.
  - `virtax_host` — DNS host routed to a machine port; wait for ready; import.
  - `virtax_public_port` — allocate a public port from a cluster range, route
    it to a machine net port, allowlist sources, release on destroy; import.
- Data sources:
  - `virtax_machine`, `virtax_network`, `virtax_disk`, and `virtax_point` by
    `id` or `name`.
- Import support for all resources, with immutable-source adoption on import.
- Unit tests for lookup helpers, plan modifiers, and egress parsing/validation.
- Example stacks: `examples/demo`, `examples/point-fork`, `examples/host`.
- Registry-ready documentation under `docs/`, release tooling
  (`.goreleaser.yml`, `.github/workflows/release.yml`), and
  `terraform-registry-manifest.json`.
