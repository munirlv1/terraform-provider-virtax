#!/bin/bash
# End-to-end live acceptance against a running virtax cluster: the demo stack,
# then one scenario per behaviour the provider fixes or guards. Most scenarios
# end with a clean plan and a destroy; a few are validate-only or
# expected-failure checks (empty-egress, validate, non-oci-create,
# egress-unknown-empty, and tls when it cannot run). Cleanup is attempted on
# exit; failures are reported and the temp state is preserved for inspection.
# The final inventory check prints cluster-wide totals and checks leftover
# acc-*-named objects plus exact IDs saved from unnamed/fixed-name fixtures.
# Inventory/vx/jq failures also fail the final check.
# Requires VIRTAX_API and VIRTAX_API_KEY (or ../cluster.env), terraform, vx,
# jq, openssl, python3 and ssh-keygen, and TF_CLI_CONFIG_FILE pointing at a
# dev_overrides config for this provider. The config check proves the
# override NAMES this tree's directory and that a binary exists there — it
# cannot prove the binary is current: rebuild before a run you intend to
# quote.
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
TF=${TF:-terraform}
VX=${VX:-vx}
DEMO="$ROOT/examples/demo"

if [ -f "$ROOT/../cluster.env" ] && [ -z "${VIRTAX_API:-}" ]; then
  set -a
  # shellcheck disable=SC1091
  . "$ROOT/../cluster.env"
  set +a
fi
: "${VIRTAX_API:?set VIRTAX_API to the cluster endpoint}"
: "${VIRTAX_API_KEY:?set VIRTAX_API_KEY to an operator/app API key}"
: "${TF_CLI_CONFIG_FILE:?set TF_CLI_CONFIG_FILE to a dev_overrides config}"

# The dev_overrides config must point at THIS tree's provider directory.
# Anything else silently runs the scenarios against a different build — or
# against a released provider, where none of the guarded behaviours hold —
# and every green check in the log belongs to code this tree did not ship.
# The check proves the override NAMES this tree's directory and that a
# binary exists in it; it cannot prove the binary is up to date with the
# tree's sources (a stale build passes every check here) — rebuild before a
# run you intend to quote. Both directions are asserted: an unreadable
# config fails, and a config whose override names another directory fails.
accept_tfrc=$TF_CLI_CONFIG_FILE
if [ ! -r "$accept_tfrc" ]; then
  echo "TF_CLI_CONFIG_FILE $accept_tfrc is not readable; dev_overrides would be ignored" >&2
  exit 1
fi
repo_dir=$(cd "$ROOT" && pwd)
# The config may be written in either accepted shape: the one-line override
# this script always used, or the official block form
#   provider_installation {
#     dev_overrides {
#       "munirlv1/virtax" = "/path/to/tree"
#     }
#   }
# which spans lines. Read the whole file, strip comments, flatten it to one
# line, and take the value of THIS provider's assignment inside the first
# dev_overrides block. Pure parameter expansion: a config with no match, or
# one that would trip a pipefail SIGPIPE, must reach the refusals below
# with their messages, not kill the script on the way.
accept_flat=$(tr '\t' ' ' < "$accept_tfrc" | sed -e 's/#.*//' | tr '\n' ' ' | sed -e 's/[[:space:]]\+/ /g')
provider_dir=''
case "$accept_flat" in
  *dev_overrides*)
    rest=${accept_flat#*dev_overrides} # drop everything before the first block
    rest=${rest%%\}*}                  # keep what precedes the block's closing brace
    keyval=${rest#*\"munirlv1/virtax\"*=}
    if [ "$keyval" != "$rest" ]; then
      keyval=${keyval#*\"}
      provider_dir=${keyval%%\"*}
    fi
    ;;
esac
if [ -z "$provider_dir" ]; then
  echo "TF_CLI_CONFIG_FILE $accept_tfrc names no munirlv1/virtax dev_overrides directory" >&2
  exit 1
fi
# A relative directory would resolve against whatever cwd the run started
# from, not against the tree the config meant; the override must be
# absolute (or ~/$VAR-relative, expanded below) so the comparison below
# compares the directories that were meant.
case "$provider_dir" in
  /*) ;;
  '~'*) ;;
  '$'*) ;;
  *)
    echo "TF_CLI_CONFIG_FILE's dev_overrides directory $provider_dir is relative; use an absolute path" >&2
    exit 1
    ;;
esac
provider_dir=$(printf '%s' "$provider_dir" | sed -e "s|^~|$HOME|" -e "s|^\\\$ROOT|$repo_dir|")
if [ ! -d "$provider_dir" ]; then
  echo "TF_CLI_CONFIG_FILE's dev_overrides directory $provider_dir does not exist" >&2
  exit 1
fi
resolved_provider_dir=$(cd "$provider_dir" && pwd)
if [ "$resolved_provider_dir" != "$repo_dir" ]; then
  echo "TF_CLI_CONFIG_FILE's dev_overrides points at $resolved_provider_dir, not this tree ($repo_dir)" >&2
  exit 1
fi
if [ ! -x "$repo_dir/terraform-provider-virtax" ]; then
  echo "this tree has no built terraform-provider-virtax; run go build -o terraform-provider-virtax . first" >&2
  exit 1
fi

for tool in jq openssl python3 ssh-keygen; do
  command -v "$tool" >/dev/null 2>&1 || { echo "acceptance.sh needs $tool" >&2; exit 1; }
done

# Say which cluster this run targets — endpoint host only, never the key —
# so an operator reading the log can tell a wrong-cluster run from a real
# cleanup failure.
endpoint_host=$(printf '%s' "$VIRTAX_API" | sed -e 's|^[a-z]*://||' -e 's|[:/].*||')
echo "acceptance target: ${endpoint_host:-<unreadable>} (key not printed)"

# Confirm the cluster identity before making anything: its build string is
# what a log's inventory lines belong to, so a run against the wrong cluster
# names itself instead of leaving acc-* objects somewhere unnoticed.
if ! cluster_version=$("$VX" cluster version --json 2>/dev/null) ||
   ! cluster_build=$(printf '%s' "$cluster_version" | jq -er '.build // empty'); then
  echo "could not read the cluster's build; refusing to run against an unconfirmed cluster" >&2
  exit 1
fi
echo "cluster build: $cluster_build"

TMP=$(mktemp -d)
PROXY_PID=""
GATEWAY_ID=""
SCENARIO_DIR=""
TLS_SKIPPED=0
FINAL_REPORTED=0
TRACKED_IDS=()
# Exact IDs for objects removed from state for an import or replacement. They
# are fallback cleanup targets only; successful imports and destroys retire them.
FORGET=()
require_id() {
  local kind=$1 id=$2
  if [ -z "$kind" ] || [ -z "$id" ] || [ "$id" = "null" ]; then
    echo "invalid $kind ID '$id'" >&2
    return 1
  fi
  if [ "$kind" = "ssh-key" ]; then
    case "$id" in
      *"|"*"|"*) echo "invalid ssh-key ID '$id' (want GATEWAY_ID|KEY_ID)" >&2; return 1 ;;
      *"|"*) ;;
      *) echo "invalid ssh-key ID '$id' (want GATEWAY_ID|KEY_ID)" >&2; return 1 ;;
    esac
    if [ -z "${id%%|*}" ] || [ -z "${id#*|}" ] ||
      [ "${id%%|*}" = "null" ] || [ "${id#*|}" = "null" ]; then
      echo "invalid ssh-key ID '$id' (want GATEWAY_ID|KEY_ID)" >&2
      return 1
    fi
  fi
}
forget() {
  local pair="$1|$2" existing
  require_id "$1" "$2" || return 1
  for existing in ${FORGET[@]+"${FORGET[@]}"}; do
    [ "$existing" = "$pair" ] && return 0
  done
  FORGET+=("$pair")
}
forgot() {
  local pair="$1|$2" existing
  local kept=()
  require_id "$1" "$2" || return 1
  for existing in ${FORGET[@]+"${FORGET[@]}"}; do
    [ "$existing" = "$pair" ] || kept+=("$existing")
  done
  FORGET=(${kept[@]+"${kept[@]}"})
}
# id_present returns 0 for present, 1 for absent, and 2 when the inventory
# cannot be read. Checking first makes fallback cleanup idempotent after a
# successful Terraform destroy.
id_present() {
  local kind=$1 id=$2 inventory collection rc left
  require_id "$kind" "$id" || return 2
  case "$kind" in
    "secret store")
      inventory=$("$VX" secret store list --json) || return 2
      collection=stores
      ;;
    "registry-credential")
      inventory=$("$VX" registry-credential list --json) || return 2
      collection=credentials
      ;;
    ssh-key)
      inventory=$("$VX" gateway list --json) || return 2
      collection=gateways
      ;;
    *)
      inventory=$("$VX" "$kind" list --json) || return 2
      collection="${kind}s"
      ;;
  esac
  if [ "$kind" = "ssh-key" ]; then
    local gateway=${id%%|*} key=${id#*|}
    require_id gateway "$gateway" || return 2
    require_id key "$key" || return 2
    rc=0
    left=$(printf '%s' "$inventory" | jq -er --arg gateway "$gateway" --arg id "$key" '
      if (.gateways | type) != "array" then error else
        [.gateways[] | select(.id == $gateway)] as $matches
        | if ($matches | length) == 0 then 0
          elif ($matches | length) == 1 and (($matches[0].keys // null) == null) then 0
          elif ($matches | length) == 1 and ($matches[0].keys | type) == "array"
          then [$matches[0].keys[] | select(.id == $id)] | length
          else error end
      end') || rc=$?
    [ "$rc" -eq 0 ] || return 2
    [ "$left" -eq 0 ] && return 1
    [ "$left" -gt 0 ] && return 0
    return 2
  fi
  printf '%s' "$inventory" | jq -e --arg id "$id" --arg collection "$collection" \
    '(.[$collection] | type == "array") and any(.[$collection][]; .id == $id)' >/dev/null || {
      rc=$?
      [ "$rc" -eq 1 ] || return 2
      if ! printf '%s' "$inventory" | jq -e --arg collection "$collection" \
        '.[$collection] | type == "array"' >/dev/null; then
        return 2
      fi
      return 1
    }
}

remove_fallback() {
  local kind=$1 id=$2 rc
  require_id "$kind" "$id" || return 1
  if id_present "$kind" "$id"; then
    case "$kind" in
      machine)
        # Stop is best effort; remove is the operation that confirms cleanup.
        "$VX" machine stop "$id" --force --wait >/dev/null 2>&1 || true
        if ! "$VX" machine remove "$id" >/dev/null 2>&1; then
          echo "cleanup: machine remove $id failed" >&2
          return 1
        fi
        ;;
      port)
        if ! "$VX" port release "$id" >/dev/null 2>&1; then
          echo "cleanup: port release $id failed" >&2
          return 1
        fi
        ;;
      ssh-key)
        if ! "$VX" gateway revoke "${id%%|*}" "${id#*|}" >/dev/null 2>&1; then
          echo "cleanup: ssh-key revoke $id failed" >&2
          return 1
        fi
        ;;
      "secret store")
        if ! "$VX" secret store remove "$id" >/dev/null 2>&1; then
          echo "cleanup: secret store remove $id failed" >&2
          return 1
        fi
        ;;
      *)
        if ! "$VX" "$kind" remove "$id" >/dev/null 2>&1; then
          echo "cleanup: $kind remove $id failed" >&2
          return 1
        fi
        ;;
    esac
  else
    rc=$?
    [ "$rc" -eq 1 ] && return 0
    echo "cleanup: could not list $kind objects to check $id" >&2
    return 1
  fi
}

cleanup() {
  local original_rc=$1 failed=0 state="" state_ids="" resource_count="" pair kind id rest existing existing_pair
  local inventory count left stores_inventory credentials_inventory stores left_stores credentials left_credentials collection
  trap '' INT TERM HUP
  trap - EXIT
  set +e
  [ -z "$PROXY_PID" ] || kill "$PROXY_PID" 2>/dev/null
  # Tracked IDs remain fallback targets even when state cannot be read or a
  # successful import retired a temporary FORGET entry. Exact-presence checks
  # make IDs already removed by a successful import or destroy harmless.
  for pair in ${TRACKED_IDS[@]+"${TRACKED_IDS[@]}"}; do
    existing=0
    for existing_pair in ${FORGET[@]+"${FORGET[@]}"}; do
      [ "$existing_pair" = "$pair" ] && existing=1
    done
    [ "$existing" -eq 1 ] || FORGET+=("$pair")
  done
  # Save exact state IDs before destroy: a partial destroy may remove state
  # entries even when some remote objects remain.
  if [ -n "$SCENARIO_DIR" ] && [ -f "$SCENARIO_DIR/main.tf" ]; then
    if state=$(cd "$SCENARIO_DIR" && "$TF" state pull 2>/dev/null); then
      if ! state_ids=$(printf '%s' "$state" | jq -r '
        def kind: {"virtax_machine": "machine", "virtax_disk": "disk", "virtax_network": "network",
                   "virtax_point": "point", "virtax_host": "host", "virtax_public_port": "port",
                   "virtax_secret_store": "secret store",
                   "virtax_registry_credential": "registry-credential",
                   "virtax_ssh_key": "ssh-key",
                   "virtax_proven_change": "proven-change"};
        .resources[]? | select(.mode != "data") | .type as $t | .instances[]?
        | .attributes as $a
        | if $t == "virtax_ssh_key"
          then "ssh-key|\(($a.gateway_id // ""))|\(($a.id // ""))"
          else select(kind[$t] != null)
            | "\(kind[$t])|\(($a.id // ""))"
          end'); then
        echo "cleanup: could not parse Terraform state in $SCENARIO_DIR" >&2
        failed=1
      elif ! resource_count=$(printf '%s' "$state" | jq -r '[.resources[]? | select(.mode != "data")] | length'); then
        echo "cleanup: could not parse Terraform state in $SCENARIO_DIR" >&2
        failed=1
      else
        while IFS='|' read -r kind id rest; do
          [ -z "$kind" ] && [ -z "$id" ] && [ -z "$rest" ] && continue
          [ "$kind" != "ssh-key" ] || id="$id|$rest"
          # A proven_change holds no cluster object of its own (the proof
          # lives in its state); its destroy cleans its helpers, so nothing
          # to remove by id here.
          [ "$kind" != "proven-change" ] || continue
          require_id "$kind" "$id" || { failed=1; continue; }
          forget "$kind" "$id" || failed=1
        done <<< "$state_ids"
        if [ "$resource_count" != "0" ]; then
          if ! (cd "$SCENARIO_DIR" && "$TF" destroy -auto-approve -no-color); then
            echo "cleanup: terraform destroy failed in $SCENARIO_DIR; trying exact IDs" >&2
            failed=1
          fi
        fi
      fi
    else
      echo "cleanup: could not read Terraform state in $SCENARIO_DIR" >&2
      failed=1
    fi
  fi
  # Machines go first, then points, disks/networks/hosts, and finally stores.
  for pair in ${FORGET[@]+"${FORGET[@]}"}; do
    [ "${pair%%|*}" = "machine" ] || continue
    remove_fallback machine "${pair#machine|}" || failed=1
  done
  for pair in ${FORGET[@]+"${FORGET[@]}"}; do
    [ "${pair%%|*}" = "point" ] || continue
    remove_fallback point "${pair#point|}" || failed=1
  done
  for pair in ${FORGET[@]+"${FORGET[@]}"}; do
    kind=${pair%%|*}
    case "$kind" in machine|point|"secret store") continue ;; esac
    remove_fallback "$kind" "${pair#*|}" || failed=1
  done
  for pair in ${FORGET[@]+"${FORGET[@]}"}; do
    case "$pair" in
      "secret store|"*) remove_fallback "secret store" "${pair#secret store|}" || failed=1 ;;
    esac
  done
  if [ -n "$GATEWAY_ID" ]; then
    remove_fallback gateway "$GATEWAY_ID" || failed=1
  fi
  # A destroy failure is not recovered merely because fallback deletion later
  # succeeds: report it and preserve state even when the cluster looks clean.
  if [ "$FINAL_REPORTED" -eq 1 ]; then
    echo "== inventories (totals and acc-* checks are cluster-wide; exact-ID checks use this run's tracked IDs) =="
    declare -A INVENTORIES=()
    for kind in machine network disk port point host gateway; do
      if ! inventory=$("$VX" "$kind" list --json); then
        echo "cleanup: could not list $kind objects for final verification" >&2
        failed=1
        continue
      fi
      INVENTORIES["$kind"]=$inventory
      if ! count=$(printf '%s' "$inventory" | jq -er ".${kind}s | if type == \"array\" then length else error end") ||
        ! left=$(printf '%s' "$inventory" | jq -er "[.${kind}s[] | select((.name // \"\") | startswith(\"acc-\"))] | length"); then
        echo "cleanup: could not parse the $kind inventory" >&2
        failed=1
        continue
      fi
      echo "$kind=$count"
      if [ "$left" != "0" ]; then
        echo "leftover acc-* $kind objects remain (possibly from an earlier run)" >&2
        failed=1
      fi
      # Anything the cluster holds now that the baseline did not is this
      # run's leftover, whatever its name.
      if ! extra=$(printf '%s' "$inventory" | jq -er --argjson base "${BASELINE[$kind]}" \
        "[.${kind}s[] | select((.id // \"\") as \$id | ([\$base.${kind}s[] | .id] | index(\$id) | not))] | length"); then
        echo "cleanup: could not compare the $kind inventory against the baseline" >&2
        failed=1
      elif [ "$extra" != "0" ]; then
        printf '%s' "$inventory" | jq -r --argjson base "${BASELINE[$kind]}" \
          "[.${kind}s[] | select((.id // \"\") as \$id | ([\$base.${kind}s[] | .id] | index(\$id) | not)) | (.name // .id)]" \
          | while IFS= read -r obj; do echo "leftover $kind object from this run: $obj" >&2; done
        failed=1
      fi
    done
    if ! stores_inventory=$("$VX" secret store list --json); then
      echo "cleanup: could not list secret stores for final verification" >&2
      failed=1
      stores_inventory='{"stores":[]}'
    fi
    if ! credentials_inventory=$("$VX" registry-credential list --json); then
      echo "cleanup: could not list registry credentials for final verification" >&2
      failed=1
      credentials_inventory='{"credentials":[]}'
    fi
    if ! stores=$(printf '%s' "$stores_inventory" | jq -er '.stores | if type == "array" then length else error end') ||
      ! left_stores=$(printf '%s' "$stores_inventory" | jq -er '[.stores[] | select((.name // "") | startswith("acc-"))] | length') ||
      ! credentials=$(printf '%s' "$credentials_inventory" | jq -er '.credentials | if type == "array" then length else error end') ||
      ! left_credentials=$(printf '%s' "$credentials_inventory" | jq -er '[.credentials[] | select((.name // "") | startswith("acc-"))] | length'); then
      echo "cleanup: could not parse the secret store or registry credential inventory" >&2
      failed=1
    else
      echo "secret_store=$stores registry_credential=$credentials"
      if [ "$left_stores" != "0" ] || [ "$left_credentials" != "0" ]; then
        echo "leftover acc-* secret stores or credentials remain (possibly from an earlier run)" >&2
        failed=1
      fi
      # kind holds a space ("secret store"), so split on the last colon:
      # kind:body:collection read backwards keeps the JSON body intact.
      for pair in "secret store:$stores_inventory:stores" "registry-credential:$credentials_inventory:credentials"; do
        collection=${pair##*:}; rest=${pair%:*}; body=${rest#*:}; kind=${rest%%:*}
        if ! extra=$(printf '%s' "$body" | jq -er --argjson base "${BASELINE[$kind]}" \
          "[.${collection}[] | select((.id // \"\") as \$id | ([\$base.${collection}[] | .id] | index(\$id) | not))] | length"); then
          echo "cleanup: could not compare the $kind inventory against the baseline" >&2
          failed=1
        elif [ "$extra" != "0" ]; then
          printf '%s' "$body" | jq -r --argjson base "${BASELINE[$kind]}" \
            "[.${collection}[] | select((.id // \"\") as \$id | ([\$base.${collection}[] | .id] | index(\$id) | not)) | (.name // .id)]" \
            | while IFS= read -r obj; do echo "leftover $kind object from this run: $obj" >&2; done
          failed=1
        fi
      done
    fi
    for pair in ${TRACKED_IDS[@]+"${TRACKED_IDS[@]}"}; do
      kind=${pair%%|*}
      id=${pair#*|}
      if ! require_id "$kind" "$id"; then
        failed=1
        continue
      fi
      case "$kind" in
        "registry-credential") inventory=$credentials_inventory; collection=credentials ;;
        "secret store") inventory=$stores_inventory; collection=stores ;;
        ssh-key)
          inventory=${INVENTORIES[gateway]:-}
          if [ -z "$inventory" ] || ! left=$(printf '%s' "$inventory" | jq -er --arg gateway "${id%%|*}" --arg key "${id#*|}" '
            if (.gateways | type) != "array" then error else
              [.gateways[] | select(.id == $gateway)] as $matches
              | if ($matches | length) == 0 then 0
                elif ($matches | length) == 1 and (($matches[0].keys // null) == null) then 0
                elif ($matches | length) == 1 and ($matches[0].keys | type) == "array"
                then [$matches[0].keys[] | select(.id == $key)] | length
                else error end
            end'); then
            echo "could not verify tracked ssh-key $id" >&2
            failed=1
            continue
          elif [ "$left" != "0" ]; then
            echo "saved ssh-key $id is still present after cleanup" >&2
            failed=1
          fi
          continue
          ;;
        *) inventory=${INVENTORIES["$kind"]:-}; collection="${kind}s" ;;
      esac
      if [ -z "$inventory" ] || ! left=$(printf '%s' "$inventory" | jq -er --arg id "$id" --arg collection "$collection" 'if (.[$collection] | type) == "array" then [.[$collection][] | select(.id == $id)] | length else error end'); then
        echo "could not verify tracked $kind $id" >&2
        failed=1
      elif [ "$left" != "0" ]; then
        echo "saved $kind $id is still present after cleanup" >&2
        failed=1
      fi
    done
  fi
  if [ "$failed" -ne 0 ] || [ "$original_rc" -ne 0 ]; then
    echo "cleanup: incomplete or after a failed scenario; preserved $TMP for inspection" >&2
    [ "$original_rc" -ne 0 ] || original_rc=1
    return "$original_rc"
  fi
  if ! rm -rf -- "$TMP"; then
    echo "cleanup: could not remove $TMP" >&2
    return 1
  fi
  if [ "$FINAL_REPORTED" -eq 1 ]; then
    if [ "$TLS_SKIPPED" -eq 1 ]; then
      echo "ACCEPTANCE-OK-TLS-SKIPPED: https://host:port was not exercised"
    else
      echo "ACCEPTANCE-OK"
    fi
  fi
  return 0
}
# shellcheck disable=SC2154  # cleanup_rc is assigned and read in this trap
trap 'rc=$?; cleanup_rc=0; cleanup "$rc" || cleanup_rc=$?; if [ "$rc" -eq 0 ]; then rc=$cleanup_rc; fi; exit "$rc"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

# Baseline inventories: what the cluster held before this run. The final
# sweep compares each collection against this baseline, so leftovers of ANY
# name from this run are caught — an acc-* check alone would miss a leftover
# whose name does not follow the prefix. A collection that cannot be read
# fails the run here rather than leaving the sweep blind.
declare -A BASELINE=()
for kind in machine network disk port point host gateway "secret store" registry-credential; do
  # "secret store" is two words to vx (secret store list): a plain
  # "$kind" list would ask for the list of a collection literally named
  # "secret store" and fail the run here.
  case "$kind" in
    "secret store") list_cmd=("$VX" secret store list) ;;
    *)              list_cmd=("$VX" "$kind" list) ;;
  esac
  if ! baseline=$("${list_cmd[@]}" --json 2>/dev/null) ||
     ! printf '%s' "$baseline" | jq -e "if type == \"object\" then . else error end" >/dev/null; then
    echo "could not read the $kind baseline inventory; refusing to run without it" >&2
    exit 1
  fi
  BASELINE[$kind]=$baseline
done

RANGE=$("$VX" range list --json | jq -r '[.ranges[] | select(.use == "ports")][0].name')
[ -n "$RANGE" ] && [ "$RANGE" != "null" ]

# state_id reads a non-empty resource id out of terraform state.
state_id() {
  local id
  id=$("$TF" state show "$1" | awk '/^[[:space:]]+id /{print $3}' | tr -d '"') || return 1
  require_id "$1" "$id" || return 1
  printf '%s\n' "$id"
}

state_field() {
  "$TF" state show "$1" | awk -v key="$2" '$1 == key {print $3}' | tr -d '"'
}

phase_of() {
  require_id machine "$1" || return 1
  "$VX" machine get "$1" --json | jq -er '.phase | select(. != null and . != "")'
}

# policy_of prints a machine's net0 egress policy as the cluster reports it:
# the rules as "action to" pairs, or true/false when there are none.
policy_of() {
  require_id machine "$1" || return 1
  "$VX" machine get "$1" --json | jq -r '
    [.shape.devices[] | select(.kind == "net") | .egress][0]
    | if type == "array" then (map(.action + " " + .to) | join(", ")) else tostring end'
}

# plan_clean fails unless the plan is empty.
plan_clean() {
  "$TF" plan -detailed-exitcode -no-color >/dev/null
}

# count_pc_machines prints how many proven-change helper machines (the
# acc-*-pc-* forks) exist cluster-wide. The scenario's target itself is an
# acc- machine on purpose; only the -pc-* helpers are leftovers here. The
# final inventory check does the acc- sweep for the whole suite.
count_pc_machines() {
  "$VX" machine list --json | jq -r '[.machines[] | select((.name // "") | test("-pc-[abc]$"))] | length'
}

# validate_error ADDRESS SUMMARY [DETAIL] requires a diagnostic on that resource.
validate_error() {
  jq -e --arg address "$1" --arg summary "$2" --arg detail "${3:-}" '
    [.diagnostics[]? | select(.severity == "error" and .address == $address
      and .summary == $summary and ($detail == "" or (.detail | contains($detail))))]
    | length == 1' validate.json >/dev/null || {
    echo "missing diagnostic on $1: $2 ${3:-}" >&2
    jq '.diagnostics' validate.json >&2
    return 1
  }
}

# plan_diffs fails unless the plan has changes, and leaves it in plan.txt.
plan_diffs() {
  local rc=0
  "$TF" plan -detailed-exitcode -no-color >plan.txt 2>&1 || rc=$?
  [ "$rc" -eq 2 ] || { echo "expected a plan diff, got exit $rc" >&2; cat plan.txt >&2; return 1; }
}

# scenario starts a fresh root module in its own directory.
scenario() {
  mkdir -p "$TMP/$1"
  cd "$TMP/$1"
  SCENARIO_DIR="$TMP/$1"
  FORGET=()
}
track_id() {
  require_id "$1" "$2" || return 1
  TRACKED_IDS+=("$1|$2")
}

# assert_gone checks the exact remote ID, rather than inferring deletion from
# a changed Terraform state ID. It also fails if the inventory cannot be read.
assert_gone() {
  local rc=0
  require_id "$1" "$2" || return 1
  id_present "$1" "$2" && {
    echo "replaced $1 $2 is still present" >&2
    return 1
  } || rc=$?
  [ "$rc" -eq 1 ] || {
    echo "could not verify that replaced $1 $2 is gone" >&2
    return 1
  }
}

echo "== demo stack =="
scenario demo
cp "$DEMO/main.tf" main.tf
"$TF" apply -auto-approve -no-color
PHASE=$("$TF" output -raw machine_phase)
ID=$("$TF" output -raw machine_id)
require_id machine "$ID"
echo "machine_id=$ID phase=$PHASE"
[ "$PHASE" = "running" ]
"$VX" machine get "$ID" | sed -n '1,12p'
"$VX" machine exec "$ID" -- uname -a
plan_clean
# The imports below take these out of state first; their IDs are what the trap
# would need if an import failed. Save the exact IDs before state rm and reuse
# them for the import — never pick an object by its position in a list, which
# on a non-empty cluster could be someone else's object.
forget machine "$ID"
DISK=$(state_id virtax_disk.nginx)
NET=$(state_id virtax_network.demo)
track_id machine "$ID"
track_id disk "$DISK"
track_id network "$NET"
forget disk "$DISK"
forget network "$NET"
"$TF" state rm virtax_machine.web virtax_disk.nginx virtax_network.demo >/dev/null
"$TF" import -no-color virtax_network.demo "$NET" >/dev/null
forgot network "$NET"
"$TF" import -no-color virtax_disk.nginx "$DISK" >/dev/null
forgot disk "$DISK"
"$TF" import -no-color virtax_machine.web "$ID" >/dev/null
# The imported disk has null image plus a configured image, so it and its
# dependent machine require replacement. The network has no such source and
# keeps its ID. Keep every old exact ID until replacement is confirmed.
forget machine "$ID"
forget disk "$DISK"
forget network "$NET"
plan_diffs
grep -qE 'must be replaced|forces replacement' plan.txt
"$TF" apply -auto-approve -no-color >/dev/null
NEW_ID=$(state_id virtax_machine.web)
NEW_DISK=$(state_id virtax_disk.nginx)
NEW_NET=$(state_id virtax_network.demo)
[ "$NEW_ID" != "$ID" ]
[ "$NEW_DISK" != "$DISK" ]
[ "$NEW_NET" = "$NET" ]
assert_gone machine "$ID"
assert_gone disk "$DISK"
forgot machine "$ID"
forgot disk "$DISK"
forgot network "$NET"
ID=$NEW_ID
DISK=$NEW_DISK
track_id machine "$ID"
track_id disk "$DISK"
plan_clean
# Data-source lookups go through the retried GetNetwork, ListNetworks and
# ListMachines paths.
cat > lookup.tf <<EOF
data "virtax_network" "by_id" { id = "$NET" }
data "virtax_network" "by_name" { name = "demo" }
data "virtax_machine" "by_name" { name = "web" }
output "looked_up" {
  value = "\${data.virtax_network.by_id.id}/\${data.virtax_network.by_name.id}/\${data.virtax_machine.by_name.id}"
}
EOF
"$TF" apply -auto-approve -no-color >/dev/null
[ "$("$TF" output -raw looked_up)" = "$NET/$NET/$ID" ]
rm lookup.tf
"$TF" destroy -auto-approve -no-color

echo "== running=false finishes stopped, start/stop applies (initial boot is not prevented) =="
scenario stopped
cat > main.tf <<'EOF'
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_disk" "boot" {
  name  = "acc-stop-boot"
  image = "docker.io/library/nginx:1.29"
}
resource "virtax_machine" "m" {
  name     = "acc-stopped"
  disk_id  = virtax_disk.boot.id
  max_cpus = 4
  running  = false
}
EOF
"$TF" apply -auto-approve -no-color >/dev/null
ID=$(state_id virtax_machine.m)
[ "$(phase_of "$ID")" = "stopped" ]
plan_clean
sed -i 's/running  *= false/running = true/' main.tf
"$TF" apply -auto-approve -no-color >/dev/null
[ "$(phase_of "$ID")" = "running" ]
plan_clean
sed -i 's/running *= true/running = false/' main.tf
"$TF" apply -auto-approve -no-color >/dev/null
[ "$(phase_of "$ID")" = "stopped" ]
plan_clean
# A resize on a stopped machine brings it up, resizes, and stops it again,
# instead of failing "cannot do this in the phase it is in".
sed -i 's/running *= false/running = false\n  cpus     = 2/' main.tf
"$TF" apply -auto-approve -no-color >/dev/null
[ "$(phase_of "$ID")" = "stopped" ]
[ "$("$VX" machine get "$ID" --json | jq -r '.shape.cpus')" = "2" ]
plan_clean
"$TF" destroy -auto-approve -no-color >/dev/null

echo "== one-shot command with an environment does not hang create =="
scenario oneshot
cat > main.tf <<'EOF'
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_secret_store" "s" {
  name    = "acc-oneshot-store"
  secrets = { hello = "world" }
}
resource "virtax_disk" "boot" {
  name  = "acc-oneshot-boot"
  image = "docker.io/library/nginx:1.29"
}
resource "virtax_machine" "m" {
  name       = "acc-oneshot"
  disk_id    = virtax_disk.boot.id
  command    = ["/bin/sh", "-c", "exit 0"]
  env_secret = { SECRET = "${virtax_secret_store.s.id}/hello" }
  running    = false
}
EOF
# Before the fix the create waited for a running phase the one-shot command
# had already left, so it ran out the whole wait timeout.
STARTED=$SECONDS
"$TF" apply -auto-approve -no-color >/dev/null
TOOK=$((SECONDS - STARTED))
[ "$TOOK" -lt 120 ] || { echo "create with a one-shot command took ${TOOK}s" >&2; exit 1; }
ID=$(state_id virtax_machine.m)
[ "$(phase_of "$ID")" = "stopped" ]
plan_clean
"$TF" destroy -auto-approve -no-color >/dev/null
echo "create took ${TOOK}s"

echo "== inside stack, secret file owner, import and drift =="
scenario inside
cat > main.tf <<'EOF'
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_secret_store" "s" {
  name    = "acc-inside-store"
  secrets = { hello = "world" }
}
resource "virtax_disk" "boot" {
  name  = "acc-inside-boot"
  image = "docker.io/library/nginx:1.29"
}
resource "virtax_network" "n" { name = "acc-inside-net" }
resource "virtax_machine" "m" {
  name       = "acc-inside"
  disk_id    = virtax_disk.boot.id
  network_id = virtax_network.n.id
  command    = ["/bin/sh", "-c", "exec nginx -g 'daemon off;'"]
  env        = { FOO = "bar" }
  env_secret = { SECRET = "${virtax_secret_store.s.id}/hello" }
  env_from   = [virtax_secret_store.s.id]
  secret_files = [{
    path   = "/run/secrets/hello"
    secret = "${virtax_secret_store.s.id}/hello"
    mode   = "0400"
    user   = "1000"
  }]
}
EOF
"$TF" apply -auto-approve -no-color >/dev/null
ID=$(state_id virtax_machine.m)
[ "$(phase_of "$ID")" = "running" ]
# The configured owner and mode reach the file inside the machine.
[ "$("$VX" machine exec "$ID" -- stat -c '%u %a' /run/secrets/hello)" = "1000 400" ]
"$TF" state show virtax_machine.m | grep 'user   = "1000"' >/dev/null
plan_clean
# Import reads the whole inside configuration back: an empty plan.
forget machine "$ID"
"$TF" state rm virtax_machine.m >/dev/null
"$TF" import -no-color virtax_machine.m "$ID" >/dev/null
forgot machine "$ID"
plan_clean
# A public port detached out of band is not masked: the plan re-points it.
cat > port.tf <<EOF
resource "virtax_public_port" "p" {
  range       = "$RANGE"
  machine_id  = "$ID"
  target_port = 80
}
EOF
"$TF" apply -auto-approve -no-color >/dev/null
PORT=$(state_id virtax_public_port.p)
track_id port "$PORT"
"$VX" port route "$PORT" >/dev/null
[ "$("$VX" port get "$PORT" --json | jq -r '.to')" = "null" ]
plan_diffs
"$TF" apply -auto-approve -no-color >/dev/null
plan_clean
# An environment changed out of band shows as drift.
"$VX" machine env "$ID" --env FOO=changed >/dev/null
plan_diffs
"$TF" destroy -auto-approve -no-color >/dev/null

echo "== public_port targetless and detached =="
scenario port
cat > main.tf <<EOF
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_disk" "boot" {
  name  = "acc-port-boot"
  image = "docker.io/library/nginx:1.29"
}
resource "virtax_network" "n" { name = "acc-port-net" }
resource "virtax_machine" "m" {
  name       = "acc-port"
  disk_id    = virtax_disk.boot.id
  network_id = virtax_network.n.id
}
resource "virtax_public_port" "p" {
  range      = "$RANGE"
  machine_id = ""
  from       = []
}
EOF
"$TF" apply -auto-approve -no-color >/dev/null
PORT=$(state_id virtax_public_port.p)
track_id port "$PORT"
ID=$(state_id virtax_machine.m)
[ "$("$VX" port get "$PORT" --json | jq -r '.to')" = "null" ]
"$TF" show -json | jq -e '.values.root_module.resources[] | select(.type == "virtax_public_port") | .values.machine_id == "" and .values.from == []' >/dev/null
plan_clean
# Point it at the machine, then clear machine_id again: both shapes apply and
# leave a clean plan (an unchecked port once failed the second apply with "inconsistent result").
cat > main.tf <<EOF
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_disk" "boot" {
  name  = "acc-port-boot"
  image = "docker.io/library/nginx:1.29"
}
resource "virtax_network" "n" { name = "acc-port-net" }
resource "virtax_machine" "m" {
  name       = "acc-port"
  disk_id    = virtax_disk.boot.id
  network_id = virtax_network.n.id
}
resource "virtax_public_port" "p" {
  range       = "$RANGE"
  machine_id  = "$ID"
  target_port = 80
}
EOF
"$TF" apply -auto-approve -no-color >/dev/null
[ "$("$VX" port get "$PORT" --json | jq -r '.to')" != "null" ]
plan_clean
cat > main.tf <<EOF
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_disk" "boot" {
  name  = "acc-port-boot"
  image = "docker.io/library/nginx:1.29"
}
resource "virtax_network" "n" { name = "acc-port-net" }
resource "virtax_machine" "m" {
  name       = "acc-port"
  disk_id    = virtax_disk.boot.id
  network_id = virtax_network.n.id
}
resource "virtax_public_port" "p" {
  range      = "$RANGE"
  machine_id = ""
  from       = []
}
EOF
"$TF" apply -auto-approve -no-color >/dev/null
[ "$("$VX" port get "$PORT" --json | jq -r '.to')" = "null" ]
plan_clean
# The detached port survives the state rm + import cycle too: the import
# reads a port that was attached and detached since — its state carries the
# targetless shape (machine_id null, net and target_port seeded from the
# schema defaults) while the configuration names the explicit empty
# machine_id and from. One in-place update writes those empties to state;
# the plan must not replace the port for them (the same acceptance the
# explicit-empties imports make), and the plan is clean after the write.
forget port "$PORT"
"$TF" state rm virtax_public_port.p >/dev/null
"$TF" import -no-color virtax_public_port.p "$PORT" >/dev/null
forgot port "$PORT"
if ! "$TF" plan -no-color >detached-import-plan.txt 2>&1; then
  cat detached-import-plan.txt >&2
  exit 1
fi
if grep -qE 'must be replaced|forces replacement' detached-import-plan.txt; then
  echo "importing the detached port plans a replacement:" >&2
  cat detached-import-plan.txt >&2
  exit 1
fi
"$TF" apply -auto-approve -no-color >/dev/null
plan_clean
"$TF" destroy -auto-approve -no-color >/dev/null

echo "== targetless port import keeps the schema defaults =="
scenario port-import
cat > main.tf <<EOF
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_public_port" "p" {
  range = "$RANGE"
}
EOF
"$TF" apply -auto-approve -no-color >/dev/null
PORT=$(state_id virtax_public_port.p)
track_id port "$PORT"
plan_clean
# An import has only the ID in state, so the port's net/target_port come from
# the schema defaults instead of planning a one-time diff.
forget port "$PORT"
"$TF" state rm virtax_public_port.p >/dev/null
"$TF" import -no-color virtax_public_port.p "$PORT" >/dev/null
forgot port "$PORT"
plan_clean
"$TF" destroy -auto-approve -no-color >/dev/null

echo "== explicitly empty inside collections =="
scenario empty-inside
cat > main.tf <<'EOF'
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_disk" "boot" {
  name  = "acc-empty-inside-boot"
  image = "docker.io/library/nginx:1.29"
}
resource "virtax_machine" "m" {
  name         = "acc-empty-inside"
  disk_id      = virtax_disk.boot.id
  command      = []
  args         = []
  env          = {}
  env_secret   = {}
  env_from     = []
  secret_files = []
}
EOF
"$TF" apply -auto-approve -no-color >/dev/null
ID=$(state_id virtax_machine.m)
[ "$(phase_of "$ID")" = "running" ]
"$TF" show -json | jq -e '.values.root_module.resources[] | select(.type == "virtax_machine") | .values | (.command == [] and .args == [] and .env == {} and .env_secret == {} and .env_from == [] and .secret_files == [])' >/dev/null
plan_clean
# Importing a machine configured with the explicit empties must
# not plan a replacement. Terraform will not let a provider null a configured
# value, so the import plans one in-place update that writes the empties to
# state, and the plan is clean after it.
forget machine "$ID"
"$TF" state rm virtax_machine.m >/dev/null
"$TF" import -no-color virtax_machine.m "$ID" >/dev/null
forgot machine "$ID"
if ! "$TF" plan -no-color >empty-import-plan.txt 2>&1; then
  cat empty-import-plan.txt >&2
  exit 1
fi
if grep -qE 'must be replaced|forces replacement' empty-import-plan.txt; then
  echo "importing the explicit empties plans a replacement:" >&2
  cat empty-import-plan.txt >&2
  exit 1
fi
"$TF" apply -auto-approve -no-color >/dev/null
plan_clean
"$TF" show -json | jq -e '.values.root_module.resources[] | select(.type == "virtax_machine") | .values | (.command == [] and .args == [] and .env == {} and .env_secret == {} and .env_from == [] and .secret_files == [])' >/dev/null
"$TF" destroy -auto-approve -no-color >/dev/null

echo "== labels and tags clear =="
scenario clear
cat > main.tf <<'EOF'
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_network" "n" {
  name   = "acc-clear"
  labels = { a = "b" }
  tags   = ["x"]
}
EOF
"$TF" apply -auto-approve -no-color >/dev/null
NET=$(state_id virtax_network.n)
[ "$("$VX" network get "$NET" --json | jq -r '.labels.a')" = "b" ]
# A clear out of band is drift, not an empty value to adopt silently.
"$VX" network update "$NET" --no-labels --no-tags >/dev/null
plan_diffs
grep -q 'labels' plan.txt
"$TF" apply -auto-approve -no-color >/dev/null
[ "$("$VX" network get "$NET" --json | jq -r '.labels.a')" = "b" ]
plan_clean
cat > main.tf <<'EOF'
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_network" "n" {
  name   = "acc-clear"
  labels = {}
  tags   = []
}
EOF
"$TF" apply -auto-approve -no-color >/dev/null
[ "$("$VX" network get "$NET" --json | jq -c '.labels')" = "{}" ]
[ "$("$VX" network get "$NET" --json | jq -c '.tags')" = "[]" ]
plan_clean
"$TF" destroy -auto-approve -no-color >/dev/null

echo "== egress false and true =="
scenario egress
cat > main.tf <<'EOF'
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_network" "n" { name = "acc-egress-net" }
resource "virtax_disk" "boot" {
  name  = "acc-egress-boot"
  image = "docker.io/library/nginx:1.29"
}
resource "virtax_machine" "m" {
  name       = "acc-egress"
  disk_id    = virtax_disk.boot.id
  network_id = virtax_network.n.id
  egress_all = false
}
EOF
"$TF" apply -auto-approve -no-color >/dev/null
ID=$(state_id virtax_machine.m)
[ "$("$VX" machine get "$ID" --json | jq -r '.shape.devices[] | select(.kind == "net") | .egress')" = "false" ]
plan_clean
sed -i 's/egress_all = false/egress_all = true/' main.tf
"$TF" apply -auto-approve -no-color >/dev/null
[ "$("$VX" machine get "$ID" --json | jq -r '.shape.devices[] | select(.kind == "net") | .egress')" = "true" ]
plan_clean
"$TF" destroy -auto-approve -no-color >/dev/null

echo "== ssh_key users force replacement =="
scenario sshkey
GATEWAY_ID=$("$VX" gateway create "$RANGE" --name acc-gw --json | jq -er '.id | select(. != null and . != "")')
require_id gateway "$GATEWAY_ID"
ssh-keygen -t ed25519 -N '' -f "$TMP/acc-key" -C acceptance >/dev/null 2>&1
cat > main.tf <<EOF
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_ssh_key" "k" {
  gateway_id = "$GATEWAY_ID"
  public_key = "$(cat "$TMP/acc-key.pub")"
  users      = ["ubuntu"]
  name       = "acc-key"
}
EOF
"$TF" apply -auto-approve -no-color >/dev/null
[ "$("$VX" gateway get "$GATEWAY_ID" --json | jq -r '.keys[0].users[0]')" = "ubuntu" ]
# Create must not adopt a key already held by the gateway: a replacement
# could otherwise share its predecessor's ID and revoke it on destroy.
KID=$(state_id virtax_ssh_key.k)
track_id ssh-key "$GATEWAY_ID|$KID"
"$TF" state rm virtax_ssh_key.k >/dev/null
if "$TF" apply -auto-approve -no-color >duplicate-apply.txt 2>&1; then
  echo "create adopted an already-authorized SSH key" >&2
  exit 1
fi
grep -q 'Refusing to adopt it during create' duplicate-apply.txt
"$TF" import -no-color virtax_ssh_key.k "$GATEWAY_ID|$KID" >/dev/null
plan_clean
[ "$("$VX" gateway get "$GATEWAY_ID" --json | jq -r '.keys | length')" = "1" ]
sed -i 's/users      = \["ubuntu"\]/users      = ["root"]/' main.tf
plan_diffs
grep -q 'forces replacement' plan.txt
"$TF" apply -auto-approve -no-color >/dev/null
NEW_KID=$(state_id virtax_ssh_key.k)
[ "$NEW_KID" != "$KID" ]
assert_gone ssh-key "$GATEWAY_ID|$KID"
track_id ssh-key "$GATEWAY_ID|$NEW_KID"
plan_clean
[ "$("$VX" gateway get "$GATEWAY_ID" --json | jq -r '.keys[0].users[0]')" = "root" ]
"$TF" destroy -auto-approve -no-color >/dev/null
"$VX" gateway remove "$GATEWAY_ID" >/dev/null
GATEWAY_ID=""

echo "== empty values on other attributes =="
scenario empty-values
GATEWAY_ID=$("$VX" gateway create "$RANGE" --name acc-empty-gw --json | jq -er '.id | select(. != null and . != "")')
require_id gateway "$GATEWAY_ID"
ssh-keygen -t ed25519 -N '' -f "$TMP/acc-empty-key" -C acceptance >/dev/null 2>&1
cat > main.tf <<EOF
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_secret_store" "s" {
  name    = "acc-empty-store"
  secrets = { hello = "world" }
}
resource "virtax_ssh_key" "k" {
  gateway_id = "$GATEWAY_ID"
  public_key = "$(cat "$TMP/acc-empty-key.pub")"
  users      = []
  name       = ""
}
resource "virtax_registry_credential" "r" {
  registry     = "ghcr.io"
  username     = "ci"
  secret_store = virtax_secret_store.s.id
  secret_name  = "hello"
}
resource "virtax_disk" "boot" {
  name  = "acc-empty-boot"
  image = "docker.io/library/nginx:1.29"
}
resource "virtax_machine" "m" {
  name       = "acc-empty-net"
  disk_id    = virtax_disk.boot.id
  network_id = ""
}
EOF
"$TF" apply -auto-approve -no-color >/dev/null
REGISTRY_CREDENTIAL=$(state_id virtax_registry_credential.r)
track_id registry-credential "$REGISTRY_CREDENTIAL"
"$TF" show -json | jq -e '.values.root_module.resources[] | select(.type == "virtax_ssh_key") | .values | (.users == [] and .name == "")' >/dev/null
"$TF" show -json | jq -e '.values.root_module.resources[] | select(.type == "virtax_machine") | .values.network_id == ""' >/dev/null
plan_clean
# The cluster refuses an empty registry username (it reads one as a missing
# field), so the provider rejects it at plan time instead of silently keeping
# the old one and planning a permanent diff.
sed -i 's/username     = "ci"/username     = ""/' main.tf
if "$TF" validate -no-color >username.txt 2>&1; then
  echo "validate accepted an empty registry username" >&2
  exit 1
fi
grep -q 'must not be empty' username.txt
sed -i 's/username     = ""/username     = "ci"/' main.tf
plan_clean
"$TF" destroy -auto-approve -no-color >/dev/null
"$VX" gateway remove "$GATEWAY_ID" >/dev/null
GATEWAY_ID=""

echo "== empty address, egress ports and secret-file user =="
scenario empty-edges
cat > main.tf <<EOF
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_secret_store" "s" {
  name    = "acc-empty-edges-store"
  secrets = { hello = "world" }
}
resource "virtax_disk" "boot" {
  name  = "acc-empty-edges-boot"
  image = "docker.io/library/nginx:1.29"
}
resource "virtax_network" "n" { name = "acc-empty-edges-net" }
resource "virtax_machine" "m" {
  name         = "acc-empty-edges"
  disk_id      = virtax_disk.boot.id
  network_id   = virtax_network.n.id
  egress_rules = [{ action = "allow", to = "0.0.0.0/0", protocol = "icmp", ports = [] }]
  secret_files = [{
    path   = "/run/secrets/hello"
    secret = "\${virtax_secret_store.s.id}/hello"
    mode   = "0400"
    user   = ""
  }]
}
resource "virtax_public_port" "p" {
  range = "$RANGE"
}
EOF
"$TF" apply -auto-approve -no-color >/dev/null
PORT=$(state_id virtax_public_port.p)
track_id port "$PORT"
"$TF" show -json | jq -e '.values.root_module.resources[] | select(.type == "virtax_machine") | .values | (.egress_rules[0].ports == [] and .secret_files[0].user == "")' >/dev/null
"$TF" show -json | jq -e '.values.root_module.resources[] | select(.type == "virtax_public_port") | (.values.address != null and .values.address != "")' >/dev/null
plan_clean
# Empty and omitted both mean "the cluster picks one", but the API always
# reports the address it picked, so an empty address is rejected at plan time.
cat > address.tf <<EOF
resource "virtax_public_port" "empty" {
  range   = "$RANGE"
  address = ""
}
EOF
if "$TF" validate -no-color >address.txt 2>&1; then
  echo "validate accepted an empty address" >&2
  exit 1
fi
grep -q 'omit address' address.txt
rm address.tf
plan_clean
"$TF" destroy -auto-approve -no-color >/dev/null

echo "== empty egress_rules is rejected at plan time =="
scenario empty-egress
cat > main.tf <<'EOF'
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_machine" "m" {
  name         = "acc-empty-egress"
  disk_id      = "dsk_x"
  network_id   = "net_x"
  egress_rules = []
}
EOF
"$TF" init -no-color >/dev/null 2>&1 || true
if "$TF" validate -no-color >empty-egress.txt 2>&1; then
  echo "validate accepted egress_rules = []" >&2
  exit 1
fi
grep -q 'Omit egress_rules' empty-egress.txt
# The omission is the supported shape: no rules, with egress_all deciding.
cat > main.tf <<'EOF'
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_machine" "m" {
  name       = "acc-empty-egress"
  disk_id    = "dsk_x"
  network_id = "net_x"
  egress_all = false
}
EOF
"$TF" validate -no-color >/dev/null

echo "== non-OCI creates reject command and args before any RPC =="
scenario non-oci-create
# Command and args are rejected for every non-OCI create. Environment settings
# are allowed on OCI forks but rejected on EFI creates and EFI forks.
for attribute in command args; do
  for source in 'kind = "efi"' 'point_id = "pnt_x"'; do
    cat > main.tf <<EOF
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_machine" "m" {
  name    = "acc-non-oci-create"
  disk_id = "dsk_x"
  $source
  $attribute = ["/bin/sh"]
}
EOF
    "$TF" init -no-color >/dev/null 2>&1 || true
    before_machines=$("$VX" machine list --json | jq -c '[.machines[].id] | sort')
    if "$TF" apply -auto-approve -no-color >apply.txt 2>&1; then
      echo "non-OCI create accepted $attribute" >&2
      exit 1
    fi
    grep -q 'Unsupported on a non-OCI create' apply.txt
    grep -q "$attribute cannot be sent in an EFI or point-fork create request" apply.txt
    after_machines=$("$VX" machine list --json | jq -c '[.machines[].id] | sort')
    [ "$after_machines" = "$before_machines" ] || {
      echo "non-OCI $attribute create changed the cluster machine inventory" >&2
      exit 1
    }
  done
done

echo "== unknown env and egress values plan as known after apply =="
scenario unknown-env-egress
# An env value, an env_secret reference, an env_from store, a secret file and
# an egress rule that is still unknown at plan (a conditional on a disk this
# same apply creates, the inside-unknown pattern) plan as known after apply:
# the attribute shows in the plan and Terraform itself does not fail. A value
# still unresolved at RPC time is refused by the provider guard, which the
# unit tests cover; var.unset cannot test any of this, because Terraform
# refuses it before the provider runs.
for fragment in 'env = { FOO = virtax_disk.later.id == "never" ? "a" : "b" }' \
  'env_secret = { FOO = virtax_disk.later.id == "never" ? "sto_x/a" : "sto_x/b" }' \
  'env_from = [virtax_disk.later.id == "never" ? "sto_x" : "sto_y"]' \
  'secret_files = [{ path = "/run/s", secret = virtax_disk.later.id == "never" ? "sto_x/a" : "sto_x/b" }]'; do
  cat > main.tf <<EOF
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_disk" "later" {
  name       = "acc-unknown-env-later"
  size_bytes = 1073741824
}
resource "virtax_machine" "m" {
  name    = "acc-unknown-env"
  disk_id = "dsk_x"
  $fragment
}
EOF
  "$TF" plan -no-color >plan.txt 2>&1 || {
    echo "an unknown environment value failed plan instead of planning known after apply: $fragment" >&2
    cat plan.txt >&2
    exit 1
  }
  if grep -q 'No value for required variable' plan.txt; then
    echo "plan failed in Terraform, not the provider: $fragment" >&2
    exit 1
  fi
  grep -qE 'env|secret_files' plan.txt
  grep -q 'known after apply' plan.txt
done
cat > main.tf <<'EOF'
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_disk" "later" {
  name       = "acc-unknown-egress-later"
  size_bytes = 1073741824
}
resource "virtax_machine" "m" {
  name         = "acc-unknown-egress"
  disk_id      = "dsk_x"
  network_id   = "net_x"
  egress_rules = [{ action = virtax_disk.later.id == "never" ? "allow" : "deny", to = "10.0.0.0/8" }]
}
EOF
"$TF" plan -no-color >plan.txt 2>&1 || {
  echo "an unknown egress rule failed plan instead of planning known after apply" >&2
  cat plan.txt >&2
  exit 1
}
if grep -q 'No value for required variable' plan.txt; then
  echo "plan failed in Terraform, not the provider" >&2
  exit 1
fi
grep -q 'egress' plan.txt
grep -q 'known after apply' plan.txt

echo "== egress values unknown at plan are applied at apply =="
scenario egress-unknown
cat > main.tf <<'EOF'
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_disk" "boot" {
  name       = "acc-egress-unknown-boot"
  size_bytes = 1073741824
}
resource "virtax_disk" "other" {
  name       = "acc-egress-unknown-other"
  size_bytes = 1073741824
}
resource "virtax_network" "n" { name = "acc-egress-unknown-net" }
locals {
  rule = {
    action   = "allow"
    to       = "0.0.0.0/0"
    protocol = "tcp"
    ports    = ["80"]
  }
}
resource "virtax_machine" "m" {
  name         = "acc-egress-unknown"
  kind         = "efi"
  disk_id      = virtax_disk.boot.id
  network_id   = virtax_network.n.id
  egress_rules = virtax_disk.other.id == "never" ? [] : [local.rule]
}
EOF
"$TF" init -no-color >/dev/null 2>&1 || true
# The rule list is not known at plan (it depends on a disk made in the same
# apply): the plan says so, Terraform refines it at apply, and the rule it
# resolves to is the one the cluster holds.
plan_diffs
grep -qE 'egress_rules += \(known after apply\)' plan.txt
"$TF" apply -auto-approve -no-color >/dev/null
ID=$(state_id virtax_machine.m)
[ "$(policy_of "$ID")" = "allow 0.0.0.0/0" ]
"$TF" show -json | jq -e '.values.root_module.resources[] | select(.type == "virtax_machine") | .values | (.egress_all == false and .egress_rules[0].to == "0.0.0.0/0")' >/dev/null
plan_clean
# The same on a machine that already exists: a new disk id keeps the list
# unknown at plan, and the update applies the rule it resolves to.
cat > main.tf <<'EOF'
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_disk" "boot" {
  name       = "acc-egress-unknown-boot"
  size_bytes = 1073741824
}
resource "virtax_disk" "other" {
  name       = "acc-egress-unknown-other"
  size_bytes = 1073741824
}
resource "virtax_disk" "later" {
  name       = "acc-egress-unknown-later"
  size_bytes = 1073741824
}
resource "virtax_network" "n" { name = "acc-egress-unknown-net" }
locals {
  rule = {
    action   = "deny"
    to       = "10.0.0.0/8"
    protocol = "udp"
    ports    = ["53"]
  }
}
resource "virtax_machine" "m" {
  name         = "acc-egress-unknown"
  kind         = "efi"
  disk_id      = virtax_disk.boot.id
  network_id   = virtax_network.n.id
  egress_rules = virtax_disk.later.id == "never" ? [] : [local.rule]
}
EOF
# The same shape on the existing machine: the list is unknown at plan again,
# through a disk this apply makes, and the update applies the rule it
# resolves to.
plan_diffs
grep -qE '~ egress_rules += \[' plan.txt
grep -qF '] -> (known after apply)' plan.txt
"$TF" apply -auto-approve -no-color >/dev/null
[ "$(policy_of "$ID")" = "deny 10.0.0.0/8" ]
plan_clean
# egress_all is not known at plan either: it depends on a disk this apply
# makes, so the plan shows it as unknown and the rules the machine holds as
# removed, since egress_all alone decides the policy. It resolves to false at
# apply, and the cluster then lets nothing out.
sed -i 's/^  egress_rules = .*$/  egress_all = virtax_disk.last.id == "never"/' main.tf
cat >> main.tf <<'EOF'
resource "virtax_disk" "last" {
  name       = "acc-egress-unknown-last"
  size_bytes = 1073741824
}
EOF
plan_diffs
grep -qE '~ egress_all += false -> \(known after apply\)' plan.txt
grep -qE '^[[:space:]]+- egress_rules' plan.txt
"$TF" apply -auto-approve -no-color >/dev/null
[ "$(policy_of "$ID")" = "false" ]
"$TF" show -json | jq -e '.values.root_module.resources[] | select(.type == "virtax_machine") | .values | (.egress_all == false and .egress_rules == null)' >/dev/null
plan_clean
"$TF" destroy -auto-approve -no-color >/dev/null

echo "== an unknown rule list that flips egress_all applies once =="
scenario egress-unknown-flip
cat > main.tf <<'EOF'
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_disk" "boot" {
  name       = "acc-egress-flip-boot"
  size_bytes = 1073741824
}
resource "virtax_network" "n" { name = "acc-egress-flip-net" }
resource "virtax_machine" "m" {
  name       = "acc-egress-flip"
  kind       = "efi"
  disk_id    = virtax_disk.boot.id
  network_id = virtax_network.n.id
}
EOF
"$TF" init -no-color >/dev/null 2>&1 || true
"$TF" apply -auto-approve -no-color >/dev/null
ID=$(state_id virtax_machine.m)
[ "$(policy_of "$ID")" = "true" ]
plan_clean
# A rule list unknown at plan (a disk made in the same apply decides it) on a
# machine that holds no rules: the resolved list decides egress_all, so the
# plan shows that too instead of keeping the prior true and failing at apply.
cat > main.tf <<'EOF'
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_disk" "boot" {
  name       = "acc-egress-flip-boot"
  size_bytes = 1073741824
}
resource "virtax_disk" "later" {
  name       = "acc-egress-flip-later"
  size_bytes = 1073741824
}
resource "virtax_network" "n" { name = "acc-egress-flip-net" }
locals {
  rule = {
    action   = "allow"
    to       = "0.0.0.0/0"
    protocol = "tcp"
    ports    = ["80"]
  }
}
resource "virtax_machine" "m" {
  name         = "acc-egress-flip"
  kind         = "efi"
  disk_id      = virtax_disk.boot.id
  network_id   = virtax_network.n.id
  egress_rules = virtax_disk.later.id == "never" ? [] : [local.rule]
}
EOF
plan_diffs
grep -qE '~ egress_all += true -> \(known after apply\)' plan.txt
grep -qE 'egress_rules += \(known after apply\)' plan.txt
"$TF" apply -auto-approve -no-color >/dev/null
[ "$(policy_of "$ID")" = "allow 0.0.0.0/0" ]
"$TF" show -json | jq -e '.values.root_module.resources[] | select(.type == "virtax_machine") | .values | (.egress_all == false and .egress_rules[0].to == "0.0.0.0/0")' >/dev/null
plan_clean
# The mirror: the machine now holds rules, and a conditional list unknown at
# plan that resolves to null at apply (the disk this apply makes exists)
# clears them. egress_all is unknown at plan again and resolves to true.
cat > main.tf <<'EOF'
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_disk" "boot" {
  name       = "acc-egress-flip-boot"
  size_bytes = 1073741824
}
resource "virtax_disk" "later" {
  name       = "acc-egress-flip-later"
  size_bytes = 1073741824
}
resource "virtax_disk" "later2" {
  name       = "acc-egress-flip-later2"
  size_bytes = 1073741824
}
resource "virtax_network" "n" { name = "acc-egress-flip-net" }
locals {
  rule = {
    action   = "allow"
    to       = "0.0.0.0/0"
    protocol = "tcp"
    ports    = ["80"]
  }
}
resource "virtax_machine" "m" {
  name         = "acc-egress-flip"
  kind         = "efi"
  disk_id      = virtax_disk.boot.id
  network_id   = virtax_network.n.id
  egress_rules = virtax_disk.later2.id != "never" ? null : [local.rule]
}
EOF
plan_diffs
grep -qE '~ egress_all += false -> \(known after apply\)' plan.txt
grep -qE '~ egress_rules += \[' plan.txt
grep -qF '] -> (known after apply)' plan.txt
"$TF" apply -auto-approve -no-color >/dev/null
[ "$(policy_of "$ID")" = "true" ]
"$TF" show -json | jq -e '.values.root_module.resources[] | select(.type == "virtax_machine") | .values | (.egress_all == true and .egress_rules == null)' >/dev/null
plan_clean
"$TF" destroy -auto-approve -no-color >/dev/null

echo "== removing egress_rules with egress_all unset converges =="
scenario egress-removed
cat > main.tf <<'EOF'
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_disk" "boot" {
  name       = "acc-egress-removed-boot"
  size_bytes = 1073741824
}
resource "virtax_network" "n" { name = "acc-egress-removed-net" }
resource "virtax_machine" "m" {
  name         = "acc-egress-removed"
  kind         = "efi"
  disk_id      = virtax_disk.boot.id
  network_id   = virtax_network.n.id
  egress_rules = [{ action = "allow", to = "0.0.0.0/0", protocol = "tcp", ports = ["80"] }]
}
EOF
"$TF" init -no-color >/dev/null 2>&1 || true
"$TF" apply -auto-approve -no-color >/dev/null
ID=$(state_id virtax_machine.m)
[ "$(policy_of "$ID")" = "allow 0.0.0.0/0" ]
plan_clean
# Omitting the attribute with egress_all unset means no rules: the plan shows
# the removal, the apply clears the policy, and the plan stays clean.
sed -i '/^  egress_rules = /d' main.tf
plan_diffs
grep -q 'egress_rules' plan.txt
grep -q 'egress_all' plan.txt
"$TF" apply -auto-approve -no-color >/dev/null
[ "$(policy_of "$ID")" = "true" ]
plan_clean
"$TF" show -json | jq -e '.values.root_module.resources[] | select(.type == "virtax_machine") | .values | (.egress_all == true and .egress_rules == null)' >/dev/null
"$TF" destroy -auto-approve -no-color >/dev/null

echo "== import of the remaining explicit empties =="
scenario import-empties
GATEWAY_ID=$("$VX" gateway create "$RANGE" --name acc-import-gw --json | jq -er '.id | select(. != null and . != "")')
require_id gateway "$GATEWAY_ID"
ssh-keygen -t ed25519 -N '' -f "$TMP/acc-import-key" -C acceptance >/dev/null 2>&1
cat > main.tf <<EOF
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_secret_store" "s" {
  name    = "acc-import-store"
  secrets = { hello = "world" }
}
resource "virtax_ssh_key" "k" {
  gateway_id = "$GATEWAY_ID"
  public_key = "$(cat "$TMP/acc-import-key.pub")"
  users      = []
  name       = ""
}
resource "virtax_disk" "boot" {
  name  = "acc-import-boot"
  image = "docker.io/library/nginx:1.29"
}
resource "virtax_machine" "m" {
  name         = "acc-import-empties"
  disk_id      = virtax_disk.boot.id
  network_id   = ""
  command      = []
  secret_files = [{
    path   = "/run/secrets/hello"
    secret = "\${virtax_secret_store.s.id}/hello"
    mode   = "0400"
    user   = ""
  }]
}
EOF
"$TF" apply -auto-approve -no-color >/dev/null
"$TF" show -json | jq -e '.values.root_module.resources[] | select(.type == "virtax_machine") | .values | (.network_id == "" and .command == [] and .secret_files[0].user == "")' >/dev/null
plan_clean
MID=$(state_id virtax_machine.m)
KID=$(state_id virtax_ssh_key.k)
track_id machine "$MID"
track_id ssh-key "$GATEWAY_ID|$KID"
forget machine "$MID"
forget ssh-key "$GATEWAY_ID|$KID"
"$TF" state rm virtax_machine.m virtax_ssh_key.k >/dev/null
"$TF" import -no-color virtax_machine.m "$MID" >/dev/null
forgot machine "$MID"
"$TF" import -no-color virtax_ssh_key.k "$GATEWAY_ID|$KID" >/dev/null
forgot ssh-key "$GATEWAY_ID|$KID"
if ! "$TF" plan -no-color >import-empties-plan.txt 2>&1; then
  cat import-empties-plan.txt >&2
  exit 1
fi
if grep -qE 'must be replaced|forces replacement' import-empties-plan.txt; then
  echo "importing the remaining explicit empties plans a replacement:" >&2
  cat import-empties-plan.txt >&2
  exit 1
fi
"$TF" apply -auto-approve -no-color >/dev/null
plan_clean
"$TF" show -json | jq -e '.values.root_module.resources[] | select(.type == "virtax_machine") | .values | (.network_id == "" and .command == [] and .secret_files[0].user == "")' >/dev/null
"$TF" show -json | jq -e '.values.root_module.resources[] | select(.type == "virtax_ssh_key") | .values | (.users == [] and .name == "")' >/dev/null
# The reverse direction: an explicit empty removed from the configuration is
# the update that drops it from state, not a replacement.
sed -i -E '/^  network_id *= ""$/d; /^  command *= \[\]$/d; /^    user *= ""$/d' main.tf
if ! "$TF" plan -no-color >import-empties-reverse.txt 2>&1; then
  cat import-empties-reverse.txt >&2
  exit 1
fi
if grep -qE 'must be replaced|forces replacement' import-empties-reverse.txt; then
  echo "removing an explicit empty plans a replacement:" >&2
  cat import-empties-reverse.txt >&2
  exit 1
fi
"$TF" apply -auto-approve -no-color >/dev/null
plan_clean
"$TF" show -json | jq -e '.values.root_module.resources[] | select(.type == "virtax_machine") | .values | (.network_id == null and .command == null and .secret_files[0].user == null)' >/dev/null
# The same reverse for the SSH key: removing an explicit empty users list and
# name plans no replacement. Both are computed, and the cluster reports "any
# user" and no name the same way it reports an explicit empty, so the empty
# values stay in state and the plan is clean.
sed -i -E '/^  users *= \[\]$/d; /^  name *= ""$/d' main.tf
if ! "$TF" plan -no-color >import-empties-key-reverse.txt 2>&1; then
  cat import-empties-key-reverse.txt >&2
  exit 1
fi
if grep -qE 'must be replaced|forces replacement' import-empties-key-reverse.txt; then
  echo "removing an explicit empty from an SSH key plans a replacement:" >&2
  cat import-empties-key-reverse.txt >&2
  exit 1
fi
"$TF" apply -auto-approve -no-color >/dev/null
plan_clean
"$TF" show -json | jq -e '.values.root_module.resources[] | select(.type == "virtax_ssh_key") | .values | (.users == [] and .name == "")' >/dev/null
"$TF" destroy -auto-approve -no-color >/dev/null
"$VX" gateway remove "$GATEWAY_ID" >/dev/null
GATEWAY_ID=""

echo "== inside values unknown at plan plan the replacement =="
scenario inside-unknown
cat > main.tf <<'EOF'
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_disk" "boot" {
  name  = "acc-inside-unknown-boot"
  image = "docker.io/library/nginx:1.29"
}
locals {
  cmd = ["/bin/sh", "-c", "trap '' TERM; while true; do sleep 1; done"]
}
resource "virtax_machine" "m" {
  name    = "acc-inside-unknown"
  disk_id = virtax_disk.boot.id
}
EOF
"$TF" init -no-color >/dev/null 2>&1 || true
"$TF" apply -auto-approve -no-color >/dev/null
OLD=$(state_id virtax_machine.m)
track_id machine "$OLD"
forget machine "$OLD"
# A command that is not known at plan (it depends on a disk made in the same
# apply) plans the replacement it needs, instead of an update that fails at
# apply with "inconsistent final plan".
cat > main.tf <<'EOF'
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_disk" "boot" {
  name  = "acc-inside-unknown-boot"
  image = "docker.io/library/nginx:1.29"
}
resource "virtax_disk" "later" {
  name       = "acc-inside-unknown-later"
  size_bytes = 1073741824
}
locals {
  cmd = ["/bin/sh", "-c", "trap '' TERM; while true; do sleep 1; done"]
}
resource "virtax_machine" "m" {
  name    = "acc-inside-unknown"
  disk_id = virtax_disk.boot.id
  command = virtax_disk.later.id == "never" ? [] : local.cmd
}
EOF
plan_diffs
grep -qE 'must be replaced|forces replacement' plan.txt
"$TF" apply -auto-approve -no-color >/dev/null
NEW=$(state_id virtax_machine.m)
[ "$NEW" != "$OLD" ]
assert_gone machine "$OLD"
forgot machine "$OLD"
track_id machine "$NEW"
"$TF" show -json | jq -e --arg c "trap '' TERM; while true; do sleep 1; done" \
  '.values.root_module.resources[] | select(.type == "virtax_machine") | .values | (.command == ["/bin/sh", "-c", $c])' >/dev/null
plan_clean
# The same for a map: an environment key that is not known at plan plans the
# replacement, and the pair it resolves to is what the machine runs with.
cat > main.tf <<'EOF'
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_disk" "boot" {
  name  = "acc-inside-unknown-boot"
  image = "docker.io/library/nginx:1.29"
}
resource "virtax_disk" "later" {
  name       = "acc-inside-unknown-later"
  size_bytes = 1073741824
}
resource "virtax_disk" "last" {
  name       = "acc-inside-unknown-last"
  size_bytes = 1073741824
}
resource "virtax_machine" "m" {
  name    = "acc-inside-unknown"
  disk_id = virtax_disk.boot.id
  env     = { (virtax_disk.last.id == "never" ? "A" : "B") = "x" }
}
EOF
PREVIOUS=$NEW
forget machine "$PREVIOUS"
plan_diffs
grep -qE 'must be replaced|forces replacement' plan.txt
"$TF" apply -auto-approve -no-color >/dev/null
NEW=$(state_id virtax_machine.m)
[ "$NEW" != "$PREVIOUS" ]
assert_gone machine "$PREVIOUS"
forgot machine "$PREVIOUS"
track_id machine "$NEW"
"$TF" show -json | jq -e '.values.root_module.resources[] | select(.type == "virtax_machine") | .values | (.env == {"B": "x"} and .command == null)' >/dev/null
plan_clean
"$TF" destroy -auto-approve -no-color >/dev/null

echo "== source values unknown at plan plan the replacement =="
scenario source-unknown
cat > main.tf <<'EOF'
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_disk" "base" {
  name       = "acc-source-unknown-base"
  size_bytes = 1073741824
}
resource "virtax_disk" "copy" {
  name    = "acc-source-unknown-copy"
  copy_of = virtax_disk.base.id
}
EOF
"$TF" init -no-color >/dev/null 2>&1 || true
"$TF" apply -auto-approve -no-color >/dev/null
OLD=$(state_id virtax_disk.copy)
OLD_BASE=$(state_id virtax_disk.base)
track_id disk "$OLD"
track_id disk "$OLD_BASE"
forget disk "$OLD"
forget disk "$OLD_BASE"
plan_clean
# An existing disk whose copy_of is a disk made in the same apply: the value
# is not known at plan, so the plan says the replacement it may need, instead
# of an update that fails at apply with "inconsistent final plan".
cat > main.tf <<'EOF'
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_disk" "later" {
  name       = "acc-source-unknown-later"
  size_bytes = 1073741824
}
resource "virtax_disk" "copy" {
  name    = "acc-source-unknown-copy"
  copy_of = virtax_disk.later.id
}
EOF
plan_diffs
grep -qE 'must be replaced|forces replacement' plan.txt
"$TF" apply -auto-approve -no-color >/dev/null
NEW=$(state_id virtax_disk.copy)
[ "$NEW" != "$OLD" ]
assert_gone disk "$OLD"
assert_gone disk "$OLD_BASE"
forgot disk "$OLD"
forgot disk "$OLD_BASE"
track_id disk "$NEW"
LATER=$(state_id virtax_disk.later)
[ "$(state_field virtax_disk.copy copy_of)" = "$LATER" ]
plan_clean
"$TF" destroy -auto-approve -no-color >/dev/null
# The same for a fork's point_id: a second point made in the same apply.
cat > main.tf <<'EOF'
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_network" "n" { name = "acc-source-unknown-net" }
resource "virtax_disk" "boot" {
  name  = "acc-source-unknown-boot"
  image = "docker.io/library/nginx:1.29"
}
resource "virtax_machine" "base" {
  name         = "acc-source-unknown-base"
  disk_id      = virtax_disk.boot.id
  network_id   = virtax_network.n.id
  cpus         = 2
  memory_bytes = 2147483648
}
resource "virtax_point" "p" {
  name       = "acc-source-unknown-point"
  machine_id = virtax_machine.base.id
}
resource "virtax_disk" "forkboot" {
  name    = "acc-source-unknown-forkboot"
  copy_of = virtax_point.p.boot_disk
}
resource "virtax_machine" "fork" {
  name       = "acc-source-unknown-fork"
  point_id   = virtax_point.p.id
  disk_id    = virtax_disk.forkboot.id
  network_id = virtax_network.n.id
}
EOF
"$TF" apply -auto-approve -no-color >/dev/null
OLD=$(state_id virtax_machine.fork)
OLD_DISK=$(state_id virtax_disk.forkboot)
track_id machine "$OLD"
track_id disk "$OLD_DISK"
forget machine "$OLD"
forget disk "$OLD_DISK"
plan_clean
cat > main.tf <<'EOF'
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_network" "n" { name = "acc-source-unknown-net" }
resource "virtax_disk" "boot" {
  name  = "acc-source-unknown-boot"
  image = "docker.io/library/nginx:1.29"
}
resource "virtax_machine" "base" {
  name         = "acc-source-unknown-base"
  disk_id      = virtax_disk.boot.id
  network_id   = virtax_network.n.id
  cpus         = 2
  memory_bytes = 2147483648
}
resource "virtax_point" "p" {
  name       = "acc-source-unknown-point"
  machine_id = virtax_machine.base.id
}
resource "virtax_point" "p2" {
  name       = "acc-source-unknown-point2"
  machine_id = virtax_machine.base.id
}
resource "virtax_disk" "forkboot" {
  name    = "acc-source-unknown-forkboot"
  copy_of = virtax_point.p2.boot_disk
}
resource "virtax_machine" "fork" {
  name       = "acc-source-unknown-fork"
  point_id   = virtax_point.p2.id
  disk_id    = virtax_disk.forkboot.id
  network_id = virtax_network.n.id
}
EOF
plan_diffs
grep -qE 'must be replaced|forces replacement' plan.txt
"$TF" apply -auto-approve -no-color >/dev/null
NEW=$(state_id virtax_machine.fork)
NEW_DISK=$(state_id virtax_disk.forkboot)
[ "$NEW" != "$OLD" ]
[ "$NEW_DISK" != "$OLD_DISK" ]
assert_gone machine "$OLD"
assert_gone disk "$OLD_DISK"
forgot machine "$OLD"
forgot disk "$OLD_DISK"
track_id machine "$NEW"
track_id disk "$NEW_DISK"
POINT=$(state_id virtax_point.p2)
[ "$(state_field virtax_machine.fork point_id)" = "$POINT" ]
plan_clean
"$TF" destroy -auto-approve -no-color >/dev/null

echo "== a rule list unknown at plan that resolves to [] is refused at apply =="
scenario egress-unknown-empty
cat > main.tf <<'EOF'
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_disk" "boot" {
  name       = "acc-egress-unknown-empty-boot"
  size_bytes = 1073741824
}
resource "virtax_disk" "other" {
  name       = "acc-egress-unknown-empty-other"
  size_bytes = 1073741824
}
resource "virtax_network" "n" { name = "acc-egress-unknown-empty-net" }
locals {
  rule = {
    action   = "allow"
    to       = "0.0.0.0/0"
    protocol = "tcp"
    ports    = ["80"]
  }
}
resource "virtax_machine" "m" {
  name         = "acc-egress-unknown-empty"
  kind         = "efi"
  disk_id      = virtax_disk.boot.id
  network_id   = virtax_network.n.id
  egress_rules = virtax_disk.other.id != "never" ? [] : [local.rule]
}
EOF
"$TF" init -no-color >/dev/null 2>&1 || true
# The list is not known at plan, so the plan-time check cannot see that it
# resolves to empty: the plan passes, the apply makes the disks and the
# network, and then refuses the machine with the plan-time message.
plan_diffs
grep -qE 'egress_rules += \(known after apply\)' plan.txt
if "$TF" apply -auto-approve -no-color >apply.txt 2>&1; then
  echo "apply accepted a rule list that resolves to []" >&2
  exit 1
fi
grep -q 'Empty egress rules' apply.txt
[ "$("$VX" machine list --json | jq -r '[.machines[] | select(.name == "acc-egress-unknown-empty")] | length')" = "0" ]
# The disks and the network were made before the machine was refused. The
# trap's destroy re-validates this configuration and fails on the same value,
# so the trap then removes what is still in state by ID. Here they are
# destroyed under a configuration that no longer has the machine in it.
sed -i '/^resource "virtax_machine" "m" {/,/^}/d' main.tf
"$TF" destroy -auto-approve -no-color >/dev/null

echo "== in-progress phase windows, ceiling validation, and resize phase restoration =="
scenario phases
cat > main.tf <<'EOF'
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_disk" "boot" {
  name  = "acc-phase-boot"
  image = "docker.io/library/nginx:1.29"
}
resource "virtax_disk" "bootstub" {
  name  = "acc-phase-stub-boot"
  image = "docker.io/library/nginx:1.29"
}
resource "virtax_disk" "bootfail" {
  name  = "acc-phase-fail-boot"
  image = "docker.io/library/nginx:1.29"
}
resource "virtax_machine" "start" {
  name     = "acc-phase-start"
  disk_id  = virtax_disk.boot.id
  max_cpus = 4
  running  = false
  # resize-after-start
}
resource "virtax_machine" "stop" {
  name    = "acc-phase-stop"
  disk_id = virtax_disk.bootstub.id
  command = ["/bin/sh", "-c", "trap '' TERM; while true; do sleep 1; done"]
  labels  = { window = "before" }
}
resource "virtax_machine" "fail" {
  name     = "acc-phase-fail"
  disk_id  = virtax_disk.bootfail.id
  max_cpus = 2
  cpus     = 1
  running  = false
}
EOF
"$TF" apply -auto-approve -no-color >/dev/null
START_ID=$(state_id virtax_machine.start)
STOP_ID=$(state_id virtax_machine.stop)
FAIL_ID=$(state_id virtax_machine.fail)
[ "$(phase_of "$START_ID")" = "stopped" ]
[ "$(phase_of "$FAIL_ID")" = "stopped" ]
[ "$(phase_of "$STOP_ID")" = "running" ]
# Window 1: a machine that is still starting (stopped, wanted running) with a
# plan that wants it stopped and resized. The provider waits for it to arrive,
# resizes, and stops it again. A start that already arrived is not the window,
# so the machine is stopped and started again until it is caught; a run that
# cannot catch it says so instead of passing without exercising it.
start_window() {
  local id=$1 attempt window
  for attempt in 1 2 3; do
    "$VX" machine start "$id" >/dev/null 2>&1
    window=$("$VX" machine get "$id" --json | jq -r '.phase + "/" + .wanted')
    if [ "$window" = "stopped/running" ]; then
      echo "start window: $window (attempt $attempt)"
      return 0
    fi
    "$VX" machine stop "$id" --wait >/dev/null 2>&1
  done
  echo "could not catch the starting window (last: $window)" >&2
  return 1
}
start_window "$START_ID"
sed -i '/^resource "virtax_machine" "start" /,/^}/ s|^  # resize-after-start$|  cpus     = 2\n  # resize-after-start|' main.tf
"$TF" apply -auto-approve -no-color >/dev/null
[ "$(phase_of "$START_ID")" = "stopped" ]
[ "$("$VX" machine get "$START_ID" --json | jq -r '.shape.cpus')" = "2" ]
plan_clean
# A machine that already runs is resized before the stop, so a plan that stops
# it keeps that order.
"$VX" machine start "$START_ID" --wait >/dev/null 2>&1
sed -i '/^resource "virtax_machine" "start" /,/^}/ s/^  cpus     = 2$/  cpus     = 3/' main.tf
"$TF" apply -auto-approve -no-color >/dev/null
[ "$(phase_of "$START_ID")" = "stopped" ]
[ "$("$VX" machine get "$START_ID" --json | jq -r '.shape.cpus')" = "3" ]
plan_clean
# Window 2: a machine that is still stopping (running, wanted stopped) with a
# plan that wants it running. The guest ignores TERM, so the stop spends its
# grace period in that window.
"$VX" machine stop "$STOP_ID" >/dev/null 2>&1
[ "$("$VX" machine get "$STOP_ID" --json | jq -r '.phase + "/" + .wanted')" = "running/stopped" ]
sed -i 's/window = "before"/window = "after"/' main.tf
"$TF" apply -auto-approve -no-color >/dev/null
[ "$(phase_of "$STOP_ID")" = "running" ]
"$TF" show -json | jq -e '.values.root_module.resources[] | select(.type == "virtax_machine" and .values.name == "acc-phase-stop") | .values.labels.window == "after"' >/dev/null
plan_clean
# Validation/unit coverage rejects an excessive resize before update RPCs; this
# live scenario checks that the refused apply leaves the actual size/phase unchanged.
sed -i -E '/^resource "virtax_machine" "fail" /,/^}/ s/^  cpus *= 1$/  cpus     = 3/' main.tf
if "$TF" apply -auto-approve -no-color >rollback.txt 2>&1; then
  echo "a resize past max_cpus applied" >&2
  exit 1
fi
grep -q 'Invalid grow ceiling' rollback.txt
[ "$(phase_of "$FAIL_ID")" = "stopped" ]
[ "$("$VX" machine get "$FAIL_ID" --json | jq -r '.shape.cpus')" = "1" ]
sed -i -E '/^resource "virtax_machine" "fail" /,/^}/ s/^  cpus *= 3$/  cpus     = 2/' main.tf
"$TF" apply -auto-approve -no-color >/dev/null
[ "$(phase_of "$FAIL_ID")" = "stopped" ]
[ "$("$VX" machine get "$FAIL_ID" --json | jq -r '.shape.cpus')" = "2" ]
plan_clean
"$TF" destroy -auto-approve -no-color >/dev/null

echo "== fork import keeps the point size =="
scenario fork
cat > main.tf <<'EOF'
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_network" "n" { name = "acc-fork-net" }
resource "virtax_disk" "boot" {
  name  = "acc-fork-boot"
  image = "docker.io/library/nginx:1.29"
}
resource "virtax_machine" "base" {
  name         = "acc-fork-base"
  disk_id      = virtax_disk.boot.id
  network_id   = virtax_network.n.id
  cpus         = 2
  memory_bytes = 2147483648
}
resource "virtax_point" "p" {
  name       = "acc-fork-point"
  machine_id = virtax_machine.base.id
}
resource "virtax_disk" "forkboot" {
  name    = "acc-fork-disk"
  copy_of = virtax_point.p.boot_disk
}
resource "virtax_machine" "fork" {
  name       = "acc-fork-child"
  point_id   = virtax_point.p.id
  disk_id    = virtax_disk.forkboot.id
  network_id = virtax_network.n.id
}
EOF
"$TF" apply -auto-approve -no-color >/dev/null
FORK=$(state_id virtax_machine.fork)
FORK_DISK=$(state_id virtax_disk.forkboot)
track_id machine "$FORK"
track_id disk "$FORK_DISK"
[ "$(state_field virtax_machine.fork cpus)" = "2" ]
plan_clean
forget machine "$FORK"
"$TF" state rm virtax_machine.fork >/dev/null
"$TF" import -no-color virtax_machine.fork "$FORK" >/dev/null
# The cluster clears a fork's origin once it has run, so the import records
# point_id null. The configuration's origin is the machine's real one and is
# adopted in place: the plan must not replace the machine (a replacement keeps
# the fork's copied boot disk, which the cluster refuses to start the fork
# from once written) and must not resize it to the schema default.
forget machine "$FORK"
plan_diffs
if grep -qE 'must be replaced|forces replacement' plan.txt; then
  echo "imported fork plans a replacement instead of adopting point_id:" >&2
  cat plan.txt >&2
  exit 1
fi
if grep -qE '^[[:space:]]+(cpus|memory_bytes) ' plan.txt; then
  echo "imported fork plans a resize:" >&2
  cat plan.txt >&2
  exit 1
fi
"$TF" apply -auto-approve -no-color >/dev/null
[ "$(state_id virtax_machine.fork)" = "$FORK" ]
POINT=$(state_id virtax_point.p)
[ "$(state_field virtax_machine.fork point_id)" = "$POINT" ]
forgot machine "$FORK"
plan_clean
[ "$(state_field virtax_machine.fork cpus)" = "2" ]
"$TF" destroy -auto-approve -no-color >/dev/null

echo "== paused and hibernated machines reconcile =="
scenario pause
cat > main.tf <<'EOF'
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_disk" "boot" {
  name  = "acc-pause-boot"
  image = "docker.io/library/nginx:1.29"
}
resource "virtax_machine" "m" {
  name     = "acc-pause"
  disk_id  = virtax_disk.boot.id
  max_cpus = 4
  running  = false
  labels   = { window = "before" }
}
EOF
"$TF" apply -auto-approve -no-color >/dev/null
ID=$(state_id virtax_machine.m)
[ "$(phase_of "$ID")" = "stopped" ]
"$VX" machine start "$ID" --wait >/dev/null
"$VX" machine pause "$ID" --wait >/dev/null
[ "$(phase_of "$ID")" = "paused" ]
# running=false is not a request to stop a suspended machine: a metadata-only
# update preserves the settled paused phase.
sed -i 's/window = "before"/window = "after"/' main.tf
"$TF" apply -auto-approve -no-color >/dev/null
[ "$(phase_of "$ID")" = "paused" ]
"$TF" show -json | jq -e '.values.root_module.resources[] | select(.type == "virtax_machine") | .values.labels.window == "after"' >/dev/null
plan_clean
# A resize with running=false temporarily resumes a paused
# machine, resizes it, and restores paused before the clean plan.
sed -i 's/max_cpus = 4/max_cpus = 4\n  cpus     = 2/' main.tf
"$TF" apply -auto-approve -no-color >/dev/null
[ "$(phase_of "$ID")" = "paused" ]
[ "$("$VX" machine get "$ID" --json | jq -r '.shape.cpus')" = "2" ]
plan_clean
# Keep the explicit running=true behavior as well: it resumes a paused machine.
sed -i 's/running  = false/running  = true/' main.tf
"$TF" apply -auto-approve -no-color >/dev/null
[ "$(phase_of "$ID")" = "running" ]
plan_clean
"$VX" machine hibernate "$ID" --wait >/dev/null
[ "$(phase_of "$ID")" = "hibernated" ]
"$TF" apply -auto-approve -no-color >/dev/null
[ "$(phase_of "$ID")" = "running" ]
plan_clean
# A hibernated machine with running=false also preserves its phase for a
# metadata-only update, then wakes temporarily for a resize and hibernates again.
sed -i 's/running  = true/running  = false/' main.tf
"$TF" apply -auto-approve -no-color >/dev/null
[ "$(phase_of "$ID")" = "stopped" ]
plan_clean
"$VX" machine start "$ID" --wait >/dev/null
"$VX" machine hibernate "$ID" --wait >/dev/null
[ "$(phase_of "$ID")" = "hibernated" ]
sed -i 's/window = "after"/window = "hibernated"/' main.tf
"$TF" apply -auto-approve -no-color >/dev/null
[ "$(phase_of "$ID")" = "hibernated" ]
"$TF" show -json | jq -e '.values.root_module.resources[] | select(.type == "virtax_machine") | .values.labels.window == "hibernated"' >/dev/null
plan_clean
sed -i 's/cpus     = 2/cpus     = 3/' main.tf
"$TF" apply -auto-approve -no-color >/dev/null
[ "$(phase_of "$ID")" = "hibernated" ]
[ "$("$VX" machine get "$ID" --json | jq -r '.shape.cpus')" = "3" ]
plan_clean
# The explicit running=true wake behavior remains covered too.
sed -i 's/running  = false/running  = true/' main.tf
"$TF" apply -auto-approve -no-color >/dev/null
[ "$(phase_of "$ID")" = "running" ]
plan_clean
# Destroy from paused: Delete stops the machine before removing it.
"$VX" machine pause "$ID" --wait >/dev/null
"$TF" destroy -auto-approve -no-color >/dev/null

echo "== proven change proves, promotes, and cleans up =="
scenario proven
# A TEST AGENT, not a real one: a deterministic script that writes the
# change and a verify note, so no LLM, key or network is involved. The
# target's only job is to hold the marker file the check reads.
cat > main.tf <<'EOF'
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}

variable "approve" {
  type    = string
  default = ""
}

resource "virtax_disk" "boot" {
  name  = "acc-proven-boot"
  image = "docker.io/library/nginx:1.29"
}

resource "virtax_machine" "target" {
  name         = "acc-proven-target"
  disk_id      = virtax_disk.boot.id
  memory_bytes = 268435456
  # The image's own entrypoint ends; this command blocks, so the machine's
  # init keeps answering the provider's execs (and its capture) for the
  # whole scenario.
  command = ["/bin/sh", "-c", "trap '' TERM; while true; do sleep 1; done"]
}

resource "virtax_proven_change" "demo" {
  name       = "acc-proven"
  machine_id = virtax_machine.target.id
  task       = "Make /var/lib/demo/marker say proven-live."
  agent_command = <<-EOT
    cat > change.sh <<'CHANGE'
    mkdir -p /var/lib/demo
    echo proven-live > /var/lib/demo/marker
    CHANGE
    echo "wrote the change script" > verify.txt
  EOT
  check = <<-EOT
    content=$(cat /var/lib/demo/marker 2>/dev/null)
    test "$content" = proven-live || { echo "marker says '$content'"; exit 1; }
  EOT
  approve = var.approve
}
EOF
"$TF" apply -auto-approve -no-color >/dev/null
PROOF=$(state_field virtax_proven_change.demo proof_id)
[ -n "$PROOF" ] || { echo "no proof_id after the proof apply" >&2; exit 1; }
[ "$(state_field virtax_proven_change.demo status)" = "proven" ]
echo "proof_id=$PROOF"
# Nothing of the proof apply lingers: the helpers went, production is up.
[ "$(count_pc_machines)" = "0" ]
[ "$(phase_of "$(state_id virtax_machine.target)")" = "running" ]
# Production holds no marker yet: nothing ran there.
if "$VX" machine exec "$(state_id virtax_machine.target)" -- test -f /var/lib/proven-change/marker 2>/dev/null; then
  echo "production holds a marker before the promotion" >&2
  exit 1
fi

# Approve: the promotion captures the rollback point, re-tests on fork C,
# runs on production, and stamps the marker with the proof_id.
forget machine "$(state_id virtax_machine.target)"
sed -i "s|^  default = \"\"$|  default = \"$PROOF\"|" main.tf
"$TF" apply -auto-approve -no-color >/dev/null
[ "$(state_field virtax_proven_change.demo status)" = "promoted" ]
ROLLBACK=$(state_field virtax_proven_change.demo rollback_point_id)
[ -n "$ROLLBACK" ] || { echo "no rollback point after the promotion" >&2; exit 1; }
track_id point "$ROLLBACK"
"$VX" point get "$ROLLBACK" >/dev/null
# The change took effect, and the marker names the proof.
# The inner $() must reach the machine's sh unexpanded, hence single quotes.
# shellcheck disable=SC2016
"$VX" machine exec "$(state_id virtax_machine.target)" -- sh -c 'test "$(cat /var/lib/demo/marker)" = proven-live'
"$VX" machine exec "$(state_id virtax_machine.target)" -- sh -c "test \"\$(cat /var/lib/proven-change/marker)\" = '$PROOF'"
"$VX" machine exec "$(state_id virtax_machine.target)" -- sh -c "test \"\$(cat /var/lib/proven-change/marker.done)\" = '$PROOF'"
# The leftover sets are empty: every helper (forks, their disks) went, and
# the rollback point is named by rollback_point_id alone.
"$TF" show -json | jq -e '
  [.values.root_module.resources[] | select(.type == "virtax_proven_change") | .values] [0]
  | (.leftover_forks // []) == [] and (.leftover_disks // []) == [] and (.leftover_points // []) == []' >/dev/null
plan_clean

# Re-assert the approve after clearing it: a no-op that keeps the rollback
# point and runs nothing again (the marker's value is the first run's).
sed -i "s|^  default = \"$PROOF\"$|  default = \"\"|" main.tf
"$TF" apply -auto-approve -no-color >/dev/null
sed -i "s|^  default = \"\"$|  default = \"$PROOF\"|" main.tf
"$TF" apply -auto-approve -no-color >/dev/null
[ "$(state_field virtax_proven_change.demo status)" = "promoted" ]
[ "$(state_field virtax_proven_change.demo rollback_point_id)" = "$ROLLBACK" ]
"$VX" point get "$ROLLBACK" >/dev/null
plan_clean

# A labels change applies in place: no replace, no new proof, same script.
sed -i 's|^  approve = var.approve$|  approve  = var.approve\n  labels   = { run = "live" }|' main.tf
"$TF" apply -auto-approve -no-color >/dev/null
[ "$(state_field virtax_proven_change.demo proof_id)" = "$PROOF" ]
[ "$(state_field virtax_proven_change.demo rollback_point_id)" = "$ROLLBACK" ]
plan_clean

# Destroy: the rollback point goes, the helpers are gone, and production
# loses the marker, its stamp and the staged script — but keeps the change.
TGT=$(state_id virtax_machine.target)
forget machine "$TGT"
forget disk "$(state_id virtax_disk.boot)"
"$TF" destroy -target=virtax_proven_change.demo -auto-approve -no-color >/dev/null
assert_gone point "$ROLLBACK"
[ "$(count_pc_machines)" = "0" ]
[ "$(phase_of "$TGT")" = "running" ]
if "$VX" machine exec "$TGT" -- test -f /var/lib/proven-change/marker 2>/dev/null; then
  echo "the promotion marker survived the destroy" >&2
  exit 1
fi
if "$VX" machine exec "$TGT" -- test -f /root/proven-change/change.sh 2>/dev/null; then
  echo "the staged change script survived the destroy" >&2
  exit 1
fi
# The inner $() must reach the machine's sh unexpanded, hence single quotes.
# shellcheck disable=SC2016
"$VX" machine exec "$TGT" -- sh -c 'test "$(cat /var/lib/demo/marker)" = proven-live'
# The scenario's own target and disk go last through the provider: the
# suite's final inventory sweep allows no acc-* object anywhere, and catches
# ANY name the baseline did not hold.
"$TF" destroy -auto-approve -no-color >/dev/null

echo "== disk exactly-one and size validators =="
scenario validate
cat > main.tf <<'EOF'
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {}
resource "virtax_disk" "bad" {
  name  = "acc-bad"
  image = "docker.io/library/nginx:1.29"
  url   = "https://example.com/boot.qcow2"
}
resource "virtax_machine" "zero" {
  name    = "acc-zero"
  disk_id = "dsk_x"
  cpus    = 0
}
resource "virtax_host" "badport" {
  hostname   = "bad.example.com"
  machine_id = "mch_x"
  port       = 0
}
resource "virtax_machine" "badmode" {
  name         = "acc-bad-mode"
  disk_id      = "dsk_x"
  secret_files = [{ path = "/run/secrets/x", secret = "sto_x/a", mode = "999" }]
}
resource "virtax_machine" "noncanon" {
  name         = "acc-noncanon"
  disk_id      = "dsk_x"
  secret_files = [{ path = "/run/secrets/x", secret = "sto_x/a", mode = "400" }]
}
resource "virtax_machine" "noncanon2" {
  name         = "acc-noncanon2"
  disk_id      = "dsk_x"
  secret_files = [{ path = "/run/secrets/x", secret = "sto_x/a", mode = "00400" }]
}
resource "virtax_machine" "noncanon3" {
  name         = "acc-noncanon3"
  disk_id      = "dsk_x"
  secret_files = [{ path = "/run/secrets/x", secret = "sto_x/a", mode = "0001" }]
}
resource "virtax_machine" "badmax" {
  name             = "acc-bad-max"
  disk_id          = "dsk_x"
  max_cpus         = -1
  max_memory_bytes = -1
  kind             = "EFI"
}
resource "virtax_host" "badmode2" {
  hostname   = "badmode.example.com"
  machine_id = "mch_x"
  mode       = "bogus"
}
resource "virtax_public_port" "badport2" {
  range = "ports"
  port  = -1
}
resource "virtax_public_port" "badproto" {
  range    = "ports"
  protocol = "bogus"
}
EOF
"$TF" init -no-color >/dev/null 2>&1 || true
validate_rc=0
"$TF" validate -json >validate.json 2>/dev/null || validate_rc=$?
[ "$validate_rc" -ne 0 ] || { echo "validate accepted an invalid configuration" >&2; exit 1; }
validate_error virtax_disk.bad 'Invalid disk source' 'exactly one of size_bytes, image, url or copy_of'
validate_error virtax_machine.zero 'Invalid value' 'must be between 1 and'
validate_error virtax_host.badport 'Invalid value' 'must be between 1 and 65535'
validate_error virtax_public_port.badport2 'Invalid value' 'must be between 1 and 65535'
validate_error virtax_machine.badmode 'Invalid file mode' 'canonical octal file mode'
validate_error virtax_machine.noncanon 'Invalid file mode' 'canonical octal file mode'
validate_error virtax_machine.noncanon2 'Invalid file mode' 'canonical octal file mode'
validate_error virtax_machine.noncanon3 'Invalid file mode' 'canonical octal file mode'
validate_error virtax_machine.badmax 'Invalid value' 'must be between 1 and 4294967295'
validate_error virtax_machine.badmax 'Invalid value' 'must be between 1 and 9223372036854775807'
validate_error virtax_machine.badmax 'Invalid value' 'not one of: oci, efi'
validate_error virtax_host.badmode2 'Invalid value' 'not one of: http, tls, pass'
validate_error virtax_public_port.badproto 'Invalid value' 'not one of: tcp, udp'

# The schema description must not claim Terraform encrypts local state.
"$TF" providers schema -json >schema.json
jq -e '.provider_schemas["registry.terraform.io/munirlv1/virtax"].resource_schemas.virtax_secret_store.block.attributes.secrets.description | test("encrypt the state at rest") and (test("encrypted-at-rest") | not)' schema.json >/dev/null

echo "== https://host:port endpoint =="
scenario tls
CERTS="$TMP/tls-certs"
mkdir -p "$CERTS"
openssl req -x509 -newkey rsa:2048 -nodes -keyout "$CERTS/ca.key" -out "$CERTS/ca.pem" -days 2 -subj "/CN=acceptance CA" >/dev/null 2>&1
openssl req -newkey rsa:2048 -nodes -keyout "$CERTS/server.key" -out "$CERTS/server.csr" -subj "/CN=127.0.0.1" >/dev/null 2>&1
printf 'subjectAltName=IP:127.0.0.1\n' > "$CERTS/ext.cnf"
openssl x509 -req -in "$CERTS/server.csr" -CA "$CERTS/ca.pem" -CAkey "$CERTS/ca.key" -CAcreateserial -out "$CERTS/server.pem" -days 2 -extfile "$CERTS/ext.cnf" >/dev/null 2>&1
cat > "$TMP/tls-proxy.py" <<'PY'
import socket, ssl, threading, sys

cert, key, listen, target = sys.argv[1], sys.argv[2], int(sys.argv[3]), sys.argv[4]
ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
ctx.load_cert_chain(cert, key)
ctx.set_alpn_protocols(["h2"])

def pipe(src, dst):
    try:
        while True:
            data = src.recv(65536)
            if not data:
                break
            dst.sendall(data)
    except OSError:
        pass
    finally:
        try:
            dst.shutdown(socket.SHUT_WR)
        except OSError:
            pass

def handle(conn):
    try:
        tls = ctx.wrap_socket(conn, server_side=True)
    except (OSError, ssl.SSLError):
        conn.close()
        return
    host, port = target.rsplit(":", 1)
    upstream = socket.create_connection((host, int(port)))
    relay = threading.Thread(target=pipe, args=(upstream, tls), daemon=True)
    relay.start()
    pipe(tls, upstream)
    relay.join(timeout=5)
    for sock in (tls, upstream):
        try:
            sock.close()
        except OSError:
            pass

server = socket.socket()
server.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
server.bind(("127.0.0.1", listen))
server.listen(16)
while True:
    conn, _ = server.accept()
    threading.Thread(target=handle, args=(conn,), daemon=True).start()
PY
TARGET=''
case "$VIRTAX_API" in
  *://*)
    TLS_SKIPPED=1
    echo "skipping: VIRTAX_API already carries a scheme"
    ;;
  *:*)
    TARGET="$VIRTAX_API"
    ;;
  *)
    TARGET="$VIRTAX_API:7400"
    ;;
esac
if [ -n "${TARGET:-}" ]; then
  python3 "$TMP/tls-proxy.py" "$CERTS/server.pem" "$CERTS/server.key" 8443 "$TARGET" &
  PROXY_PID=$!
  sleep 1
  cat > main.tf <<EOF
terraform {
  required_providers { virtax = { source = "munirlv1/virtax" } }
}
provider "virtax" {
  endpoint     = "https://127.0.0.1:8443"
  ca_cert_file = "$CERTS/ca.pem"
}
resource "virtax_network" "n" { name = "acc-tls" }
output "name" { value = virtax_network.n.name }
EOF
  "$TF" apply -auto-approve -no-color >/dev/null
  [ "$("$TF" output -raw name)" = "acc-tls" ]
  "$TF" destroy -auto-approve -no-color >/dev/null
  kill "$PROXY_PID" 2>/dev/null || true
  PROXY_PID=""
fi

if [ "$TLS_SKIPPED" -eq 1 ]; then
  echo "TLS status: skipped (https://host:port was not exercised)"
else
  echo "TLS status: local HTTPS proxy and provider CA configuration exercised; cluster TLS termination was not"
fi
FINAL_REPORTED=1
