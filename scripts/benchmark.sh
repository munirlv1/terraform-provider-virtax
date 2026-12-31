#!/bin/bash
# Measure apply, refresh-plan, and destroy times for example stacks.
# Usage: scripts/benchmark.sh [runs] [example ...]
# Requires VIRTAX_API, VIRTAX_API_KEY, terraform, vx, TF_CLI_CONFIG_FILE.
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
TF=${TF:-terraform}
RUNS=${1:-1}
if [[ ! "$RUNS" =~ ^[1-9][0-9]*$ ]]; then
  echo "benchmark: RUNS must be a positive integer (got '$RUNS')" >&2
  exit 2
fi
shift || true
EXAMPLES=("$@")
if [ ${#EXAMPLES[@]} -eq 0 ]; then
  EXAMPLES=(demo point-fork)
fi

if [ -f "$ROOT/../cluster.env" ] && [ -z "${VIRTAX_API:-}" ]; then
  set -a
  # shellcheck disable=SC1091
  . "$ROOT/../cluster.env"
  set +a
fi
: "${VIRTAX_API:?set VIRTAX_API to the cluster endpoint}"
: "${VIRTAX_API_KEY:?set VIRTAX_API_KEY to an operator/app API key}"
: "${TF_CLI_CONFIG_FILE:?set TF_CLI_CONFIG_FILE to a dev_overrides config}"

now() { date +%s.%N; }
elapsed() { awk -v a="$1" -v b="$2" 'BEGIN { printf "%.2f", b-a }'; }

rc=0
cleanup_rc=0
tmp=""
confirmed_tmp=""
cleanup() {
  local original_rc=$1
  # A second terminal signal must not interrupt the cleanup destroy. Ignored
  # dispositions are inherited by Terraform; only the EXIT trap is removed.
  trap '' INT TERM HUP
  trap - EXIT
  set +e
  # Attempt cleanup after an interruption too, but never delete state unless
  # this destroy succeeds and the run itself had not already failed.
  if [ -n "$tmp" ] && [ -d "$tmp" ]; then
    if ! (cd "$tmp" && "$TF" destroy -auto-approve -no-color); then
      echo "benchmark: destroy failed; preserved $tmp for inspection" >&2
      [ "$original_rc" -ne 0 ] || original_rc=1
      return "$original_rc"
    fi
    if [ "$original_rc" -ne 0 ]; then
      echo "benchmark: destroy succeeded; preserved $tmp after earlier failure" >&2
      return "$original_rc"
    fi
    if ! rm -rf -- "$tmp"; then
      echo "benchmark: could not remove $tmp" >&2
      return 1
    fi
    tmp=""
  fi
  return "$original_rc"
}
trap 'rc=$?; cleanup_rc=0; cleanup "$rc" || cleanup_rc=$?; if [ "$rc" -eq 0 ]; then rc=$cleanup_rc; fi; exit "$rc"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

for run in $(seq 1 "$RUNS"); do
  for example in "${EXAMPLES[@]}"; do
    src="$ROOT/examples/$example"
    [ -f "$src/main.tf" ] || { echo "skip $example (missing main.tf)"; continue; }
    tmp=$(mktemp -d)
    cp "$src/"*.tf "$tmp/"
    (
      cd "$tmp"
      t0=$(now)
      "$TF" apply -auto-approve -no-color >/dev/null
      t1=$(now)
      # A diff after apply is a convergence failure, not a successful benchmark.
      # Detailed exit 2 is a diff; 0 is clean; anything else is also an error.
      plan_rc=0
      "$TF" plan -detailed-exitcode -no-color >/dev/null || plan_rc=$?
      if [ "$plan_rc" -ne 0 ]; then
        echo "post-apply plan was not clean (exit $plan_rc)" >&2
        exit "$plan_rc"
      fi
      t2=$(now)
      "$TF" destroy -auto-approve -no-color >/dev/null
      t3=$(now)
      printf 'run=%s example=%s apply=%ss refresh_plan=%ss destroy=%ss\n' \
        "$run" "$example" "$(elapsed "$t0" "$t1")" "$(elapsed "$t1" "$t2")" "$(elapsed "$t2" "$t3")"
    )
    # The subshell's destroy succeeded, so the EXIT trap must not run it again.
    confirmed_tmp=$tmp
    tmp=""
    if ! rm -rf -- "$confirmed_tmp"; then
      echo "benchmark: could not remove confirmed-destroy directory $confirmed_tmp; preserved it for inspection" >&2
      exit 1
    fi
  done
done
