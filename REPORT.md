# Engineering summary

A short account of how the provider was built and verified.

## How it was built

The provider was written for the virtax holiday hackathon (December 2026) and
then hardened in repeated rounds: independent reviews of the code and docs,
fixes for the findings, live acceptance coverage for the behaviour fixes that
needed it, and a re-run of the whole suite before each release. Those rounds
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

## Verification

- `go build ./...`, `go vet ./...`, `gofmt -l`, `go test ./...` — clean.
- `terraform fmt -check` and `terraform validate` over the examples — clean.
- `scripts/acceptance.sh` — all scenarios pass against a live virtax
  cluster (latest full run: virtax 0.1.26, rules 14, 2026-12-29, 26 scenarios
  plus the proven-change cycle, run green against the same cluster on
  2026-12-30; author-reported, no logs retained); the final inventory check
  fails for leftover `acc-`-prefixed objects and tracked IDs — it does not
  require every inventory to be empty, only that the suite leaves nothing
  of its own behind.

The full per-release history is in `CHANGELOG.md`; per-resource behaviour is
in `docs/`.
