
---

*Scope note: this file is the working record of the fix rounds behind the
0.3.x releases. The per-finding review/fix documents it references
(`REVIEW-*.md`, `FIX-*.md`) are the maintainer's private working notes and are
not part of the published repository.*

## 15. Fix round from REVIEW-GLM2.md (26 Dec 2026)

The fifth independent review (GLM2) verified the 0.3.2 fixes live and found no
Critical issues, but three regressions from that round (G1 targetless public
ports, G2 explicitly empty inside collections, G3 masked out-of-band
label/tag clears) plus five smaller correctness items (G4–G8). This round
closes all eight; the release is `0.3.3`. The per-finding account, with the
fix and its proof, is `FIX-GLM2.md`.

### 15.1 Findings closed

| Finding | Fix | Proof |
|---|---|---|
| G1 targetless/detached `public_port` | state nulls only `machine_id`; `net`/`target_port` come from the prior/plan; an explicit `machine_id = ""` is kept | `TestPublicPortStateDetached`; live targetless create → clean plan, attach → clean, clear → detached and clean |
| G2 empty inside collections | `insideInto` adopts only an explicitly empty prior for `command`, `args`, `env`, `env_secret`, `env_from`, `secret_files`; `imageOrConfigured` keeps an empty configured command/args over the image's | `TestInsideEmptyCollections`; live machine with all six empty → running, state holds the empties, clean plan |
| G3 masked out-of-band clear | `adoptEmpty` requires `len(prior.Elements()) == 0` for labels and tags | `TestAdoptEmptyCollections`; live `vx network update --no-labels --no-tags` → plan diff → apply restores |
| G4 missing validators / octal | `intBetween` on `max_cpus`, `max_memory_bytes`, `public_port.port`; `octalMode` requires a leading `0` | live `terraform validate` rejects −1 ceilings, port −1 and mode `"400"` |
| G5 empty values elsewhere | `adoptEmptyList`/`adoptEmptyMap`/`adoptEmptyString` for `public_port.from`, `ssh_key.users`/`name`, `machine.network_id`, `host.machine_id`, `public_port.machine_id`; `username` gets `nonEmptyString` because the cluster rejects an empty one | live create with `from = []`, `users = []`, `name = ""`, `network_id = ""`, `machine_id = ""` → clean plan; empty `username` rejected at validate |
| G6 `kind`/`host.mode`/`protocol` | `oneOfString` validators (`oci`/`efi`, `http`/`tls`/`pass`, `tcp`/`udp`) | live `terraform validate` rejects `"EFI"` and `"bogus"` |
| G7 state-encryption overclaim | schema description now says the values are sensitive and stored in state, so encrypt the state at rest | `terraform providers schema -json` checked in acceptance |
| G8 paused/hibernated machines | client `ResumeMachine`/`WakeMachine`; Update resumes/wakes instead of Start; Delete stops a paused machine first; a hibernation checkpoint is no longer adopted into `point_id` | live pause → apply → running, hibernate → apply → running (no replacement), destroy from paused succeeds |

The G8 investigation also found why hibernation used to plan a replacement:
the cluster reports the checkpoint it makes in `Placed.from`, and
`machineState` adopted that into `point_id` even when the configuration had
no `point_id`. The adoption is gone; a configured `point_id` is still kept
from prior state, and an import still reads the API's `from` when it has one.

### 15.2 Ponytail cuts taken

- Dropped the unused `grpcClient.conn` field and its assignment.
- Repaired the malformed `TestForkKeepsPointSize` comment.
- Added `https://host:port` to the `dialTarget` error message.
- Corrected `TestAlreadyThere`'s "Conflict" wording to `FailedPrecondition`.

### 15.3 Verification

```
go build ./...                  -> ok
go vet ./...                    -> ok
go test -race -count=1 ./...    -> ok (client 1.7 s, provider 1.0 s)
gofmt -l (hand-written)         -> clean
terraform fmt -check (4 examples) -> clean
terraform validate (4 examples) -> Success (demo, host, point-fork, web-server)
scripts/acceptance.sh           -> ACCEPTANCE-OK, exit 0, 0 "Error:" lines
```

The acceptance suite gained scenarios for G1 (targetless port, attach,
detach), G2 (all six explicitly empty inside collections), G3 (out-of-band
label/tag clear), G5 (empty values elsewhere and the empty-username
rejection), G8 (pause/resume, hibernate/wake, destroy from paused), plus
G4/G6 validator assertions and the G7 schema-description check in the
existing validate scenario. It still ends with a clean inventory:
machine/network/disk/port/point/gateway/host = 0.

### 15.4 Line counts

Hand-written non-test code goes from 5,213 to 5,318 (+105: the adoption
helpers, Resume/Wake, the validators and the G1/G2 state fixes), and tests
from 747 to 831 (+84). No generated file changed.

### 15.5 Boundaries

Only this machine was used. Nothing was published, pushed, emailed or
recorded. No secret value was printed; `cluster.env` stays mode `600`. The
built provider binary used for validation is removed from the tree.

---

## 16. Fix round from REVIEW-GLM3.md (26 Dec 2026)

The sixth independent review (GLM3) verified the 0.3.3 fixes live and found no
Critical issue, but one Major correctness bug every prior review missed (resize
ordering) and four Minor edges the 0.3.3 round left partial. This round closes
§2.1–§2.5; the release is `0.3.4`. The per-finding account, with the fix and
its proof, is `FIX-GLM3.md`.

### 16.1 Findings closed

| Finding | Fix | Proof |
|---|---|---|
| §2.1 resize ordering (Major) | `phaseChange` brings a stopped, paused or hibernated machine to `running` before `ResizeMachine`; a machine already running resizes before the stop; a failed resize stops a machine brought up only for it | `TestPhaseChange`; live stopped, paused and hibernated resizes (1→2, 2→3, 3→4) end in the phase their plans want (stopped for the stopped case, running for the paused and hibernated ones) with `shape.cpus` as planned and a clean plan |
| §2.2 canonical octal (G4) | `octalMode` requires `"0"+strconv.FormatUint(mode, 8)` | `TestOctalModeCanonical`; live `terraform validate` rejects `"00400"`, `"0001"` and `"400"` |
| §2.3 empty address/ports/user (G5) | empty `address` is rejected at plan time (`nonEmptyString` hint); `egress_rules[].ports` and `secret_files[].user` adopt the configured empty from the prior rule/file | `TestEgressRulesKeepEmptyPorts`, `TestInsideKeepsConfiguredEmptyUser`; live create with `ports = []`, `user = ""` and an allocated address → clean plan; `address = ""` rejected at validate |
| §2.4 import of explicit empties (G1/G2) | a targetless port import seeds `net`/`target_port` from the schema defaults; `requiresReplaceUnlessEmpty` keeps an import's explicit empty from forcing a replacement | `TestRequiresReplaceUnlessEmpty`; live range-only port import → clean plan; machine import with the six empties → in-place update, no replacement, clean after it |
| §2.5 docs/release hygiene | `README.md` says 0.3.4; the built binary is removed | README and tree check |

Note on §2.4: Terraform core refuses a plan modifier that nulls a known
configured value ("planned value cty.NullVal does not match config value"), so
the normalization the review suggests cannot be implemented that way. The
import edge is closed the other way the review allows: the state keeps the
empty value and the replacement is suppressed for an import, so the worst case
is one no-op in-place update instead of destroying the machine.

### 16.2 Ponytail cuts taken

- The `insideInto` comment now says an explicitly empty collection is kept as
  well as one equal to the image's.
- Unit tests for the octal canonical rule and the resize order; the acceptance
  suite asserts `public_port.protocol` and the import of explicit empties.
- No new dependency, helper package or generated file.

### 16.3 Verification

```
go build ./...                  -> ok
go vet ./...                    -> ok
go test -race -count=1 ./...    -> ok (client 1.7 s, provider 1.0 s)
gofmt -l (hand-written)         -> clean
terraform fmt -check (4 examples) -> clean
terraform validate (4 examples) -> Success (demo, host, point-fork, web-server)
scripts/acceptance.sh           -> ACCEPTANCE-OK, exit 0, 0 "Error:" lines
```

The acceptance suite gained: a stopped-machine resize, plus paused and
hibernated resizes in the G8 scenario; a range-only targetless-port import; an
import of the six explicit empties; a create with `egress_rules[].ports = []`,
`secret_files[].user = ""` and an allocated `address`; and validate rejections
of `address = ""`, `"00400"`, `"0001"` and `protocol = "bogus"`. It still ends
with machine/network/disk/port/point = 0.

### 16.4 Line counts

Hand-written non-test code goes from 5,318 to 5,451 (+133: `phaseChange`, the
resize order, the conditional replacement, the canonical octal rule, the
per-rule/per-file empty adoption and the port import seed), and tests from 831
to 957 (+126). No generated file changed.

### 16.5 Boundaries

Only this machine was used. Nothing was published, pushed, emailed or
recorded. No secret value was printed; `cluster.env` stays mode `600`. The
built provider binary used for validation is removed from the tree.

---

## 17. Fix round from REVIEW-GLM4.md (26 Dec 2026)

The seventh independent review (GLM4) verified the 0.3.4 fixes live and found
no Critical or Major issue, but five Minor must-fixes: `egress_rules = []`
still failed planning with an invalid plan, three explicit-empty import shapes
still planned a replacement (and removing an explicit empty did too), the
resize order still failed in two in-progress phase windows, the docs described
the pre-0.3.4 import behaviour, and the acceptance suite neither covered the
new edges nor destroyed a failed scenario. This round closes §2.1–§2.5; the
release is `0.3.5`. The per-finding account, with the fix and its proof, is
`FIX-GLM4.md`.

### 17.1 Findings closed

| Finding | Fix | Proof |
|---|---|---|
| §2.1 empty `egress_rules` | a non-null empty list is rejected in `validateEgressConfig` with "Omit egress_rules to have no rules"; the schema and docs say so | `TestValidateEgressRejectsEmptyRules`; a live plan rejects `egress_rules = []` (and so does `terraform validate` for a literal value, which runs the same check), and `egress_all = false` with no rules still validates |
| §2.2 remaining explicit-empty imports | `requiresReplaceUnlessEmptyString` on `network_id` and an SSH key's `name`, and `requiresReplaceUnlessEmptyOrEmptyUser` on `secret_files`, skip the replacement when the only difference is an explicitly empty value the API reports as absent; the collection rule also covers the reverse (state empty, config null) | `TestRequiresReplaceUnlessEmptyString`, `TestSecretFilesEmptyUserConvergence`, the reverse cases in `TestRequiresReplaceUnlessEmpty`; live imports of `network_id = ""`, `ssh_key.name = ""` and `secret_files[].user = ""` plan one in-place update and are clean after it, and removing them is the same in place |
| §2.3 in-progress phase windows | `phaseSettled` reports a machine still moving to its wanted phase, and Update waits for it to arrive before planning a move or a resize; a rollback stop that fails is reported | `TestPhaseSettled` and the settled cases in `TestPhaseChange`; live: a starting machine (stopped/wanted running) with a plan that wants it stopped and resized ends stopped with `shape.cpus = 2`, a stopping machine (running/wanted stopped) with a plan that wants it running ends running, and a resize past the ceiling leaves the machine stopped at its old size |
| §2.4 docs | the `insideInto` comment, the README and `docs/resources/machine.md` import paragraphs, the `egress_rules = []` rule and the `user = ""` behaviour describe the one-time in-place convergence; this report's §16.1 wording no longer says every stable resize ends stopped | doc read |
| §2.5 test hygiene | the acceptance trap destroys the scenario that was running when a check failed; scenarios cover the empty rules, the three import shapes and their reverse, both phase windows and the resize rollback; inventories also check gateways, secret stores and registry credentials | live acceptance run |

Note on §2.1: the other answer the review allows — treating a non-null empty
list as configured and keeping it in plan and state — is not implementable
without redefining the policy, because the API stores `Everything(true)` for
what an empty rule list would mean, and Terraform will not let the provider
plan null for a value the configuration sets. Rejecting the empty list at plan
time with the omission that does mean "no rules" is the same shape as the empty
`public_port.address`, and it turns an invalid-plan failure into a plan-time
message. `terraform validate` runs the same check, but only on a value it can
see: a list that arrives through a variable is rejected at plan time, not at
validate.

### 17.2 Ponytail cuts taken

`egressChanged` passes the plan's rules as the prior, so an explicitly empty
`ports` list matches the API's no-ports answer and an unrelated update no
longer calls `SetMachineEgress` for it (the review's optional cut).

### 17.3 Verification

```
go build ./...                  -> ok
go vet ./...                    -> ok
go test -race -count=1 ./...    -> ok (client 1.7 s, provider 1.0 s)
gofmt -l (hand-written)         -> clean
terraform fmt -check (4 examples) -> clean
terraform validate (4 examples) -> Success (demo, host, point-fork, web-server)
scripts/acceptance.sh           -> ACCEPTANCE-OK, exit 0, 0 "Error:" lines
```

The acceptance suite gained: the `egress_rules = []` rejection and the
`egress_all = false` shape that replaces it; an import of a machine with
`network_id = ""`, `command = []` and `secret_files[].user = ""` plus an SSH
key with `users = []`/`name = ""`, their one in-place update, and the reverse
removal; both in-progress phase windows, the already-running resize-then-stop
order, and a resize past `max_cpus` that fails and leaves the machine stopped
at its old size. It still ends with
machine/network/disk/port/point/host/gateway = 0 and no secret store or
registry credential.

### 17.4 Line counts

Hand-written non-test code goes from 5,451 to 5,622 (+171: the empty-rules
validation, the two converging plan modifiers, `phaseSettled`, the settle wait
and the rollback reporting) and tests from 957 to 1,121 (+164). No generated
file changed.

### 17.5 Boundaries

Only this machine was used. Nothing was published, pushed, emailed or
recorded. No secret value was printed; `cluster.env` stays mode `600`. The
built provider binary used for validation is removed from the tree.

## 18. Fix round from REVIEW-GLM5.md (26 Dec 2026)

The eighth independent review (GLM5) verified the 0.3.5 fixes live and found no
Critical or Major issue, but three Minor must-fixes in the plan logic and two
zero-risk gaps: an egress value that is unknown at plan still failed the plan
or the apply, removing `egress_rules` while `egress_all` was unset never
converged, an unknown-at-plan `inside` value planned an update that failed at
apply, two documentation nits, and three acceptance-hygiene gaps. This round
closes §2.1–§2.5; the release is `0.3.6`. The per-finding account, with the fix
and its proof, is `FIX-GLM5.md`.

### 18.1 Findings closed

| Finding | Fix | Proof |
|---|---|---|
| §2.1 egress values unknown at plan | `ModifyPlan` leaves a configured `egress_rules`/`egress_all` that Terraform has not resolved unknown in the plan; `egressAtApply` reads the resolved configuration in Create and Update, and runs the plan-time checks on the resolved value, so a resolved `[]` or a list next to `egress_all` is refused at apply instead of silently meaning something else | `TestEgressAtApply`; live: a machine whose rule list depends on a disk made in the same apply gets that rule (`allow 0.0.0.0/0`), the same shape on an existing machine updates the rule in place (`deny 10.0.0.0/8`), and an unknown `egress_all` resolves to `false` with the cluster letting nothing out; every plan after them is clean |
| §2.2 removing `egress_rules` with `egress_all` unset | neither attribute configured means no rules, so `ModifyPlan` plans `egress_all = true` with no rules on an existing machine too, Update clears the policy, and the schema, README and `docs/resources/machine.md` say the rules are cleared | live: removing the attribute plans `- egress_rules` and `egress_all: false -> true`, the apply leaves the cluster at `true`, and the plan before the removal and the two after it are clean; the unit tests cover the modifiers |
| §2.3 inside values unknown at plan | the four converging plan modifiers treat an unknown plan value on an existing machine as a replacement, as the framework's own `RequiresReplace` does | the unknown cases in `TestRequiresReplaceUnlessEmpty`, `TestRequiresReplaceUnlessEmptyString` and `TestSecretFilesEmptyUserConvergence`; live: a `command` and an `env` key that depend on a disk made in the same apply plan `# forces replacement` and apply cleanly, with the resolved values in state |
| §2.4 docs | this report and the changelog say the empty list is rejected at plan time (validate sees a literal value only), and §17.4's count is corrected to 5,622 | doc read |
| §2.5 test hygiene | the trap removes the resources a scenario took out of state for an import test, by the ID recorded before the `state rm`; the phases scenario asserts the starting window and catches it again when the start already settled; the SSH-key reverse direction is covered live | live acceptance run |

Note on §2.3: an unknown value that resolves to the one the machine already has
still replaces it. Terraform plans a replacement for an unknown value because
it cannot tell that case from a real change, and the apply is consistent: the
destroy runs before the re-plan, so the machine is recreated and the next plan
is clean. Planning an update instead (the 0.3.5 behaviour) failed the apply
whenever the value did change, which is the case the configuration asked for.

Note on §2.2: clearing the rules when the attribute is omitted is the semantics
the schema and the docs already promised ("omit for no rules: everything out"),
and the plan shows the removal, so an imported machine whose configuration does
not declare its policy is opened by a plan that says so. Keeping the applied
policy instead would need the computed attributes kept from state as well, and
`labels`/`tags` are null in state for a machine that has none, so that plan
would still report an update on every run.

### 18.2 Verification

```
go build ./...                  -> ok
go vet ./...                    -> ok
go test -race -count=1 ./...    -> ok (client 1.7 s, provider 1.0 s)
gofmt -l (hand-written)         -> clean
terraform fmt -check (4 examples) -> clean
terraform validate (4 examples) -> Success (demo, host, point-fork, web-server)
scripts/acceptance.sh           -> ACCEPTANCE-OK, exit 0
```

The acceptance suite gained: the egress values unknown at plan (a rule list on
a new machine, the same shape on an existing machine resolving in the same
apply, and `egress_all`), the `egress_rules` removal with `egress_all` unset
(the removal planned, the policy cleared, a clean plan before and two after
it), the inside values unknown at plan (`command` and an `env` key, each
planning and applying a replacement), the asserted starting window, the
SSH-key reverse direction, and the trap's ID-based cleanup. It still ends with
machine/network/disk/port/point/host/gateway = 0 and no secret store or
registry credential.

### 18.3 Line counts

Hand-written non-test code goes from 5,622 to 5,693 (+71: the unknown branch in
`ModifyPlan`, `egressAtApply` and its wiring in Create and Update, and the
unknown branch in the four converging plan modifiers) and tests from 1,121 to
1,239 (+118). `scripts/acceptance.sh` goes from 1,103 to 1,384 lines. No
generated file changed.

### 18.4 Boundaries

Only this machine was used. Nothing was published, pushed, emailed or
recorded. No secret value was printed; `cluster.env` stays mode `600`. The
built provider binary used for validation is removed from the tree.

## 19. Fix round from REVIEW-GLM6.md (26 Dec 2026)

The ninth independent review (GLM6) verified the 0.3.6 fixes live and found
no Critical or Major issue: one Minor must-fix, `adoptWhenEmpty` still
returning early on an unknown plan value, plus zero-risk notes on the docs,
the acceptance and two counts. This round closes §2.1 and takes the notes,
and fixes one more edge of the same unknown-at-plan class that was found
while pinning the acceptance to `(known after apply)`. The release is
`0.3.7`. The per-finding account, with the fix and its proof, is
`FIX-GLM6.md`.

### 19.1 Findings closed

| Finding | Fix | Proof |
|---|---|---|
| §2.1 `adoptWhenEmpty` unknown at plan | the modifier sets `RequiresReplace` when the plan value is unknown and the state holds a value, as the framework's own `RequiresReplace` does; the import adoption is unchanged, and an unknown value on a state that holds none is adopted at apply | `TestAdoptWhenEmpty` (three unknown cases; the replacement one fails without the branch); live: an existing disk's `copy_of` and a fork's `point_id` changed to sources made in the same apply each plan `# forces replacement`, apply once and leave a clean plan, where the provider without the branch plans an update that fails with "inconsistent final plan" |
| §4 empty-list wording | the schema description, the README and `docs/resources/machine.md` say an empty `egress_rules` list is rejected at plan time, or at apply when it was unknown at plan and resolves to empty | doc read; live: the refusal at apply, with no machine created |
| §4 `(known after apply)` | the three egress scenarios check the plan before each apply; the `egress_all` step now depends on a disk made in that apply, since the disk it used was already in state and the value was known at plan | live acceptance run |
| §4 "three plans" | `FIX-GLM5.md` §2.2 and §5 and this report's §18.1 and §18.2 say the plan before the removal and the two after it are clean | doc read |
| §4 resolved-empty-list case | a scenario applies a rule list that resolves to `[]`, asserts the refusal and that no machine exists, and destroys the disks and the network it made; the exit trap removes by ID whatever a failed scenario still holds in state | live; a copy of the suite that exits right after the refused apply leaves the inventories at zero |
| found this round: `egress_all` unknown at plan on a machine that holds rules | `ModifyPlan` plans the rules as removed as well, which is what the apply does once the value resolves | `TestModifyPlanUnknownEgress` (four shapes; two fail without the change); live: `~ egress_all = false -> (known after apply)` and `- egress_rules … -> null`, the cluster at `false`, a clean plan |

Note on §2.1: the branch is keyed on the attribute's state value, not on the
resource's state object. The API never reports a disk's source, so every
imported disk holds null for it; keyed on the resource, an imported disk whose
source is made in the same apply would be destroyed and recreated for a value
the provider adopts in place when it is known. An unknown value that resolves
to the one the resource already holds still replaces it, as with the inside
attributes in 0.3.6.

Note on the apply-time checks: the refusal of a list that resolves to `[]`
is Terraform's, not the provider's. Terraform validates the configuration
again at apply, once the value is known, and the same validation refuses a
`terraform destroy` run on that configuration; `egressAtApply` sees a known
plan by then and returns it unchanged. This answers the review's §4 note on
what resolves the value. The 0.3.6 acceptance's `egress_all` step never had an
unknown value at plan, which is why the edge above was not reached then.

### 19.2 Verification

```
go build ./...                  -> ok
go vet ./...                    -> ok
go test -race -count=1 ./...    -> ok (client 1.7 s, provider 1.0 s)
gofmt -l (hand-written)         -> clean
terraform fmt -check (4 examples) -> clean
terraform validate (4 examples) -> Success (demo, host, point-fork, web-server)
scripts/acceptance.sh           -> ACCEPTANCE-OK, exit 0 (474 s)
```

The acceptance suite gained the `# forces replacement` scenarios for a disk's
`copy_of` and a fork's `point_id`, the `(known after apply)` checks in the
egress scenarios, and the resolved-empty-list refusal. It still ends with
machine/network/disk/port/point/host/gateway = 0 and no secret store or
registry credential.

### 19.3 Line counts

Hand-written non-test code goes from 5,693 to 5,713 (+20: the unknown branch
in `adoptWhenEmpty`, the rules-removed plan in `ModifyPlan` and the
apply-time clause in the schema description) and tests from 1,239 to 1,330
(+91). `scripts/acceptance.sh` goes from 1,384 to 1,590 lines. No generated
file changed.

### 19.4 Boundaries

Only this machine was used. Nothing was published, pushed, emailed or
recorded. No secret value was printed; `cluster.env` stays mode `600`. The
built provider binaries used for validation and the before/after checks live
under `/tmp`; nothing is built in the tree.

## 20. Fix round from REVIEW-GLM7.md (26 Dec 2026)

The tenth independent review (GLM7) verified the 0.3.7 fixes live and found
no Critical or Major issue: one Minor must-fix, an unknown `egress_rules`
flipping `egress_all` at apply, plus zero-risk notes on the acceptance trap
and the docs. This round closes §2 on both live shapes the review reported and
takes the notes, including the optional schema sentences. The release is
`0.3.8`. The per-finding account, with the fix and its proof, is
`FIX-GLM7.md`.

### 20.1 Findings closed

| Finding | Fix | Proof |
|---|---|---|
| §2 an unknown `egress_rules` flips `egress_all` at apply | when `egress_rules` is unknown at plan and `egress_all` is not configured, `ModifyPlan` plans `egress_all` unknown too, so Terraform refines it to the value the resolved list decides | `TestModifyPlanUnknownEgress` (five shapes; cases 4 and 5 fail without the change); live: an unknown list on a machine that holds none plans `~ egress_all = true -> (known after apply)`, applies once and leaves a clean plan; the mirror, a list that resolves to null on a machine that holds rules, plans `~ egress_all = false -> (known after apply)`, applies once and leaves a clean plan. Without the change the same shapes fail at apply with "Provider produced inconsistent final plan" (`was cty.True, but now cty.False` and the mirror) |
| §5.2 trap by-ID fallback | the kind map knows secret stores and registry credentials; the loop has the two-word `vx secret store remove` arm and removes a store last, once nothing refers to it | code read; no current scenario reaches it |
| §5.2 docs apply-time clause | `docs/resources/disk.md`, `docs/resources/public_port.md` and `docs/resources/registry_credential.md` say the plan-time refusal also happens at apply when the value was not known at plan | doc read |
| optional schema descriptions | `point_id`, `image`, `url` and `copy_of` mention the unknown-at-plan replacement, as the machine and disk docs already did | doc read |
| optional live `image`/`url` case | skipped: the four attributes share the `adoptWhenEmpty` modifier, whose live proof for `copy_of` and a fork's `point_id` already exercises the path | the review calls it optional |
| §4 `egressAtApply` comment | the comment now says the plan keeps the configured value unknown and that Terraform's apply-time re-validation refuses a conditional list that resolves to empty | code read |

The 0.3.7 changelog entry called §2.1 "the last unknown-at-plan edge". That
was wrong: this edge was already in the 0.3.6 branch, and the 0.3.7 acceptance
did not reach either failing shape. The entry now says "one unknown-at-plan
edge", and the 0.3.8 entry records the correction.

### 20.2 Verification

```
go build ./...                  -> ok
go vet ./...                    -> ok
go test -race -count=1 ./...    -> ok (client 1.7 s, provider 1.1 s)
gofmt -l (hand-written)         -> clean
go mod tidy -diff / verify      -> clean / all modules verified
terraform fmt -check (4 examples) -> clean
terraform validate (4 examples) -> Success (demo, host, point-fork, web-server)
scripts/acceptance.sh           -> ACCEPTANCE-OK, exit 0 (7m48.9s, zero Error: lines)
```

The acceptance suite gained the "an unknown rule list that flips egress_all
applies once" scenario, which covers both shapes with a clean apply and a
clean plan each. It still ends with machine/network/disk/port/point/host/gateway
= 0 and no secret store or registry credential.

### 20.3 Line counts

Hand-written non-test code goes from 5,713 to 5,726 (+13: the conditional and
its comment, the four source-attribute schema descriptions and the
`egressAtApply` comment correction) and tests from 1,330 to 1,339 (+9).
`scripts/acceptance.sh` goes from 1,590 to 1,711 lines (+121: the new scenario
and the trap's two kinds). No generated file changed.

### 20.4 Boundaries

Only this machine was used. No new Boxd machine was created, and nothing was
purchased, published, pushed, emailed, messaged or recorded. No secret value
was printed; `cluster.env` stays mode `600`. The built provider binaries used
for validation, the acceptance and the before/after checks live under `/tmp`;
nothing is built in the tree.
