#!/bin/bash
# End-to-end live acceptance against a running virtax cluster: the demo stack,
# then one scenario per behaviour fix in REVIEW-GLM.md and the fix rounds after
# it. Every scenario ends with a clean plan and a destroy, and a failed one is
# destroyed on the way out, so the cluster is left as it was found.
# Requires VIRTAX_API and VIRTAX_API_KEY (or ../cluster.env), terraform, vx,
# jq, openssl and python3, and TF_CLI_CONFIG_FILE pointing at a dev_overrides
# config for this provider.
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
TF=${TF:-terraform}
VX=${VX:-vx}
DEMO="$ROOT/examples/demo"

if [ -f "$ROOT/../cluster.env" ] && [ -z "${VIRTAX_API:-}" ]; then
  # shellcheck disable=SC1091
  set -a; . "$ROOT/../cluster.env"; set +a
fi
: "${VIRTAX_API:?set VIRTAX_API to the cluster endpoint}"
: "${VIRTAX_API_KEY:?set VIRTAX_API_KEY to an operator/app API key}"
: "${TF_CLI_CONFIG_FILE:?set TF_CLI_CONFIG_FILE to a dev_overrides config}"
for tool in jq openssl python3 ssh-keygen; do
  command -v "$tool" >/dev/null 2>&1 || { echo "acceptance.sh needs $tool" >&2; exit 1; }
done

TMP=$(mktemp -d)
PROXY_PID=""
GATEWAY_ID=""
SCENARIO_DIR=""
# A resource taken out of state for an import test can only be cleaned up by
# its ID if the import then fails: the trap has no state to destroy it from.
# Scenarios record those IDs with forget before they remove them from state.
FORGET=()
forget() { FORGET+=("$1 $2"); }
cleanup() {
  [ -z "$PROXY_PID" ] || kill "$PROXY_PID" 2>/dev/null || true
  [ -z "$GATEWAY_ID" ] || "$VX" gateway remove "$GATEWAY_ID" >/dev/null 2>&1 || true
  # A failed scenario exits before its own destroy: destroy the module it was
  # working on, so its acc-* resources do not stay behind. It is a no-op when
  # the scenario already destroyed itself.
  if [ -n "$SCENARIO_DIR" ] && [ -f "$SCENARIO_DIR/main.tf" ]; then
    (cd "$SCENARIO_DIR" && "$TF" destroy -auto-approve -no-color >/dev/null 2>&1) || true
    # A configuration that is refused at apply refuses that destroy too, since
    # it validates the configuration again. Whatever is still in state is then
    # recorded here, so the loops below remove it by ID.
    while read -r kind id; do forget "$kind" "$id"; done < <(
      cd "$SCENARIO_DIR" && "$TF" state pull 2>/dev/null | jq -r '
        def kind: {"virtax_machine": "machine", "virtax_disk": "disk", "virtax_network": "network",
                   "virtax_point": "point", "virtax_host": "host", "virtax_public_port": "port",
                   "virtax_secret_store": "secret store",
                   "virtax_registry_credential": "registry-credential"};
        .resources[] | select(.mode != "data") | .type as $t | .instances[].attributes.id // empty
        | select(kind[$t] != null) | "\(kind[$t]) \(.)"')
  fi
  # Machines go first: a network or a disk a machine still uses cannot be
  # removed, and a machine has to be stopped before it can be removed.
  for pair in ${FORGET[@]+"${FORGET[@]}"}; do
    [ "${pair%% *}" = "machine" ] || continue
    "$VX" machine stop "${pair##* }" --force --wait >/dev/null 2>&1 || true
    "$VX" machine remove "${pair##* }" >/dev/null 2>&1 || true
  done
  for pair in ${FORGET[@]+"${FORGET[@]}"}; do
    kind=${pair%% *}
    [ "$kind" = "machine" ] && continue
    case "$pair" in
      port\ *) "$VX" port release "${pair#port }" >/dev/null 2>&1 || true ;;
      "secret store "*) continue ;; # removed last: nothing may refer to it
      *) "$VX" "$kind" remove "${pair##* }" >/dev/null 2>&1 || true ;;
    esac
  done
  # A store can be removed only once nothing refers to it, so it goes after
  # the credentials that might.
  for pair in ${FORGET[@]+"${FORGET[@]}"}; do
    case "$pair" in
      "secret store "*) "$VX" secret store remove "${pair#secret store }" >/dev/null 2>&1 || true ;;
    esac
  done
  rm -rf "$TMP"
}
trap cleanup EXIT

RANGE=$("$VX" range list --json | jq -r '[.ranges[] | select(.use == "ports")][0].name')
[ -n "$RANGE" ] && [ "$RANGE" != "null" ]

# state_id reads a resource id out of terraform state.
state_id() {
  "$TF" state show "$1" | awk '/^[[:space:]]+id /{print $3}' | tr -d '"'
}

state_field() {
  "$TF" state show "$1" | awk -v key="$2" '$1 == key {print $3}' | tr -d '"'
}

phase_of() {
  "$VX" machine get "$1" --json | jq -r .phase
}

# policy_of prints a machine's net0 egress policy as the cluster reports it:
# the rules as "action to" pairs, or true/false when there are none.
policy_of() {
  "$VX" machine get "$1" --json | jq -r '
    [.shape.devices[] | select(.kind == "net") | .egress][0]
    | if type == "array" then (map(.action + " " + .to) | join(", ")) else tostring end'
}

# plan_clean fails unless the plan is empty.
plan_clean() {
  "$TF" plan -detailed-exitcode -no-color >/dev/null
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
}

echo "== demo stack =="
scenario demo
cp "$DEMO/main.tf" main.tf
"$TF" apply -auto-approve -no-color
PHASE=$("$TF" output -raw machine_phase)
ID=$("$TF" output -raw machine_id)
echo "machine_id=$ID phase=$PHASE"
[ "$PHASE" = "running" ]
"$VX" machine get "$ID" | sed -n '1,12p'
"$VX" machine exec "$ID" -- uname -a
plan_clean
# The imports below take these out of state first; their IDs are what the trap
# would need if an import failed.
forget machine "$ID"
forget disk "$(state_id virtax_disk.nginx)"
forget network "$(state_id virtax_network.demo)"
"$TF" state rm virtax_machine.web virtax_disk.nginx virtax_network.demo >/dev/null
NET=$("$VX" network list --json | jq -r '.networks[-1].id')
DISK=$("$VX" disk list --json | jq -r '.disks[-1].id')
"$TF" import -no-color virtax_network.demo "$NET" >/dev/null
"$TF" import -no-color virtax_disk.nginx "$DISK" >/dev/null
"$TF" import -no-color virtax_machine.web "$ID" >/dev/null
# One update adopts immutable source fields the API does not report back.
"$TF" apply -auto-approve -no-color >/dev/null
plan_clean
# Data-source lookups go through the retried GetNetwork, ListNetworks and
# ListMachines paths (m3).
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

echo "== running=false creates stopped (M3), start/stop applies (m1) =="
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
# Section 2.1: a resize on a stopped machine brings it up, resizes, and stops
# it again, instead of failing "cannot do this in the phase it is in".
sed -i 's/running *= false/running = false\n  cpus     = 2/' main.tf
"$TF" apply -auto-approve -no-color >/dev/null
[ "$(phase_of "$ID")" = "stopped" ]
[ "$("$VX" machine get "$ID" --json | jq -r '.shape.cpus')" = "2" ]
plan_clean
"$TF" destroy -auto-approve -no-color >/dev/null

echo "== one-shot command with an environment does not hang create (m10) =="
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

echo "== inside stack, secret file owner, import and drift (M1, M4) =="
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
"$TF" state show virtax_machine.m | grep -q 'user   = "1000"'
plan_clean
# Import reads the whole inside configuration back: an empty plan.
forget machine "$ID"
"$TF" state rm virtax_machine.m >/dev/null
"$TF" import -no-color virtax_machine.m "$ID" >/dev/null
plan_clean
# A public port detached out of band is not masked: the plan re-points it (m4).
cat > port.tf <<EOF
resource "virtax_public_port" "p" {
  range       = "$RANGE"
  machine_id  = "$ID"
  target_port = 80
}
EOF
"$TF" apply -auto-approve -no-color >/dev/null
PORT=$(state_id virtax_public_port.p)
"$VX" port route "$PORT" >/dev/null
[ "$("$VX" port get "$PORT" --json | jq -r '.to')" = "null" ]
plan_diffs
"$TF" apply -auto-approve -no-color >/dev/null
plan_clean
# An environment changed out of band shows as drift.
"$VX" machine env "$ID" --env FOO=changed >/dev/null
plan_diffs
"$TF" destroy -auto-approve -no-color >/dev/null

echo "== public_port targetless and detached (G1) =="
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
ID=$(state_id virtax_machine.m)
[ "$("$VX" port get "$PORT" --json | jq -r '.to')" = "null" ]
"$TF" show -json | jq -e '.values.root_module.resources[] | select(.type == "virtax_public_port") | .values.machine_id == "" and .values.from == []' >/dev/null
plan_clean
# Point it at the machine, then clear machine_id again: both shapes apply and
# leave a clean plan (before G1 the second apply failed "inconsistent result").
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
"$TF" destroy -auto-approve -no-color >/dev/null

echo "== targetless port import keeps the schema defaults (G1) =="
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
plan_clean
# An import has only the ID in state, so the port's net/target_port come from
# the schema defaults instead of planning a one-time diff.
forget port "$PORT"
"$TF" state rm virtax_public_port.p >/dev/null
"$TF" import -no-color virtax_public_port.p "$PORT" >/dev/null
plan_clean
"$TF" destroy -auto-approve -no-color >/dev/null

echo "== explicitly empty inside collections (G2) =="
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
# Section 2.4: importing a machine configured with the explicit empties must
# not plan a replacement. Terraform will not let a provider null a configured
# value, so the import plans one in-place update that writes the empties to
# state, and the plan is clean after it.
forget machine "$ID"
"$TF" state rm virtax_machine.m >/dev/null
"$TF" import -no-color virtax_machine.m "$ID" >/dev/null
"$TF" plan -no-color >empty-import-plan.txt 2>&1 || true
if grep -qE 'must be replaced|forces replacement' empty-import-plan.txt; then
  echo "importing the explicit empties plans a replacement:" >&2
  cat empty-import-plan.txt >&2
  exit 1
fi
"$TF" apply -auto-approve -no-color >/dev/null
plan_clean
"$TF" show -json | jq -e '.values.root_module.resources[] | select(.type == "virtax_machine") | .values | (.command == [] and .args == [] and .env == {} and .env_secret == {} and .env_from == [] and .secret_files == [])' >/dev/null
"$TF" destroy -auto-approve -no-color >/dev/null

echo "== labels and tags clear (M2) =="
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
# G3: a clear out of band is drift, not an empty value to adopt silently.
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

echo "== egress false and true (m5) =="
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

echo "== ssh_key users force replacement (m2) =="
scenario sshkey
GATEWAY_ID=$("$VX" gateway create "$RANGE" --name acc-gw --json | jq -r .id)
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
# Re-creating the resource against a gateway that already holds the key takes
# the adoption path (m9): the cluster answers FailedPrecondition and the
# provider adopts the key it has. The key belongs to the gateway, which the
# trap removes, so it needs no ID of its own.
"$TF" state rm virtax_ssh_key.k >/dev/null
"$TF" apply -auto-approve -no-color >/dev/null
[ "$("$VX" gateway get "$GATEWAY_ID" --json | jq -r '.keys | length')" = "1" ]
plan_clean
sed -i 's/users      = \["ubuntu"\]/users      = ["root"]/' main.tf
plan_diffs
grep -q 'forces replacement' plan.txt
"$TF" apply -auto-approve -no-color >/dev/null
plan_clean
[ "$("$VX" gateway get "$GATEWAY_ID" --json | jq -r '.keys[0].users[0]')" = "root" ]
"$TF" destroy -auto-approve -no-color >/dev/null
"$VX" gateway remove "$GATEWAY_ID" >/dev/null
GATEWAY_ID=""

echo "== empty values on other attributes (G5) =="
scenario empty-values
GATEWAY_ID=$("$VX" gateway create "$RANGE" --name acc-empty-gw --json | jq -r .id)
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

echo "== empty address, egress ports and secret-file user (G5) =="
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

echo "== empty egress_rules is rejected at plan time (GLM4 2.1) =="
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

echo "== egress values unknown at plan are applied at apply (GLM5 2.1) =="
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

echo "== an unknown rule list that flips egress_all applies once (GLM7 2) =="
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

echo "== removing egress_rules with egress_all unset converges (GLM5 2.2) =="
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
plan_clean
"$TF" show -json | jq -e '.values.root_module.resources[] | select(.type == "virtax_machine") | .values | (.egress_all == true and .egress_rules == null)' >/dev/null
"$TF" destroy -auto-approve -no-color >/dev/null

echo "== import of the remaining explicit empties (GLM4 2.2) =="
scenario import-empties
GATEWAY_ID=$("$VX" gateway create "$RANGE" --name acc-import-gw --json | jq -r .id)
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
forget machine "$MID"
"$TF" state rm virtax_machine.m virtax_ssh_key.k >/dev/null
"$TF" import -no-color virtax_machine.m "$MID" >/dev/null
"$TF" import -no-color virtax_ssh_key.k "$GATEWAY_ID|$KID" >/dev/null
"$TF" plan -no-color >import-empties-plan.txt 2>&1 || true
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
"$TF" plan -no-color >import-empties-reverse.txt 2>&1 || true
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
"$TF" plan -no-color >import-empties-key-reverse.txt 2>&1 || true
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

echo "== inside values unknown at plan plan the replacement (GLM5 2.3) =="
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
plan_diffs
grep -qE 'must be replaced|forces replacement' plan.txt
"$TF" apply -auto-approve -no-color >/dev/null
"$TF" show -json | jq -e '.values.root_module.resources[] | select(.type == "virtax_machine") | .values | (.env == {"B": "x"} and .command == null)' >/dev/null
plan_clean
"$TF" destroy -auto-approve -no-color >/dev/null

echo "== source values unknown at plan plan the replacement (GLM6 2.1) =="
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
[ "$(state_field virtax_disk.copy copy_of)" = "$(state_id virtax_disk.later)" ]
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
[ "$NEW" != "$OLD" ]
[ "$(state_field virtax_machine.fork point_id)" = "$(state_id virtax_point.p2)" ]
plan_clean
"$TF" destroy -auto-approve -no-color >/dev/null

echo "== a rule list unknown at plan that resolves to [] is refused at apply (GLM6 4) =="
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

echo "== in-progress phase windows and the resize rollback (GLM4 2.3) =="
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
      echo "start window: $window"
      return 0
    fi
    "$VX" machine stop "$id" --wait >/dev/null 2>&1
  done
  echo "could not catch the starting window (last: $window)" >&2
  return 1
}
start_window "$START_ID"
sed -i 's|^  # resize-after-start$|  cpus     = 2\n  # resize-after-start|' main.tf
"$TF" apply -auto-approve -no-color >/dev/null
[ "$(phase_of "$START_ID")" = "stopped" ]
[ "$("$VX" machine get "$START_ID" --json | jq -r '.shape.cpus')" = "2" ]
plan_clean
# A machine that already runs is resized before the stop, so a plan that stops
# it keeps that order.
"$VX" machine start "$START_ID" --wait >/dev/null 2>&1
sed -i 's/^  cpus     = 2$/  cpus     = 3/' main.tf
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
# A resize past the ceiling fails, and a machine brought up only for it is put
# back to stopped at its old size.
sed -i -E 's/^  cpus *= 1$/  cpus     = 3/' main.tf
if "$TF" apply -auto-approve -no-color >rollback.txt 2>&1; then
  echo "a resize past max_cpus applied" >&2
  exit 1
fi
grep -q 'Resize machine failed' rollback.txt
[ "$(phase_of "$FAIL_ID")" = "stopped" ]
[ "$("$VX" machine get "$FAIL_ID" --json | jq -r '.shape.cpus')" = "1" ]
sed -i -E 's/^  cpus *= 3$/  cpus     = 2/' main.tf
"$TF" apply -auto-approve -no-color >/dev/null
[ "$(phase_of "$FAIL_ID")" = "stopped" ]
[ "$("$VX" machine get "$FAIL_ID" --json | jq -r '.shape.cpus')" = "2" ]
plan_clean
"$TF" destroy -auto-approve -no-color >/dev/null

echo "== fork import keeps the point size (m12) =="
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
[ "$(state_field virtax_machine.fork cpus)" = "2" ]
plan_clean
forget machine "$FORK"
"$TF" state rm virtax_machine.fork >/dev/null
"$TF" import -no-color virtax_machine.fork "$FORK" >/dev/null
# The import adopts point_id in place; it must not plan the fork down to the
# 1 vCPU schema default.
plan_diffs
if grep -qE '^[[:space:]]+(cpus|memory_bytes) ' plan.txt; then
  echo "imported fork plans a resize:" >&2
  cat plan.txt >&2
  exit 1
fi
"$TF" apply -auto-approve -no-color >/dev/null
plan_clean
[ "$(state_field virtax_machine.fork cpus)" = "2" ]
"$TF" destroy -auto-approve -no-color >/dev/null

echo "== paused and hibernated machines reconcile (G8) =="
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
}
EOF
"$TF" apply -auto-approve -no-color >/dev/null
ID=$(state_id virtax_machine.m)
"$VX" machine pause "$ID" --wait >/dev/null
[ "$(phase_of "$ID")" = "paused" ]
"$TF" apply -auto-approve -no-color >/dev/null
[ "$(phase_of "$ID")" = "running" ]
plan_clean
# Section 2.1: a resize while paused resumes the machine, resizes, and leaves
# it running as the plan wants.
"$VX" machine pause "$ID" --wait >/dev/null
sed -i 's/max_cpus = 4/max_cpus = 4\n  cpus    = 2/' main.tf
"$TF" apply -auto-approve -no-color >/dev/null
[ "$(phase_of "$ID")" = "running" ]
[ "$("$VX" machine get "$ID" --json | jq -r '.shape.cpus')" = "2" ]
plan_clean
"$VX" machine hibernate "$ID" --wait >/dev/null
[ "$(phase_of "$ID")" = "hibernated" ]
"$TF" plan -no-color >pause-plan.txt 2>&1 || true
if grep -qE 'must be replaced|forces replacement' pause-plan.txt; then
  echo "a hibernated machine planned a replacement:" >&2
  cat pause-plan.txt >&2
  exit 1
fi
"$TF" apply -auto-approve -no-color >/dev/null
[ "$(phase_of "$ID")" = "running" ]
plan_clean
# Section 2.1: the same for a hibernated machine.
"$VX" machine hibernate "$ID" --wait >/dev/null
sed -i 's/cpus    = 2/cpus    = 3/' main.tf
"$TF" apply -auto-approve -no-color >/dev/null
[ "$(phase_of "$ID")" = "running" ]
[ "$("$VX" machine get "$ID" --json | jq -r '.shape.cpus')" = "3" ]
plan_clean
# Destroy from paused: Delete stops the machine before removing it.
"$VX" machine pause "$ID" --wait >/dev/null
"$TF" destroy -auto-approve -no-color >/dev/null

echo "== disk exactly-one and size validators (m8, m7) =="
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
if "$TF" validate -no-color >validate.txt 2>&1; then
  echo "validate accepted an invalid configuration" >&2
  exit 1
fi
grep -q 'exactly one of size_bytes, image, url or copy_of' validate.txt
grep -q 'cpus' validate.txt
grep -q '1 and 65535' validate.txt
grep -q 'octal file mode' validate.txt
grep -q 'max_cpus' validate.txt
grep -q 'max_memory_bytes' validate.txt
grep -q 'not one of: oci, efi' validate.txt
grep -q 'not one of: http, tls, pass' validate.txt
grep -q 'leading 0' validate.txt
grep -q 'canonical octal file mode' validate.txt
grep -q 'not one of: tcp, udp' validate.txt

# G7: the schema description must not claim Terraform encrypts local state.
"$TF" providers schema -json >schema.json
jq -e '.provider_schemas["registry.terraform.io/munirlv1/virtax"].resource_schemas.virtax_secret_store.block.attributes.secrets.description | test("encrypt the state at rest") and (test("encrypted-at-rest") | not)' schema.json >/dev/null

echo "== https://host:port endpoint (m6) =="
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
case "$VIRTAX_API" in
  *://*)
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

echo "== inventories =="
for kind in machine network disk port point host; do
  count=$("$VX" "$kind" list --json | jq -r ".${kind}s | length")
  echo "$kind=$count"
  left=$("$VX" "$kind" list --json | jq -r "[.${kind}s[] | select(.name | startswith(\"acc-\"))] | length")
  [ "$left" = "0" ] || { echo "a resource this run made is still there" >&2; exit 1; }
done
for kind in gateway; do
  count=$("$VX" "$kind" list --json | jq -r ".${kind}s | length")
  echo "$kind=$count"
  [ "$count" = "0" ] || { echo "a gateway this run made is still there" >&2; exit 1; }
done
stores=$("$VX" secret store list --json | jq -r '.stores | length')
credentials=$("$VX" registry-credential list --json | jq -r '.credentials | length')
echo "secret_store=$stores registry_credential=$credentials"
[ "$stores" = "0" ] && [ "$credentials" = "0" ] || { echo "a secret store or credential this run made is still there" >&2; exit 1; }

echo "ACCEPTANCE-OK"
