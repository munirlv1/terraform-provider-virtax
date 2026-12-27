# Security Policy

## Supported versions

Only the **latest release** receives security fixes. Older releases are not
patched; upgrade to the current release to get a fix.

## Reporting a vulnerability

Please report security issues **privately** through
[GitHub private vulnerability reporting](https://github.com/munirlv1/terraform-provider-virtax/security/advisories/new).
Do **not** open a public issue for a suspected vulnerability — that discloses
it before a fix exists.

## What counts as a vulnerability

- **Secret leakage handled by the provider.** The provider handles API keys,
  secret-store values, and registry passwords. A flaw that causes any of
  these to be printed in plan output, logs, or error messages, or written
  somewhere they should not be, is a vulnerability.
- **Authentication bypass on a cluster.** Anything that lets a caller act on
  a cluster without valid credentials, or with another tenant's credentials.
- **Cross-resource configuration.** A configuration that makes the provider
  create, modify, or delete a resource the caller has no rights to.

## What is not a vulnerability

These are documented modes with explicit warnings, not flaws:

- **Plaintext endpoints inside the cluster network.** The provider can talk
  to a control API over plain HTTP/gRPC inside a trusted cluster network.
  This is a documented deployment mode, warned about in the README.
- **Secrets in Terraform state.** Sensitive values (`api_key`, secret-store
  values) are marked `Sensitive` so they never appear in plan output or logs,
  but Terraform stores them in your state file. Encrypting state at rest is
  the documented recommendation; the provider cannot change how Terraform
  persists state.
