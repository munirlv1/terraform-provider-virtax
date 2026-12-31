---
page_title: "virtax_registry_credential Resource - virtax"
subcategory: "Secrets"
description: |-
  A registry sign-in the cluster uses to pull private images; its password is a secret in a store.
---

# virtax_registry_credential

A sign-in for a registry of private images. The password is not held here: it
points at a secret in a `virtax_secret_store`; this resource stores only the
reference, not the password. The store itself retains configured values
in Terraform state, so protect that state.

Ordering with private images: the credential must exist before a disk or
machine that pulls a private image from its registry applies. In one
configuration that order follows from `image = "ghcr.io/..."` plus the
credential resource; when the pull happens in another configuration or
module, make it explicit — the machine/disk resource takes
`depends_on = [virtax_registry_credential.ghcr]`. The credential's own
`secret_store` reference does not order the pull: it orders only the
credential's creation against the store's, so a machine in the same
configuration still needs the `depends_on` when its image is private.

## Example Usage

```terraform
resource "virtax_registry_credential" "ghcr" {
  registry     = "ghcr.io"
  username     = "ci"
  secret_store = virtax_secret_store.app.id
  secret_name  = "API_KEY"
  name         = "ghcr-pull"
}
```

## Schema

### Required

- `registry` (String) Registry as its images' names begin, e.g. `ghcr.io`. Forces replacement when changed.
- `username` (String) The user to sign in as. The cluster requires one, so an empty value is rejected at plan time, or at apply when the value was not known at plan and resolves to empty (the API treats an empty username as a missing field).
- `secret_store` (String) ID of the store that holds the password secret.
- `secret_name` (String) Name of the password secret in that store. Changing
  it (or `secret_store`) updates in place; the password is resolved from the
  store at sign-in time, so the rename window in the
  [secret store docs](secret_store.md#renaming-a-secret-two-applies) applies:
  keep the old name resolvable until this resource points at the new one.

### Optional

- `name` (String) Name of the credential.
- `labels` (Map of String) Labels.
- `tags` (List of String) Tags.

### Read-Only

- `id` (String) Credential ID, e.g. `rgc_…`.

## Import

Import by ID or by name:

```shell
terraform import virtax_registry_credential.ghcr rgc_...
terraform import virtax_registry_credential.ghcr ghcr-pull
```
