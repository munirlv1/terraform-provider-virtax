terraform {
  required_version = ">= 1.5.0"
  required_providers {
    virtax = {
      source  = "munirlv1/virtax"
      version = ">= 0.4.6, < 0.5.0"
    }
  }
}

# Endpoint and key come from VIRTAX_API / VIRTAX_API_KEY, as with vx.
provider "virtax" {}

variable "pr" {
  type        = string
  description = "The pull request number this preview environment is for. Part of every name and label."
  default     = "0"
}

locals {
  pr     = var.pr
  prefix = "pr-${local.pr}"
  labels = { app = "pr-preview", pr = local.pr }
}

resource "virtax_network" "app" {
  name   = "${local.prefix}-net"
  range  = "10.75.0.0/24"
  labels = local.labels
}

# The preview build's boot disk: whatever image the PR ships. Changing the
# image replaces the disk, and the machine with it — a fresh preview build.
resource "virtax_disk" "preview" {
  name   = "${local.prefix}-boot"
  image  = "docker.io/library/nginx:1.29"
  labels = local.labels
}

resource "virtax_machine" "preview" {
  name       = "${local.prefix}-app"
  disk_id    = virtax_disk.preview.id
  network_id = virtax_network.app.id
  cpus       = 1
  labels     = local.labels
}

# The reviewer's address to the preview: an outsider port forwarded to the
# machine's :80. The address:port in the output is what goes in the PR comment.
# The name is the one the data source below looks up: without it the cluster
# assigns a name of its own and the read finds nothing.
resource "virtax_public_port" "preview" {
  name        = "${local.prefix}-preview"
  range       = var.port_range
  protocol    = "tcp"
  machine_id  = virtax_machine.preview.id
  net         = "net0"
  target_port = 80
  labels      = local.labels
}

# FROM is cluster-specific: this stack points its public port at the range
# named below (see `vx range list`); every cluster names its own. Apply with
# -var="port_range=<your range>" or a tfvars file that sets it.
variable "port_range" {
  type        = string
  default     = "ports"
  description = "The cluster's public port range (vx range list)."
}

# A capture of the PR's known-good build, taken when this configuration
# first applied. A point is captured once; later applies only read it back,
# so this stays the build's baseline even as newer preview builds replace
# the disk and machine above.
resource "virtax_point" "known_good" {
  name       = "${local.prefix}-known-good"
  machine_id = virtax_machine.preview.id
  labels     = local.labels
}

# Copy the baseline's frozen boot disk...
resource "virtax_disk" "baseline_boot" {
  name    = "${local.prefix}-baseline-boot"
  copy_of = virtax_point.known_good.boot_disk
  labels  = local.labels
}

# ...and fork the baseline machine, for comparing a fresh build against the
# one the reviewers last approved.
resource "virtax_machine" "baseline" {
  name       = "${local.prefix}-baseline"
  point_id   = virtax_point.known_good.id
  disk_id    = virtax_disk.baseline_boot.id
  network_id = virtax_network.app.id
  labels     = local.labels
}

# The baseline fork, read back from the cluster by name: what a CI job's
# read-only configuration uses to find the baseline without managing the
# point in that stack. depends_on defers the read to the apply that creates
# the point: a by-name lookup of an object this stack has yet to create
# would fail at plan time.
data "virtax_point" "known_good" {
  name       = "${local.prefix}-known-good"
  depends_on = [virtax_point.known_good]
}

# The reviewer's port, read back from the cluster by name: a CI job can check
# where the preview's exposure points (or whether it was detached) without
# managing the port in that stack.
data "virtax_public_port" "preview" {
  name       = "${local.prefix}-preview"
  depends_on = [virtax_public_port.preview]
}

output "preview_machine_id" {
  value = virtax_machine.preview.id
}

output "preview_url" {
  value = "${virtax_public_port.preview.address}:${virtax_public_port.preview.port}"
}

output "baseline_machine_id" {
  value = virtax_machine.baseline.id
}

output "baseline_point_id" {
  value = data.virtax_point.known_good.id
}

output "baseline_port_data_source_id" {
  value = data.virtax_public_port.preview.id
}
