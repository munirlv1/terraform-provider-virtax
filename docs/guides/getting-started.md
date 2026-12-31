---
page_title: "Getting started with the virtax provider"
subcategory: "Guides"
description: |-
  Set up the provider, create a network, a disk, and a machine, and take your first look at state and drift.
---

# Getting started

The provider manages resources on a running [virtax](https://github.com/boxd-sh/virtax)
cluster through its gRPC control API. It does not install or bootstrap a
cluster — that is `virtaxinstall`'s job. You need a cluster you can reach and
an API key (`vx key create`, or the operator key), and Terraform 1.5+.

## Configure the provider

```terraform
terraform {
  required_providers {
    virtax = {
      source = "munirlv1/virtax"
    }
  }
}

# Endpoint and API key default to VIRTAX_API and VIRTAX_API_KEY,
# the same environment variables `vx` reads.
provider "virtax" {}
```

Export the same variables `vx` uses, then init and apply:

```sh
export VIRTAX_API=127.0.0.1        # bare host/IP = gRPC :7400; or https://api.example.com
export VIRTAX_API_KEY=...          # from `vx key create` or the operator key
terraform init && terraform apply
```

`endpoint` and `api_key` can also be set as provider attributes. An endpoint
that is not `https://` travels unencrypted (API key included), which is normal
inside the cluster network; the provider warns on every plaintext endpoint,
in or out of the cluster network.

## State before your first apply

Terraform state is the provider's only record of what it made — and it holds
everything the configuration holds, **including the API key's cousins: any
secret value you pass as an attribute**. Three things to set up before the
first apply, in this order:

1. **Remote backend.** Store state where it survives your laptop and is
   shared with whoever else applies:

   ```terraform
   terraform {
     backend "s3" { /* or any backend you run */ }
   }
   ```

2. **State locking.** Pick a backend that locks (S3 with DynamoDB, Postgres,
   Consul, …): two concurrent applies on an unlocked state race each other's
   RPCs and can leave half-made objects.
3. **Keep secrets out of a stolen `.tfstate`.** Terraform itself has no
   built-in state encryption: pick a backend that encrypts at rest (S3 with
   SSE-KMS and a bucket policy that is not world-readable), a wrapper that
   encrypts the state file, or OpenTofu's built-in state encryption if you
   are on OpenTofu. Whatever holds the state (a bucket, a database) must not
   be world-readable.

The API key itself never enters state — it travels in the provider's
environment — but secret **values you configure on resources** do.

## Create a first machine

A machine boots from a disk; a disk can be made from an OCI image; a machine
attaches to a network to be addressed. Creation waits until the cluster
reports the machine `running`:

```terraform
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
}

output "machine_ip" { value = virtax_machine.web.ip_address }
output "machine_phase" { value = virtax_machine.web.phase }
```

```sh
terraform apply
# The machine's IP lives on the cluster's network: reach it from there, or
# route a public port to it with the public_port example. From elsewhere the
# curl below just hangs.
curl http://$(terraform output -raw machine_ip)
```

The same example lives in [`examples/demo`](https://github.com/munirlv1/terraform-provider-virtax/tree/main/examples/demo).

## Troubleshooting

- **`host not ready` on machine create.** The worker node the scheduler
  picked has not joined. Re-run apply when `vx host list` shows the host
  ready; the machine create is not charged for the failed attempt.
- **`range exhausted`.** The network's `range` has no free address for the
  new machine. Widen the range (a replacement — plan carefully) or remove
  machines holding addresses.
- **`doubtful point refused`.** The cluster cannot vouch for what the point
  holds (its machine was lost while the point was being made). Points and
  forks explains what doubtful means and what a fresh capture costs — see
  [points-and-forks](./points-and-forks.md).
- **`acquire state lock`.** Another apply (or a crashed one) holds the lock.
  `terraform force-unlock <lock-id>` after confirming nothing else applies.
- **`endpoint`/TLS errors.** A `https://` endpoint needs a certificate the
  provider trusts: set `ca_cert_file` to the cluster's CA in the provider
  block (the PEM at `.virtax-state/ca.pem` beside `cluster.toml`), or use
  the bare host form inside the cluster network (plaintext, warned).


## Read what apply did

- `terraform state list` — every object the provider made: one network, one
  disk, one machine.
- `terraform plan` — right after an apply this shows no changes. Change
  something on the cluster out of band (stop the machine with `vx`, for
  example) and the plan shows the drift; apply puts it back.
- `terraform destroy` — stops and removes the machine, then the disk and
  network.

## Change things Terraform's way

- **Resize.** Change `cpus` or `memory_bytes` and the machine is resized in
  place — no destroy. Growth is capped by `max_cpus` / `max_memory_bytes`,
  fixed at create.
- **Start and stop.** Set `running = false` to stop a running machine; set it
  back to start it, with apply waiting for the phase. This boolean is not a
  complete phase enum: a settled paused or hibernated machine also reads as
  `false` and is preserved by unrelated updates. A confirmed resize attempts to
  restore that phase after a fresh read; an ambiguous phase failure instead
  retains last-known state without a competing restoration RPC.
- **Rename.** Most resources take a `name`; renaming updates the cluster
  object in place.

## Existing objects

Bring objects made outside Terraform under management with
`terraform import` — by id, and for several resources by name:

```sh
terraform import virtax_machine.web mch_...
terraform import virtax_network.demo demo
```

Per-resource import formats are in each
[`docs/resources/`](https://github.com/munirlv1/terraform-provider-virtax/tree/main/docs/resources)
page. To just read an existing object without managing it, use a data source:

```terraform
data "virtax_machine" "web" {
  name = "web"
}
```

## Where to go next

- [Points and forks](./points-and-forks.md) — capture a machine and fork
  clones from the capture.
- The example stacks under
  [`examples/`](https://github.com/munirlv1/terraform-provider-virtax/tree/main/examples):
  `demo`, `web-server` (public port + point + fork), `point-fork`, and
  `host`.
