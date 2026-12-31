---
page_title: "virtax_ssh_key Resource - virtax"
subcategory: "Access"
description: |-
  A public SSH key authorized at a virtax SSH gateway, so it may sign in to the gateway's machine.
---

# virtax_ssh_key

A public key authorized at an SSH gateway (`vx gateway create`). A gateway
keeps each public key once. When authorize returns the typed `KeyTwice`
duplicate error, Create refuses to adopt the existing key: import it into this
configuration instead, or revoke it explicitly before applying. This prevents
that duplicate-error path from adopting a replacement's predecessor and then
revoking the same key during destroy; successful duplicate authorize semantics
were not live-verified. `users` and `name` are fixed when a key is authorized,
so changing either forces replacement. Destroying the resource revokes the key
(`Gateway/Revoke`).

Read looks up the stored `shk_` ID at the configured gateway first, falling
back to public-key text when no ID is stored, and verifies the returned ID. It
refreshes `id`, `fingerprint`, `users` and `name` from the cluster, so a key
revoked with `vx gateway revoke` drops from state and the next plan recreates it.

### The revoke-first window

A replacement (`users` or `name` changed, or a new key text) destroys the old
resource before creating the new one. Between that destroy's revoke and the
new authorize, the key does not sign in — a deploy that lands in the window
fails. Two mitigations:

- **Authorize the replacement first, then remove the old resource.** Add the
  new `virtax_ssh_key`, apply, and only then drop the old one from the
  configuration: the two keys coexist for one apply (a gateway keeps keys
  keyed by material, and different text is a different key).
- **Same key text, new metadata** (`users`/`name` changed): the cluster
  cannot update a key in place — the replacement is the only path. Revoke
  first is still a window; schedule it like any access change.

Destroy itself revokes from the stored ID without a lookup, so a destroy of
a key already revoked out of band succeeds (not-found is a deleted resource).

## Example Usage

```terraform
# The public key material itself, not a file() call: the snippet must stay
# valid on any machine that validates it (a file() here makes terraform
# validate depend on ~/.ssh/id_ed25519.pub existing on the validating host).
# This is a placeholder key — replace it with your own public key before
# applying; and never a private key, which the schema refuses.
resource "virtax_ssh_key" "deploy" {
  gateway_id = "gtw_..."
  public_key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFkHtcPEaCWOZkHX3zEbj0s3xE2gy4wHdH5eWhTpamEU snippet-example"
  users      = ["ubuntu"]
  name       = "deploy"
}
```

## Schema

### Required

- `gateway_id` (String, Required) Non-empty ID of the SSH gateway. Forces replacement when changed.
- `public_key` (String) The key, as in `id_ed25519.pub` (`ssh-ed25519 AAAA… comment`). Key identity is the type and material, so comments and surrounding whitespace are ignored; changing either does not force replacement. Changing the key type or material does. A trailing newline from `file()` does not.

### Optional

- `users` (List of String) Users inside the machine the key may sign in as; omit for any. The cluster fixes these when the key is authorized, so changing them forces replacement. Omitting `users` later does not revoke users on the cluster: on an Optional+Computed attribute, an omission keeps the value the resource already holds (the old users stay authorized and stay in state). To sign nobody in but yourself, set the list you want. **`users = []` is not "any user":** an explicitly empty list authorizes the key for no one, while an omission means anyone may sign in — write the users you mean.
- `name` (String) What to call the key. As with `users`, fixed when the key is authorized; changing it forces replacement. `name = ""` is the cluster's no-name and is kept in state.

### Read-Only

- `id` (String) The key's ID at the gateway, e.g. `shk_…`, as the cluster reports it (import gets the real one).
- `fingerprint` (String) The key's SHA256 fingerprint, as the cluster reports it.

## Import

A key is known by its gateway and its public key text, or by its gateway and
its `shk_` id, given as `GATEWAY_ID|KEY` (a `:` works too):

```shell
terraform import virtax_ssh_key.deploy 'gtw_...|ssh-ed25519 AAAA... deploy'
terraform import virtax_ssh_key.deploy 'gtw_...|shk_...'
```

The import lists the gateway's keys (`Gateway/Get`) to find the key, writes
the cluster's real `shk_` id, fingerprint, users and name, and the next plan
is empty when configuration matches the imported values (apart from the
explicit-empty exception below). A gateway that keeps more than one copy of a key cannot be imported
by its text; give the `shk_` id instead.

An import holds no value for an explicitly empty `users = []` or `name = ""`,
because the cluster reports no users or name for those: that import plans one
in-place update that writes the empty value to state, never a replacement,
and the next plan is clean.
