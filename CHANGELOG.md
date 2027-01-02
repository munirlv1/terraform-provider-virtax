# Changelog

All notable changes to `terraform-provider-virtax` are recorded here.

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/)
and the project uses [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Fixed
- A cluster that reports only a bare build hash (no version) at
  configure time is now treated as unknown, not older than the minimum:
  the older-than-0.1.26 warning no longer fires on it. Garbage and
  genuinely older numeric versions still warn. The verified build named
  at configure time is now virtax 0.1.30, matching the live runs below.
- The acceptance suite's `unknown-env-egress` scenario now runs as
  committed: its unknown value comes from a resource made in the same
  apply (planned known after apply) instead of an unset required
  variable that made Terraform abort before the provider was reached.
  Re-ran green from the repo script against virtax 0.1.30 (rules 16) on
  2027-01-02, author-reported; the 2027-01-01 full-suite run below took
  that one scenario from a corrected scratch copy, as its entry says.

## [0.4.9] - 2027-01-01

### Fixed
- proven_change stamp failure needs human, no rerun; Read warns when stopped; replace guard; approve null converges.

The 0.4.9 fixes are covered by unit tests. The proven-change
prove → refuse → approve → promote path was additionally exercised
live against a single-node virtax cluster (rules 16) while preparing
the 0.4.9 live demo. On 2027-01-01, after the cluster's in-place
upgrade to virtax 0.1.30, the same deterministic cycle re-ran green
(prove, promote, no-op re-assert, approve cleared, replace with a
re-prove, promote again, approve `""` converging with an omitted one,
a stopped-machine refresh warning instead of an error, destroy with a
clean inventory), and the full acceptance suite ran green against
0.1.30 (all 28 scenarios, `ACCEPTANCE-OK`) — one scenario from a
corrected scratch copy, see the README's "Hackathon scope and
verification".

## [0.4.8] - 2027-01-01

### Fixed

- Public-port allow-list clearing, widening order, and proven-change
  replacement approval are refused or converge at plan time.
- Acceptance dev_overrides parsing, egress narrowing, net0 device
  selection, and legacy secret-file mode convergence.
- Changelog history restored to tag contents; release workflow
  permissions and tag gate hardened.

## [0.4.7] - 2027-01-01

### Fixed

- **A public_port update whose configuration omits `from` now clears the
  allow-list instead of planning forever.** `from` is optional without
  `computed`, so an omitted configuration always plans null over the
  state's list, and the plan-time guard this release inherited read that
  null as "no decision" and skipped the update — a port whose state held
  a narrowed list kept a permanent diff no apply could clear, and could
  not be re-configured without naming the list again. The cluster reads
  empty and omitted alike as everyone (verified, see 0.4.6), so the null
  is the decision: the list is cleared, and a null over an already-empty
  state stays quiet.
- **acceptance.sh parses the official multiline `dev_overrides` block,
  refuses a relative override directory, and says what its config check
  cannot prove.** The single-line pattern read no directory from the
  block form Terraform documents and refused a correct config; a
  relative directory would resolve against the caller's cwd rather than
  the tree the config meant; and the check proves the override NAMES
  this tree and that a binary exists in it — it cannot tell a stale
  build from the current one, so the header says to rebuild before a run
  you intend to quote.
- Replacement plans refuse unknown secret elements at plan time
  instead of destroying the old machine first.
- Restored the 0.4.5 changelog entry to its tag content and aligned
  verification claims with what was live-tested.
- Honest agent/fork-isolation prerequisites in examples; removed
  re-pointing a public port at a suspect fork.
- Fork env, proven-change capture leftovers, and public-port
  allow-list semantics record state truthfully on failure.
- Examples pin >= 0.4.6, < 0.5.0; acceptance refuses a
  dev_overrides binary that is not this tree.

The 0.4.5, 0.4.6 and 0.4.7 changes have not run against a live cluster:
the last full live acceptance run covered the 0.4.4 tree on virtax
0.1.29 (author-reported, no logs retained); everything since is covered
by unit tests and example validation only.

## [0.4.6] - 2026-12-31

### Fixed

- The proven-change agent example wrapper now exports the LLM key as
  `ANTHROPIC_API_KEY` to the agent command; a semantic shell test with a
  stub agent asserts the received environment.
- Nested unknown values in machine collections plan cleanly on a
  replacement and resolve at apply; Create still refuses unresolved
  values.
- The cluster version warning compares versions numerically and names
  the live-verified 0.1.29 build.

## [0.4.5] - 2026-12-31

### Fixed

- **The example agent wrapper keeps its keys in one command's prefix and
  maps the LLM key to `ANTHROPIC_API_KEY`.** The two key extractions were
  separate `;`-statements, so both variables stayed set in the wrapper
  shell after the agent ran; they are now the two prefix assignments of
  the one `claude` command, and the LLM key travels under the variable
  claude itself reads. The SSH key is taken from its marker line through
  the end of stdin, so a multi-line private key survives whole. The
  wrapper now carries a semantic test: its shell runs against a claude
  stub and the test asserts the environment the stub receives and a
  prompt free of credential material. The example tasks name
  `/root/change-artifacts/change.sh` explicitly.
- **A replacement plans cleanly with an unknown element inside a known
  environment collection** (env, env_secret, env_from, secret_files) or
  inside known command/args lists. The 0.4.4-era check refused such
  elements at replacement-plan time; the refusal inverted the carve-out
  it sat in — the element is part of a whole-attribute unknown that
  resolves on the apply's own plan — and blocked replacements Terraform
  makes. The replacement path converts the collections without
  element-level refusals; a null element and a KNOWN malformed secret
  reference still fail the plan, and Create keeps the full element-level
  refusal on the apply's own plan, after the destroy.
- **The old-cluster warning compares build versions numerically.** A
  byte-wise string comparison passed 0.1.9 as newer than 0.1.26 and
  configured a 0.1.9 cluster silently; the comparison is now per numeric
  component, and an unparseable build reads as older and warns. The
  warning names 0.1.29 as the verified build and says the 0.1.26
  threshold is not a verified build.
- **Verification claims state what they are.** Every live-run claim in
  the README and this changelog is qualified as author-reported (one
  person ran the suite and wrote the result down; no logs retained), the
  README's Limitations CI list matches `.github/workflows/ci.yml` (it
  also runs a protoc drift check, shellcheck, and snippet checks), and
  both README and REPORT say the live suite has NOT been re-run after
  the 0.4.5 code changes — the last full live run covered the 0.4.4 tree
  on virtax 0.1.29; the 0.4.5 changes are covered by unit tests only.

## [0.4.4] - 2026-12-31

### Fixed

- **A machine replacement plans cleanly with an unknown `disk_id`**
  (and any other create value an unresolved expression leaves unknown —
  see the 0.4.3 entry "A replacement plans cleanly with unresolved create
  values"). The dependent-disk shape and Create's continued refusal
  carry unit tests.
- **A network create whose range the cluster picks itself lands known in
  state.** virtax 0.1.29 addresses networks net by net, so its create reply
  no longer names a range; the network resource then copied the create
  plan's range — the Computed attribute's unknown — into state and failed
  every apply that omitted `range` ("provider still indicated an unknown
  value"). The prior-range carry now copies only a known prior: a null or
  unknown prior leaves state null, a read-back fills it, and a network the
  state names a range for still carries it through an update whose reply
  omits the range. Unit tests cover the cluster-picked create, the
  read-back, and the carried prior.

## [0.4.3] - 2026-12-31

### Fixed

- **The `virtax_ssh_key` example snippet validates everywhere again.** It read
  the example key with `file(pathexpand("~/.ssh/id_ed25519.pub"))`, which
  `terraform validate` evaluates on the validating machine — so the check
  failed wherever that file does not exist, and CI's "Check example
  configurations" step (ubuntu-latest) failed on it while a developer box
  with a generated key passed 25/25. The snippet now carries the key
  material inline; the docs example matches. The README's wider
  quick-start snippet keeps `file(pathexpand(...))` (a real user pastes
  their own key there); only the always-validated per-resource snippet
  changed.

- **The proven-change run proof dies with its promotion.** The runner's
  `.ran` proof is removed with the promotion's production files (destroy,
  cleanup) and cleared before a new marker is staged, so a stale `.ran`
  from an earlier promotion can never finish a failed or different run: a
  retry after a torn marker re-runs the script exactly once.
- **A fork with `env = {}` is created stopped**, cleared, then started. The
  create request used to ask for a running fork, so the machine booted on
  the point's captured variables before the stop/environment/start cycle
  emptied them — a window an event watcher or snapshot between create and
  stop would catch, holding exactly the variables the configuration asked
  to clear.
- **A replacement plans phase/on/ip_address unknown.** The three
  computed-only attributes carried UseStateForUnknown, so a replacement's
  create ran with the replaced machine's phase, worker and address pinned
  into the plan; the read-back that answers the new machine's values then
  disagreed with the plan it was applied against. A replacement's
  create-like re-plan never pins the old object's values (public_port
  covered by the same regression test).
- **Egress narrowing follows first-match traffic, not allow-rule removals.**
  A new deny between two allows is a narrowing (it was read as none);
  removing an allow for a block no rule names is not (it was read as one);
  a deny shadowing a later allow is visible. A policy change that takes
  access away still lands before the machine is started, resumed or woken.
- **Create-time unknown guards read the configuration, not the plan**:
  `public_port` and `virtax_ssh_key` create refused or backfilled based on
  planned values, so an attribute the cluster chooses (an omitted
  address/port, the authorized key's gateway, users) could read as a
  configured empty and send a wrong or refused RPC. Omitted means
  cluster-chosen; configured unknown is still refused before the RPC.
- **A failing disk-create RPC is wrapped, not panicked**, on every source
  (image, url, copy_of, size).
- **The atomic machine-file write refuses a symlink at the temp name** —
  a planted `marker.tmp` took the staged content wherever it pointed;
  the temp name is now symlink-checked before anything is staged (the
  real path already was, behind the rename).
- **A delete with no id in state refuses before any RPC** across every
  tracked delete (point, disk, host, public port, secret store, registry
  credential): the empty-id removal was answered not-found and read as a
  successful delete that silently orphaned the real object.
- **A legacy `0644` mode beside an omitted one plans no replacement**
  (the state-convergence half of the secret_files change in 0.4.2).
- CI runs shellcheck on `scripts/*.sh`, and the scripts are clean: the
  final sweep's colon-pair arithmetic and jq input bugs are fixed.

- **A proven-change promotion with a missing completion stamp runs the
  script again.** The runner's `.ran` file (written after a passing check)
  is an artifact of the run, no longer a decision input: with the stamp
  missing, the provider could not tell that file from one an earlier life
  of an identical promotion — or a fork restored from a point captured
  after a run — wrote, so a retry could finish without a run it never
  observed. Old proofs are cleared before the marker is staged (as before),
  and only a run the apply itself made completes the promotion.
- **The machine's `network_id` replacement gate reads `!state.IsNull()`,
  not `state.IsNull()`.** The gate meant to except "no network in state and
  an explicitly empty configuration" (the import-shaped pair that updates
  in place) but its De Morgan negation was applied to neither conjunct, so
  it refused the exact pair it meant to except and let through its
  complement: clearing a network to `""` on a machine that holds one
  escaped the replacement its plan modifier plans. Both forms carry
  regression tests.
- **`ssh_key` Update authorizes with the pinned plan's users, not the
  configuration's.** Removing `users` from the configuration of a key the
  state pins to named users left the plan carrying the state's list while
  the config-side read sent an empty list — the cluster's any-user grant.
  Update now sends the plan's list whenever it is known; a create and an
  unpinned plan still read the configuration.
- **A delete with no id in state refuses before any RPC on network and
  machine too**, joining the same guard every tracked delete (point, disk,
  host, public port, secret store, registry credential) holds since
  earlier in this list: the empty-id removal was answered not-found and
  read as a successful delete that silently orphaned the object.
- **A replacement plans cleanly with unresolved create values.** The
  replacement's create-like re-plan leaves values unknown that Terraform
  resolves before the apply's create RPC: the re-derived `egress_all` and
  `egress_rules`, and any attribute the configuration computes over a
  resource made in the same apply — the replacement's own boot disk
  (`disk_id = virtax_disk.other.id`, the import→replace flow) or a
  command over a disk Terraform creates first. The create-side value
  check ran against that plan and refused the unknowns, failing a
  replacement Terraform would make, with the replaced machine still
  standing. The check now reads the configuration for the whole set on
  this path; Create keeps the plan-side refusal, and the early checks
  that read known values (non-OCI shapes, ceilings, fork inheritance)
  still fail the plan while the replaced machine is intact.
- **The acceptance baseline reads secret stores with vx's two-word list**
  (`vx secret store list`): the loop asked for a collection literally named
  "secret store" and refused to run.
- CI's example checks name each configuration before checking it, and need
  no network: terraform init under a `direct {}` fallback queried
  registry.terraform.io for the unpublished provider on 1.5.x even under
  dev_overrides, so one refused download failed the whole step; init is
  unnecessary under dev_overrides and is gone, with the fallback.

## [0.4.2] - 2026-12-31

### Changed

- **`proof_id` binds the machine and the check, not just the script.** It is
  the first 12 hex characters of SHA-256 over the script, the target machine
  and the check, separated by NUL bytes — so a proof captured on one machine
  (or under one check) cannot be carried to another by editing state, and a
  script re-proven elsewhere does not share the proof_id of the original.
  The attributes that decide the proof replace the resource, as before;
  this closes the gap for a proof moved by hand.
- **`secret_files` modes.** A file the configuration omits the mode for is
  written `0400` — private by default, what every fresh secret deserves.
  State that still holds the older `0644` default converges to `0400` in
  place (no replacement): a mode that differs from state only by being the
  old default beside an omitted one, or vice versa, plans no replacement,
  so a pre-0.4.2 file updates to the private mode on the next apply instead
  of forcing a rewrite of the machine.

### Fixed

- **`require_tls` refuses before any RPC, the cluster's Version call
  included.** Configuring against a plaintext endpoint with
  `require_tls = true` used to send the API key unencrypted on the very
  version read that grounds Configure; the refusal now lands right after
  the dial and ends Configure there.
- Five external review rounds plus a final sweep: proven_change stamp
  content verification, marker/symlink/drift handling, fork isolation and
  honest limits, ssh_key orphan revoke, transient-tolerant waits,
  UseStateForUnknown on computed-only attributes, fresh-object updates,
  disk grow, endpoint/cluster validation, sensitive attributes, and
  CI/release hardening (protoc checksum, split test/sign jobs).

## [0.4.1] - 2026-12-30

### Added

- **`call_timeout_seconds` provider attribute** for the per-RPC deadline
  (0.3.15 shipped the 5-minute deadline itself; the attribute to raise it
  arrives here). The client cache key includes it, so a client cached
  before a change to it is not reused with the old value.
- `scripts/acceptance.sh`: a live `virtax_proven_change` scenario (the
  suite's 25th of 27) — a deterministic test agent proves against a real
  cluster, the approve promotes, the leftover sets read empty with the
  rollback point still present, a re-asserted approve is a no-op that keeps
  the rollback point, a labels change applies in place, and destroy removes
  the rollback point and the promotion's files from production. Ran green
  end to end against virtax 0.1.26 on 2026-12-30 (author-reported, like
  every live claim in this file).

### Changed

- **`name`, `labels` and `tags` apply in place on every Update path** — a
  labels-only apply promotes, and an approve taken away (empty) or refused
  as wrong still applies them — where 0.4.0 replaced the resource on any
  configuration change other than `approve`.

### Fixed

- **The promotion's completion stamp must carry the proof's id.** The
  `.done` file's content is checked against the current proof_id: a stamp
  with other content (another change's proof, anything else) never reads as
  this promotion completed — the next approved apply retries instead of
  claiming `promoted`. The marker and the stamp are written through a
  sibling temp file and a rename, a stale stamp is cleared before a new
  marker lands, and a marker that is a torn prefix of this proof_id is a
  retryable write rather than another change's marker to refuse.
- **A stamp-write failure after a passing run no longer re-runs the script
  in production.** The runner itself writes a run proof (`.ran`, the
  proof_id) the moment the check passes; the retry finishes the promotion
  from that proof, writing only the stamp. No failure around staging or
  stamping says the promotion "did not run" — only a failed script or check
  run ends `needs_human`.
- **Egress rules fail closed on unknown port entries**: a port entry whose
  kind this build does not name fails the machine read instead of dropping
  out of the mapped rules (an update would have overwritten the policy
  without it).
- **An `Exec` result whose `Exited` carries neither code nor signal** (an
  empty message, or a variant this build does not name) is not an exit 0:
  the exit code stays unset and `Ok()` is false. A signalled command never
  reads as success either.
- **A create that errors after the cluster assigned an id returns the
  created object beside the error** (capture point, create machine, create
  disk), so the provider records the id in the cleanup record and the next
  apply or destroy removes it — the id is never lost inside an error
  message.

## [0.4.0] - 2026-12-29

### Added

- **`virtax_proven_change` resource**: a machine change proven on forks before
  an approved apply promotes it to production. Apply 1 (prove) captures a
  point of the target machine, runs the configured `agent_command` on a
  workshop fork (the task and the agent's credentials on its stdin), extracts
  the change script the agent wrote to `/root/change-artifacts/change.sh`,
  re-runs that exact script on a clean fork of the same point, and runs the
  configured `check` after it. Only a passing check ends the apply with
  `status = "proven"`, the `script` and its `proof_id` (the first 12
  characters of the script's SHA-256) in state; production is not mutated.
  Apply 2 (promote, `approve = proof_id`) captures a fresh rollback point,
  re-runs the script on one more clean fork, writes a promotion marker on
  production, then runs script and check there: `status = "promoted"`. A
  failed script or check in production is `needs_human` with the rollback
  point in `rollback_point_id` — the provider never rolls back by itself.
- The agent's LLM API key and SSH key are read from the provider's own
  environment (`VIRTAX_AGENT_LLM_KEY`, `VIRTAX_AGENT_SSH_KEY`) and travel to
  the agent on its standard input; a change script or its verify output that
  carries either is refused (exact substring match) before anything is
  proven. No credential enters the state, and no agent output beyond the
  change script itself — the verify note surfaces only inside a failure
  message.
- The configuration attributes that decide the proof (`machine_id`, `task`,
  `agent_command`, `check`) replace the resource on a change. An
  `approve` that does not name the current script's `proof_id` is refused and
  marks the resource `disapproved`. A promotion whose marker is already on
  production is a no-op for the same script and refused for another.
  (0.4.1 narrows this: `name`, `labels` and `tags` apply in place on every
  Update path.)
- Helper forks, their copied boot disks and the captured points are recorded
  in the state (`leftover_forks`, `leftover_disks`, `leftover_points`) when a
  removal fails and are retried by the next apply or destroy; cleanup on the
  error paths runs detached from the request's context, so Ctrl+C still
  removes what was made. Destroy removes the leftovers and the rollback
  point; production is not rolled back.
- `client.ExecMachine`: run one command inside a machine over the inside Exec
  stream (stdin fed byte-exactly, output collected until the command exits) —
  the same path `vx machine exec` takes.
- `examples/proven-change`: a runnable stack proving one small change end to
  end with a deterministic, clearly labeled TEST AGENT (no LLM, no key);
  swap `agent_command` for a real agent to prove a real change.

## [0.3.15] - 2026-12-29

Hardening across the client, the provider, and the release plumbing. Live
acceptance against virtax 0.1.25 (rules 13) ran at the end of the batch;
the result is author-reported like every live claim in this file. The
breaking changes below are behavior and validation strictness: existing
configurations that depended on lenient handling must be adjusted on
upgrade, per the notes.

### Breaking changes

- **Unknown server enums fail closed.** A cluster newer than the provider
  that reports an enum value the provider does not know (machine phase,
  host mode, port protocol, machine kind, disk architecture) no longer
  mis-translates it into an old value. A machine read whose phase is
  unrecognized fails the read outright — nothing may act on a machine whose
  phase the provider cannot vouch for — while kind/mode/protocol/
  architecture surface as an `unknown(N)` sentinel that Terraform sees as a
  change. Egress rules with an unknown action or protocol fail the read
  instead of silently becoming allow/tcp, and a future oneof variant of the
  egress policy no longer silently reads as deny-all overwritable by an
  update.
- **Plan-time validators reject shapes the cluster only failed later, or
  accepted and never made usable**: `network.range` must be an IPv4 CIDR
  block; `public_port.from` entries must be IP addresses or CIDR blocks;
  `host.hostname` must be a DNS name (one wildcard label allowed);
  `disk.url` must be `https://`; `ssh_key.public_key` must not be private
  key material; `machine.env`/`env_secret` names must be POSIX variable
  names (`[A-Za-z_][A-Za-z0-9_]*`); `point.machine_id` must be non-empty.
  Configurations that applied before and failed at the cluster (or stored
  values nothing could use) now fail at plan with the fix in the message.
- **Volatile computed attributes no longer pin state**: host
  `ready`/`resolves`, disk `ready`/`lost`/`doubtful`, point `doubtful`, and
  machine `ip_address` refresh on read like any other computed attribute.
  A plan after this upgrade may show these as changing to unknown and then
  to the cluster's current value; it is not a replacement or an update to
  the object.
- **Every unary RPC carries a deadline** (5 minutes by default). An RPC that
  hangs now fails the apply instead of hanging it. (The
  `call_timeout_seconds` attribute to raise the default ships in 0.4.1;
  0.3.15's own notes misattributed it here.)
- **`require_tls` in the provider block** makes a non-`https://` endpoint a
  hard error. It defaults to `false` (existing behavior); set it on TLS
  endpoints so a future regression to plaintext cannot ship silently.

### Upgrade notes

- **Upgrade the provider before or with the cluster**, not behind it: after
  a cluster upgrade adds enum values, this provider fails the affected
  reads (loudly, with the value it saw) rather than guessing.
- **Run `terraform plan` before upgrading** and fix what the new validators
  reject — a bad `range`, `hostname`, `url`, `from`, env name, or a
  `public_key` pointed at a private key. The error message names the fix;
  nothing reaches the cluster on a failed plan.
- **The volatile-attribute unpinning is a one-time plan diff**, not a
  change to any object. If a configuration reads e.g. `virtax_host.app.ready`
  into something else, expect one refresh.
- **Long-running unary calls** (a large disk create, a slow host DNS
  wait) that previously ran unbounded now fail after 5 minutes; 0.4.1 adds
  `call_timeout_seconds` for clusters that legitimately need longer.
- **`ca_cert_file` on a plaintext endpoint and an empty `api_key` now
  warn**; both configurations were silently wrong before.

### Added

- **`require_tls` provider attribute** (see breaking changes).
- **End-to-end `virtax_registry_credential` test against the fake
  cluster**: the fake control API serves `RegistryCredential` (create/get/
  list/update/remove), and the resource's create, in-place update, drift
  read, import, and read-of-removed lifecycle run in CI. The fix round that
  shipped this release admitted this resource had no unit test; it now has
  the same lifecycle coverage as network/disk/machine.

### Changed

- **`virtax_host.proxy_protocol` switches in place** through the cluster's
  `Host/ProxyProtocol` RPC instead of forcing replacement (and re-waiting
  for DNS and certificate issuance).
- **Docs state the omission semantics**: omitting an Optional+Computed
  attribute keeps the value the resource already holds (README
  Limitations, `ssh_key.users` page); `machine.env`/`network_id` document
  why they replace despite the cluster's own RPCs; `proxy_protocol`
  documents its in-place change.

## [0.3.14] - 2026-12-28

### Changed

- **Dependencies updated** (all nine Dependabot proposals): protobuf
  1.36.12, terraform-plugin-framework 1.19.0 with terraform-plugin-go
  0.31.0, grpc 1.86.0, pinned GitHub Actions bumped, Go toolchain
  go1.26.12 and x/net v0.64.0 so govulncheck is clean and now blocks CI. Full acceptance
  suite green against virtax 0.1.25 after the bump — author-reported, as
  everywhere in this file: no logs or other artifacts are retained, so
  these claims carry only the author's word.

## [0.3.13] - 2026-12-28

### Fixed

- **Verification note: the tree passes the full acceptance suite against
  virtax 0.1.25.** The suite ran green on the first pass (all 26 scenarios,
  `ACCEPTANCE-OK`) against a single-node cluster upgraded in place from
  0.1.24 to 0.1.25 with the official `virtax-install up`, rules raised to
  13 and active, the new 0.1.25 host module built by DKMS and loaded, and
  the new guest init in place. As with every live run in this file, the
  result is author-reported: no logs or other artifacts are retained.
  What 0.1.25 changes at rules 13 — a disk or
  point in doubt is put to no new use (`DiskInDoubt` refusals), a capture
  asked of a run that ended unseen fails, placement counts the memory under
  a machine — is cluster behaviour the provider neither removes nor re-uses.
- **`doubtful` exposed on disks and points** (resource and data source): the
  API's rules-5 mark of why what the disk or point holds cannot be vouched
  for, null while it can. Rules 13 put a doubtful disk or point to no new
  use, so the mark is now actionable — the same trigger that exposed `lost`
  when 0.1.23's rules made it actionable.
- **`virtax_machine` data source no longer reads a hibernated machine's
  memory-snapshot provenance as `point_id`**: the cluster sets `from` to
  `<machine-id>.<snapshot>` while hibernated; the resource filtered that
  with `originOf`, the data source now does too.
- **`virtax_host` data source reads `proxy_protocol`**, and reports `port`
  as null while the host is detached (the API reports 0 there; the sibling
  `machine_id` already reads null).

## [0.3.12] - 2026-12-28

### Added

- **`virtax_host` and `virtax_public_port` data sources**, by `id` or by
  `name`, following the existing machine/network/disk/point lookup pattern
  (exactly one match, or the error asks for the `id`). Adds
  `client.ListHosts`; ports already listed. Registry docs pages, per-data-source
  examples, and the README/diagram counts updated to 6 data sources. The
  acceptance suite's data-source lookups still cover machine/network only;
  the new lookups were smoke-verified live by id and by name
  (author-reported, like every live claim in this file).
- **Real-use examples**: `examples/migration-dry-run`,
  `examples/incident-fork`, and `examples/pr-preview`, each capturing a
  point and rehearsing on a fork copied from its frozen boot disk, with
  cleanup steps. The full acceptance suite passed all 26 scenarios
  (`ACCEPTANCE-OK`) against virtax 0.1.24 for this release — author-reported,
  like every live run in this file.

## [0.3.11] - 2026-12-28

Docs, CI, and test hardening on top of the author-reported live-verified
0.3.10 tree. The
release's own changes are documentation, workflow, and regression tests: no
provider RPC behavior changed, so the live-verified statements below carry
over from the tree of 2026-12-28 (virtax 0.1.23 and 0.1.24, all 26 scenarios,
`ACCEPTANCE-OK`, author-reported) and were not re-run for this release; the
new reopen-backoff behavior is covered by unit tests, not by a live cluster.

### Fixed

- **An in-place machine update passes the resolved-value gate with unknown
  omitted `labels`/`tags`.** A create that omitted them leaves null in state;
  `UseStateForUnknown` keeps only a non-null value, so Terraform planned both
  unknown on every later update and the update's own pre-RPC gate refused with
  "labels/tags must be known before update; no machine RPC was sent" — any
  `running` flip or size change on such a machine failed. An omitted
  description now follows the create-time exemption: the update RPC does not
  name it, the cluster keeps its own, and the read-back fills state.
  Configured unknowns and every other unknown attribute are still refused
  before an RPC. Found by the live acceptance suite's running=false scenario.
- **Non-OCI create validation matches the API.** New EFI and point-fork creates
  reject non-empty `command`/`args` before any RPC. EFI creates and EFI forks
  also reject environment configuration. An OCI fork applies environment after
  create with stop/set/start, so its initial create request has no environment.
  Direct OCI creates send the full `Inside` configuration in the create request,
  including when `running = false`; that flag stops only after create, and an
  initial boot may already have occurred. Live first-boot workload behavior was not verified.
- **Immutable sources are not adopted on import — except a fork's
  `point_id`.** Adding or changing an immutable disk source (`image`, `url`,
  `copy_of`) on an existing object requires replacement, including when import
  left the source null and configuration supplies one. A machine's origin is
  the exception: the cluster clears a fork's origin once the fork has run, so
  import records `point_id` null while the configured value is the machine's
  real origin, and the update RPC carries no source field, so adopting it in
  place misrepresents nothing. Replacing such a fork would keep its copied
  boot disk, which the cluster refuses to start the fork from once written. A
  change between two known origins still replaces.
- **Fork import scenario is live again (was reported blocked).** The
  replacement 06a7aab planned for an imported fork whose configuration
  re-supplies `point_id` cannot execute: it keeps the fork's copied boot disk
  (its own resource), and the cluster refuses a boot disk a fork of the point
  has already written. The scenario now expects the in-place adoption again.
- **SSH key create requires non-blank `gateway_id` and `public_key` and refuses
  a typed `KeyTwice` duplicate instead of adopting it**; import the existing key
  instead. Key identity ignores comments and surrounding whitespace, so
  comment-only edits do not force replacement. Successful duplicate authorize
  semantics were not live-verified.
- **Acceptance and benchmark scripting.** Acceptance saves exact IDs for
  imports, checks duplicate SSH-key refusal followed by import and a clean
  plan, ties validation diagnostics to their resources, and reports skipped
  TLS coverage in its final output. Its scenario count and cleanup wording now
  match the script. Benchmark requires a clean post-apply plan and cleans up
  on failures and signals. The web-server upgrade walkthrough now removes
  capture/fork IDs from state before removing configuration and uses the
  saved point's `boot_disk` for rollback.

These corrections were live-verified on 2026-12-28: the full acceptance
suite passed all 26 scenarios (`ACCEPTANCE-OK`) against virtax 0.1.23,
author-reported (no logs retained, as everywhere in this file), and passed
unchanged against virtax 0.1.24 the same day (in-place-upgraded cluster,
rules 12 unchanged; no provider change was needed for that release). The
specific behaviors noted above as not live-verified (live first-boot
workload behavior and successful duplicate-authorize semantics) remain
unverified live.

### Added

- **In-memory fake of the control API for unit tests.**
  `internal/provider/fake_cluster_test.go` serves the same RPCs over plain
  gRPC on a loopback port, so create/read/update/delete/import lifecycles for
  network, disk, and machine
  (`internal/provider/integration_test.go`) run in CI with no cluster and no
  credentials. CI comments and the README describe the scope: it is a fake,
  not the real API.
- **Architecture diagram** (`.github/assets/architecture-light.svg` and
  `architecture-dark.svg`) showing Terraform, the provider, and the control
  API, with the cluster's managed object kinds labeled as a subset.
- **Security policy** ([`SECURITY.md`](SECURITY.md)) and a Code of Conduct
  ([`CODE_OF_CONDUCT.md`](CODE_OF_CONDUCT.md)).
- **Plan tests for the import-safe defaults.** The eight attributes that use
  the `keepStateUnlessConfigured`/`defaultWhenNew` wiring (host `mode`/`port`,
  public_port `protocol`/`net`/`target_port`, disk/point `pinned`, machine
  `running`) are planned through the framework's protocol pipeline in both
  cases that matter: an existing (imported) resource with the attribute
  omitted keeps the state value without a replacement, and a new resource
  with it omitted plans the documented default. Previously only the shared
  plan modifiers were unit-tested, not the schema wiring of each attribute.

### Changed

- **Docs warn about two destructive-by-design behaviors.** Configuring
  `image`/`url`/`copy_of` on an imported disk plans a replacement (the API
  never reports those sources back), so `size_bytes` is the import-safe
  attribute; and omitting both egress attributes on an existing machine that
  holds rules clears its policy to allow-all. Both pages state the behavior
  as a warning, and the disk page repeats it in its schema entries and Import
  section.
- **README Limitations state the unit suite's coverage**: full
  create/read/update/delete/import lifecycles against the fake cluster run
  for 3 of the 9 resources; the rest are covered by mapping, validation, and
  plan-modifier unit tests.
- **CI pins third-party Actions to commit SHAs** (`actions/checkout`,
  `actions/setup-go`, `hashicorp/setup-terraform`), lint is blocking, and the
  example fmt/init/validate checks run with `dev_overrides` against a built
  provider binary; the `direct {}` fallback means `terraform init` may still
  need network access. `govulncheck` runs in CI but does not block merges.
- **`internal/client/grpc.go` split into per-area files** (`grpc_disk.go`,
  `grpc_host.go`, `grpc_machine.go`, `grpc_network.go`, `grpc_point.go`,
  `grpc_port.go`, `grpc_secrets.go`, and helpers) with no
  behavior change.
- **ValidateConfig skips unresolved secret references** (crash fix), and the
  egress action/destination checks skip not-yet-known values at plan,
  re-running on the resolved configuration at apply.
- The README states the actual acceptance scenario count, describes the
  inventory check's limits, and marks historical green runs as author-reported;
  the `dev_overrides` instructions point at the directory containing the
  built binary.

### Also fixed

- **Import-safe defaults.** Host `mode`/`port`, public_port
  `protocol`/`net`/`target_port`, disk/point `pinned`, and machine `running`
  no longer use a static `Default`, which also fired on existing resources:
  an import leaves those attributes null in state, so the default seeded the
  plan and produced a perpetual destructive diff. They now use the
  `keepStateUnlessConfigured`/`defaultWhenNew` pattern machine
  `kind`/`cpus`/`memory_bytes` already use; new-resource behavior is
  unchanged, and `mode`/`protocol` still force replacement on a real change.
- **Machine event stream reopens back off with jitter.** A transient drop
  reopened the Events stream after a fixed 100ms; reopen delays double from
  100ms with jitter spread across the whole interval, reaching up to ~10s at
  the 5s cap, and a failed reopen is retried until the wait's context ends
  instead of ending the follow. `waitPhase` already derived an
  always-cancelled context; its regression test stays. In this release the
  escalation was corrected: the delay no longer restarts at 100ms on every
  drop of a flapping stream — it keeps doubling across drops and resets only
  once a stream has delivered an event again — and the wait itself is capped
  at the 5s maximum including its jitter, where delay plus full-length jitter
  could reach ~10s. Timing and attempt-count regression tests cover both.
- **Comments aligned with code.** `ImageSays` is always set by `toDisk`
  (empty fields, not nil, for an uninspected image); `AuthorizeSSHKey`
  answers `KeyTwice` for a held key rather than succeeding idempotently;
  secret-store values do live in Terraform state — only the cluster never
  returns them.
- **The acceptance workflow installs vx from the checksummed archive.** The
  vx 0.1.24 release archive is checked against a recorded sha256 sum
  (verified against independent fetches on 2026-12-28) and the binary on
  PATH is extracted from that verified tarball, not installed through the
  upstream installer script, so the run provably uses the checksummed
  binary.

## [0.3.10] - 2026-12-27

Author-reported verification against virtax 0.1.23 at rules 12 (full acceptance
suite green, three runs); no logs or other artifacts are retained. No provider
changes were needed for the rules raise itself.

### Added

- **`virtax_disk` and `data.virtax_disk` expose the disk's lost state**:
  computed `lost` and `lost_worker`, matching the marker virtax 0.1.23
  rules 12 puts on a disk whose data a worker has lost.

## [0.3.9] - 2026-12-27

Author-reported verification against virtax 0.1.22 (in-place cluster upgrade
from 0.1.21; full acceptance suite green — author-reported, as every live
claim in this file is; no logs or other artifacts are retained). Virtax 0.1.22
refuses a machine made from a point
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
  `secret_names` reports names only), `virtax_registry_credential` (stores a
  reference to the password rather than the password itself; referenced
  secret-store values still live in Terraform state), `virtax_ssh_key`
  (authorized at a gateway, revoked on destroy), and `virtax_machine` secret
  reading via `env_secret`, `env_from` and `secret_files` — applied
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
