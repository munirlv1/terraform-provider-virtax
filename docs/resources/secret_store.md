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
    DB_PASSWORD = var.db_password   # Sensitive; never appears in plan output
    API_KEY     = var.api_key
  }
}
```

## Schema

### Required

- `secrets` (Map of String, Sensitive) Secret name to value. Written with
  `Secret/SetAll`, so exactly these secrets are kept and any other is removed.
  A name starts with a letter or `_`, then letters, digits, `_`, `.` and `-`.

### Optional

- `name` (String) Name of the store. The cluster assigns one when omitted.
- `labels` (Map of String) Labels, kept when omitted.
- `tags` (List of String) Tags, kept when omitted.

### Read-Only

- `id` (String) Store ID, e.g. `sto_…`.
- `secret_names` (List of String) Names of the secrets the store holds now.

## Notes

Values are write-only. Terraform keeps them in state (encrypt the state at
rest); the provider never prints them. Changing the map re-sets the store.

## Import

Import a store by ID (its values are not recovered — set them in configuration):

```shell
terraform import virtax_secret_store.app sto_...
```
