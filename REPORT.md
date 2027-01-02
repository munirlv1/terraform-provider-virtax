# Engineering summary

A short account of how the provider was built and verified.

## How it was built

The provider was written for the virtax holiday hackathon (December 2026) and
then hardened in repeated rounds: independent reviews of the code and docs,
fixes for the findings, and live acceptance coverage for the behaviour fixes
that needed it. Those rounds
took the provider from a working prototype to the current 10 resources and 6
data sources, mostly closing plan-time and apply-time edge cases around
unknown values, imports, and drift.

## What the fix rounds covered

- **Correctness of plans.** Values that Terraform has not resolved at plan
  time (a source made in the same apply, a conditional rule list) plan what
  the apply will actually do: a replacement where one may be needed, an
  unknown the apply refines, instead of an "inconsistent final plan" failure.
- **Imports.** Reads reconstruct what the API no longer reports (boot disk,
  network, point origin, phase); immutable creation inputs the API does not
  report back are not adopted — the object plans a replacement instead — and
  explicit empty values round-trip in both directions.
- **State hygiene.** Out-of-band changes to labels, tags, ports and machine
  state surface as drift; no plan modifier masks them.
- **Secrets.** Write-only values stay write-only; schema descriptions say the
  state file must be encrypted at rest.

Every behaviour fix landed with a unit test where the framework allows one,
and behaviour fixes carried a live scenario in `scripts/acceptance.sh`, which
applies real resources against a running cluster and ends with an inventory
check that fails for any leftover of its own. The suite's coverage is not uniform —
its own README section lists what it does not exercise live.

## The proven-change workflow

`virtax_proven_change` is the provider's answer to root-on-production: an
agent works with root on forks of the real machine, the exact script it ran
is what an approved apply carries to production, and a human approves the
proof before the promote. Reviews since the first release hardened that
cycle — the marker and rollback point are checked for drift on every read,
a failed cleanup keeps the marker (and with it the rollback) instead of
orphaning them, the production write refuses symlinks, and check output is
redacted like agent output. The workflow and its limits are documented in
[`docs/resources/proven_change.md`](docs/resources/proven_change.md) and in
the [`examples/proven-change/`](examples/proven-change/) stack, which runs a
deterministic test agent — no LLM, key, or network.

## Verification

- `go build ./...`, `go vet ./...`, `gofmt -l`, `go test ./...` — clean.
- `terraform fmt -check` and `terraform validate` over the examples — clean.
- `scripts/acceptance.sh` — all scenarios pass against a live virtax
  cluster (latest full run: virtax 0.1.30, rules 16, 2027-01-01 — 28
  `scenario` blocks in total, run green against the same cluster the same
  day, on the 0.4.9 tree, after the cluster's in-place upgrade from
  0.1.29; author-reported — one person ran the suite and wrote the result
  down, no logs retained; in that 2027-01-01 run the
  `unknown-env-egress` scenario ran from a corrected scratch copy
  because the committed scenario was unrunnable — it has since been
  fixed in the repo and re-ran green from the repo script against
  virtax 0.1.30 on 2027-01-02, author-reported, as did the
  bare-build-hash configure warning fix — see the README's "Hackathon
  scope and verification" — and the previous full run was virtax
  0.1.29 on 2026-12-31); the final inventory check compares every collection
  against the baseline taken before the run, so a leftover of any name
  fails it, not only `acc-`-prefixed ones — it does not require every
  inventory to be empty, only that the suite leaves nothing of its own
  behind.

The full per-release history is in `CHANGELOG.md`; per-resource behaviour is
in `docs/`.
