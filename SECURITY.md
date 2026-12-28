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
  secret-store values, and registry secret references. A provider flaw that
  exposes these values is a vulnerability. Terraform's
  `Sensitive` marking controls normal plan/output rendering; it does not
  sanitize arbitrary server errors or debug logs.
- **Authentication bypass on a cluster.** Anything that lets a caller act on
  a cluster without valid credentials, or with another tenant's credentials.
- **Cross-resource configuration.** A configuration that makes the provider
  create, modify, or delete a resource the caller has no rights to.

## What is not a vulnerability

These are documented modes with explicit warnings, not flaws:

- **Plaintext endpoints inside the cluster network.** The provider can talk
  to a control API over plain HTTP/gRPC inside a trusted cluster network.
  This documented mode carries the API key without transport encryption; the
  provider emits a runtime warning and `docs/index.md` describes the risk.
- **Secrets in Terraform state.** Secret-store values are marked `Sensitive`
  and Terraform stores them in state. The provider API key is sensitive
  provider configuration, not a resource-state attribute. `Sensitive` controls
  normal plan/output rendering, not arbitrary errors or debug logs. Encrypt
  state at rest; the provider cannot change how Terraform persists it.
