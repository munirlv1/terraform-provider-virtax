# Web server example

An nginx machine on the internet behind a virtax public port, with a point
captured *before* a simulated upgrade and a fork booted from it.

```
provider ── network "web-server" (10.72.0.0/24)
         ├─ disk    "web-server-nginx"   (nginx:1.29)
         ├─ machine "web-server"         boot: nginx disk, net0 on the network
         ├─ public_port "web"            range "ports" ──► web machine :80
         ├─ point   "web-server-before-upgrade"   captured from the web machine
         ├─ disk    "web-server-fork-boot"        copy of the point's boot disk
         └─ machine "web-server-fork"    fork: the point + the copied disk
```

The web machine is reachable from outside at `public_address` (an address:port
from the cluster's `ports` range, forwarded to the machine's port 80). The
point freezes the web machine's memory and disks at one instant; the fork
starts from exactly that state, so it carries on where the captured machine
was — here, before the "upgrade".

## Run it

`terraform init` is not needed with `dev_overrides`, which is how the main
README sets up a local build; with a registry-installed provider, run
`terraform init` first (the command block below assumes it has run).

```bash
set -euo pipefail

export VIRTAX_API=…          # e.g. 127.0.0.1 for a cluster on this host
export VIRTAX_API_KEY=…      # vx key create
export TF_CLI_CONFIG_FILE=…  # a dev_overrides config that points at the built provider

terraform apply
terraform output -raw public_address     # address:port to curl
terraform output -raw web_machine_id     # vx machine exec <id> -- curl -s http://127.0.0.1
terraform output -raw fork_machine_id    # the fork, booted from the point
```

Keep the stack running for verification and the optional upgrade walkthrough;
final cleanup is at the end of this page.

## Verify with vx

```bash
set -euo pipefail

vx machine exec "$(terraform output -raw web_machine_id)" -- curl -s http://127.0.0.1
vx port list
vx point list
vx machine exec "$(terraform output -raw fork_machine_id)" -- hostname
```

Continue with the optional upgrade walkthrough, or skip to **Final cleanup**.

## Simulating an upgrade while the capture still exists

Changing `virtax_disk.nginx.image` or the web machine's `command` replaces
those resources. The point and fork depend on them, so an ordinary upgrade can
replace the capture too. If the point, fork, and fork disk still exist, detach
them from Terraform state **without applying a destroy** to keep them outside
this stack. This cannot preserve a capture that an earlier apply already
destroyed; in that case, capture a new point before attempting another
rollback.

Run these commands from `examples/web-server` after a successful apply. They
save the exact IDs and refuse to continue if any ID is empty:

```bash
set -euo pipefail

POINT_ID=$(terraform output -raw point_id)
FORK_ID=$(terraform output -raw fork_machine_id)
FORK_DISK_ID=$(terraform state show virtax_disk.fork_boot | sed -n 's/^[[:space:]]*id[[:space:]]*=[[:space:]]*"\([^"]*\)"/\1/p')
: "${POINT_ID:?point_id output is empty}"
: "${FORK_ID:?fork_machine_id output is empty}"
: "${FORK_DISK_ID:?could not read virtax_disk.fork_boot id}"
printf 'saved point=%s fork=%s fork_disk=%s\n' "$POINT_ID" "$FORK_ID" "$FORK_DISK_ID"
```

Save those three values outside the shell as well; the cleanup commands need
them later. Detach the resources first, still without applying (`state rm`
does not evaluate the configuration):

```bash
set -euo pipefail

: "${POINT_ID:?saved POINT_ID is required}"
: "${FORK_ID:?saved FORK_ID is required}"
: "${FORK_DISK_ID:?saved FORK_DISK_ID is required}"
terraform state list
terraform state rm virtax_machine.fork
terraform state rm virtax_disk.fork_boot
terraform state rm virtax_point.before_upgrade
```

If interrupted, rerun `terraform state list` and issue `terraform state rm`
only for the three addresses still listed; do not assume the whole command
completed.

Only after every removal succeeds, delete the `virtax_machine.fork`,
`virtax_disk.fork_boot`, and `virtax_point.before_upgrade` resource blocks and
the `fork_machine_id` and `point_id` outputs from `main.tf` (or rewrite the
outputs so they no longer reference the detached resources). Deleting the
blocks first and applying would plan destruction of the remote objects. The
remote point, fork, and fork disk now remain outside this stack, so the web
disk or machine can be upgraded without replacing them.
Change `virtax_disk.nginx.image` or `virtax_machine.web.command` as desired,
then inspect `terraform plan`. Do not apply if it still destroys or replaces
any saved point, fork, or fork disk; recover the state/configuration first.
Otherwise apply the upgrade while those objects remain outside this stack.

For a rollback, add a required variable and a data source using the **saved
point ID**, then copy that point's frozen `boot_disk`; do not substitute the
fork disk ID or the web machine's current disk:

```hcl
variable "saved_point_id" {
  type     = string
  nullable = false
}

data "virtax_point" "saved" {
  id = var.saved_point_id
}

resource "virtax_disk" "rollback_boot" {
  name    = "web-server-rollback-boot"
  copy_of = data.virtax_point.saved.boot_disk
}

resource "virtax_machine" "rollback" {
  name       = "web-server-rollback"
  point_id   = var.saved_point_id
  disk_id    = virtax_disk.rollback_boot.id
  network_id = virtax_network.app.id
}
```

Temporarily route the existing public port to the rollback machine. In the
existing `virtax_public_port.web` block, replace:

```hcl
machine_id = virtax_machine.web.id
```

with:

```hcl
machine_id = virtax_machine.rollback.id
```

Apply the rollback with the exact saved value. If it is interrupted, do not
assume either resource was or was not created: inspect `terraform state list`
and the cluster inventories, then retry or clean up according to what actually
exists. Terraform can destroy rollback resources still tracked in state; use
manual removal only for an object confirmed to be outside state.

```bash
set -euo pipefail

: "${POINT_ID:?saved POINT_ID is required}"
terraform plan -var="saved_point_id=$POINT_ID"
terraform apply -var="saved_point_id=$POINT_ID"
```

Before rollback cleanup, restore `machine_id = virtax_machine.web.id` in
`virtax_public_port.web` and apply again with `-var="saved_point_id=$POINT_ID"`.
This returns traffic to the upgraded web machine before the rollback machine is
destroyed. If this restoration apply is interrupted, inspect the plan and state
before retrying; do not remove the public port or either target machine manually.

## Final cleanup and interrupted-run recovery

Start by inspecting, rather than assuming, the current state and remote
objects. If you only ran and verified the example, `terraform destroy` is the
normal cleanup. After an interrupted upgrade or rollback, review the plan
before every apply/destroy; do not apply a plan that would destroy a capture
you intend to keep.

Resources still in Terraform state are cleaned up by Terraform, not by manual
`vx remove`. This includes rollback resources whose apply succeeded. Remove
the rollback resource, data source, and variable blocks from `main.tf` only
after restoring and applying the public port's `web` target. If an apply was
interrupted before an ID reached state, locate any orphaned object by its exact
ID or unique name in `vx machine list --json`, `vx disk list --json`, and
`vx point list --json`; manually remove only an orphan you have positively
identified.

For the detached-resource walkthrough, cleanup must happen in this order:

1. Remove the detached fork machine. Its tracked network cannot be destroyed
   while that machine still uses the network.
2. Run `terraform destroy` for the tracked stack, after inspecting the plan.
3. Only after that destroy succeeds, remove the detached fork disk and then the
   detached point.

Inspect `vx machine list --json`, `vx disk list --json`, and
`vx point list --json` first and confirm each saved ID still names the intended
object. The following block enforces that order and requires `jq`. It is safe
to rerun after an interruption: an already-absent ID is skipped, while an
inventory error stops cleanup instead of being mistaken for absence. A failed
machine removal or Terraform destroy stops the block before later steps.

```bash
set -euo pipefail

: "${POINT_ID:?saved POINT_ID is required}"
: "${FORK_ID:?saved FORK_ID is required}"
: "${FORK_DISK_ID:?saved FORK_DISK_ID is required}"

id_present() {
  local kind=$1 id=$2 collection="${1}s" inventory
  if ! inventory=$(vx "$kind" list --json); then
    return 2
  fi
  printf '%s' "$inventory" | jq -e --arg id "$id" --arg collection "$collection" '
    if (.[$collection] | type) == "array" then
      any(.[$collection][]; .id == $id)
    else
      error("invalid inventory")
    end
  ' >/dev/null
}

remove_detached() {
  local kind=$1 id=$2 rc
  if id_present "$kind" "$id"; then
    if [ "$kind" = machine ]; then
      vx machine stop "$id" --force --wait || true
    fi
    vx "$kind" remove "$id"
  else
    rc=$?
    case $rc in
      1) printf '%s %s is already absent\n' "$kind" "$id" ;;
      *) printf 'could not verify %s %s; stopping cleanup\n' "$kind" "$id" >&2; return 1 ;;
    esac
  fi
}

# Detached machine first: it still uses the tracked network.
remove_detached machine "$FORK_ID"

# Then destroy everything still tracked by Terraform. The plan must not
# destroy the detached point, fork, or fork disk, which are outside state.
terraform plan -destroy
terraform destroy -auto-approve

# Only now remove the detached disk and its point, in dependency order.
remove_detached disk "$FORK_DISK_ID"
remove_detached point "$POINT_ID"
```

If interrupted, repeat the inventory inspection and rerun the block; present
objects are removed and absent IDs are skipped. Inventory/`jq` failures stop
cleanup because presence is unknown. Machine-stop failure is ignored before
removal is attempted; a failed removal stops the block. Do not use this
detached-object cleanup for rollback machines or disks still represented in
Terraform state. No recovery step can restore a capture that was already
destroyed.
