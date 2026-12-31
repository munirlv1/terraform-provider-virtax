---
page_title: "virtax Provider"
description: |-
  Manage virtax networks, disks, microVMs, points, hosts, public ports, secret stores, registry credentials, SSH keys, proven changes, and net-device egress through a virtax cluster's control API.
---

# virtax Provider

The virtax provider manages resources on a running [virtax](https://github.com/boxd-sh/virtax)
cluster through its gRPC control API. It supports networks, disks, OCI/EFI
machines, point/fork snapshots, DNS hosts, public ports, net-device egress
rules, secret stores, registry credentials, and SSH keys at a gateway, plus
read-only data sources for existing objects. `virtax_proven_change` proves a
machine change on forks of the machine and promotes it to production only
after a human approves the proven script.

## Example Usage

```terraform
terraform {
  required_version = ">= 1.5.0"
  required_providers {
    virtax = {
      source  = "munirlv1/virtax"
      version = ">= 0.4.6, < 0.5.0"
    }
  }
}

# Endpoint and API key default to VIRTAX_API and VIRTAX_API_KEY,
# the same environment variables `vx` reads.
provider "virtax" {}

resource "virtax_network" "demo" {
  name  = "demo"
  range = "10.70.0.0/24"
}

resource "virtax_disk" "nginx" {
  name  = "nginx-boot"
  image = "docker.io/library/nginx:1.29"
}

resource "virtax_machine" "web" {
  name       = "web"
  disk_id    = virtax_disk.nginx.id
  network_id = virtax_network.demo.id
  cpus       = 1
  labels     = { app = "demo" }
}

output "machine_phase" {
  value = virtax_machine.web.phase
}

output "machine_ip" {
  value = virtax_machine.web.ip_address
}
```

## Schema

### Optional

- `endpoint` (String) Cluster API address, as `vx` takes it: `https://api.example.com` for TLS on 443 through an ingress node, `https://host:port` for TLS on another port, a bare host or IP for plain gRPC on 7400, or `host:port`. Defaults to the `VIRTAX_API` environment variable. A non-`https://` endpoint travels unencrypted (API key included, so usable only on a trusted network); the provider warns when it is not `https://`.
- `api_key` (String, Sensitive) API key secret (`vx key create`). When non-empty, it is sent as a Bearer token on API calls. Defaults to the `VIRTAX_API_KEY` environment variable; whether an empty key is accepted depends on the cluster. The provider warns when both are empty, so a variable that did not reach Terraform is caught before every call fails with an auth error.
- `ca_cert_file` (String) PEM CA bundle used to verify an `https://` endpoint whose certificate comes from the cluster's own CA (`.virtax-state/ca.pem` beside `cluster.toml`). It is ignored on a non-`https://` endpoint; the provider warns when that is the case.
- `require_tls` (Boolean) Refuse to run against a non-`https://` endpoint: set `true` in production so a plaintext endpoint fails configuration instead of sending the API key unencrypted. Defaults to `false`.
- `wait_timeout_seconds` (Number) How long create/update waits for a disk, point, or host to become ready, and for a machine to reach its phase. Default `600`; `0` also means `600`, not "no wait".
- `call_timeout_seconds` (Number) How long one unary RPC may take when the call carries no deadline of its own: a node that accepts a Get, Create, Update or Delete and never answers fails that call instead of hanging the apply. Default `300`; `0` also means `300`. Raise it when a large disk create or capture legitimately needs longer.

Every unary RPC also carries its own deadline: the call's context deadline
when one is set (the wait paths set theirs from `wait_timeout_seconds`),
this timeout otherwise, with `call_timeout_seconds` supplying it. A cluster
node that accepts a call and never answers fails that call instead of
hanging the apply.
