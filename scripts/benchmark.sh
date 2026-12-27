#!/bin/bash
# Measure apply, refresh-plan, and destroy times for example stacks.
# Usage: scripts/benchmark.sh [runs] [example ...]
# Requires VIRTAX_API, VIRTAX_API_KEY, terraform, vx, TF_CLI_CONFIG_FILE.
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
TF=${TF:-terraform}
RUNS=${1:-1}
shift || true
EXAMPLES=("$@")
if [ ${#EXAMPLES[@]} -eq 0 ]; then
  EXAMPLES=(demo point-fork)
fi

if [ -f "$ROOT/../cluster.env" ] && [ -z "${VIRTAX_API:-}" ]; then
  # shellcheck disable=SC1091
  set -a; . "$ROOT/../cluster.env"; set +a
fi
: "${VIRTAX_API:?set VIRTAX_API to the cluster endpoint}"
: "${VIRTAX_API_KEY:?set VIRTAX_API_KEY to an operator/app API key}"
: "${TF_CLI_CONFIG_FILE:?set TF_CLI_CONFIG_FILE to a dev_overrides config}"

now() { date +%s.%N; }
elapsed() { awk -v a="$1" -v b="$2" 'BEGIN { printf "%.2f", b-a }'; }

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
      "$TF" plan -detailed-exitcode -no-color >/dev/null
      t2=$(now)
      "$TF" destroy -auto-approve -no-color >/dev/null
      t3=$(now)
      printf 'run=%s example=%s apply=%ss refresh_plan=%ss destroy=%ss\n' \
        "$run" "$example" "$(elapsed "$t0" "$t1")" "$(elapsed "$t1" "$t2")" "$(elapsed "$t2" "$t3")"
    )
    rm -rf "$tmp"
  done
done
