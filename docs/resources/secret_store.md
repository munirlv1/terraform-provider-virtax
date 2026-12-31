---
page_title: "virtax_secret_store Resource - virtax"
subcategory: "Secrets"
description: |-
  A store of secret values that machines read as variables or files, and that registry credentials sign in with.
---

# virtax_secret_store

A named store of secret values. Machines read them as environment variables or
files; registry credentials sign in with them. The cluster never returns a
secret's value, so `secrets` is write-only and always `Sensitive`, and a read
reports only `secret_names`.

## Example Usage

```terraform
resource "virtax_secret_store" "app" {
  name = "app"
  secrets = {
    DB_PASSWORD = var.db_password   # Sensitive; hidden in normal CLI rendering
    API_KEY     = var.api_key
  }
}
```

## Schema

### Required

- `secrets` (Map of String, Sensitive) Secret name to value. Creation sends the
  initial map with `Secret/CreateStore`; updates use `Secret/SetAll`, so exactly
  these names are kept and any other is removed (SetAll makes the store hold
  exactly this map — it is a replacement of the whole set, not a merge; a
  name dropped from the map is removed from the store on the same apply).
  Refresh detects membership changes only, not value-only rotation with
  unchanged names. A name starts with a letter or `_`, then letters, digits,
  `_`, `.` and `-`.

### Optional

- `name` (String) Name of the store. The cluster assigns one when omitted.
- `labels` (Map of String) Labels, kept when omitted.
- `tags` (List of String) Tags, kept when omitted.

### Renaming a secret (two applies)

A machine's `env_secret` and `secret_files` name a secret as `STORE/SECRET`
in configuration, and the registry credential names one in `secret_name`.
`STORE` here is the store's **ID** (a `sto_…` value, `virtax_secret_store.app.id`)
— the attribute is named after the store, but a name ("app") does not
resolve there. Renaming a secret in the store — changing its key in the
`secrets` map — is a **two-apply** move, in this order:

1. **Apply the new name alongside the old one.** Add the secret under its
   new name, keep the old entry: `secrets = { "API_KEY_V2" = "...", "API_KEY" = "..." }`.
   Every reader (machines, the registry credential) still resolves.
2. **Re-point the readers, then apply again.** Change the consumers'
   `STORE/SECRET` references to the new name, and drop the old entry from
   the map in the same apply or a later one.

Doing it in one apply removes the old name before its readers have been
re-pointed: machines that restart mid-apply and the registry credential
resolve a name that no longer exists. A registry credential's `secret_name`
update is applied in place (no replacement), but the cluster resolves the
name at sign-in time, so the window is real.

### Read-Only

- `id` (String) Store ID, e.g. `sto_…`.
- `secret_names` (List of String) Names of the secrets the store holds now.

## Notes

Values are write-only. Terraform keeps them in state (encrypt the state at
rest). `Sensitive` controls Terraform's normal rendering; it does not sanitize
arbitrary server errors or debug logs. Changing the map re-sets the store.

## Import

Import a store by ID (its values are not recovered — set them in configuration):

```shell
terraform import virtax_secret_store.app sto_...
```
