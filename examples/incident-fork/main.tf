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

# FROM is cluster-specific: this stack points its public port at the range
# named below (see `vx range list`); every cluster names its own. Apply with
# -var="port_range=<your range>" or a tfvars file that sets it.
variable "port_range" {
  type        = string
  default     = "ports"
  description = "The cluster's public port range (vx range list)."
}

resource "virtax_network" "app" {
  name  = "incident-fork"
  range = "10.74.0.0/24"
}

# The "affected" boot disk and machine, as an incident response would find it.
resource "virtax_disk" "app" {
  name  = "incident-fork-app"
  image = "docker.io/library/nginx:1.29"
}

resource "virtax_machine" "app" {
  name       = "incident-fork-app"
  disk_id    = virtax_disk.app.id
  network_id = virtax_network.app.id
  cpus       = 1
  labels     = { app = "incident-fork", role = "affected" }
}

# The affected machine's exposure: an outsider port forwarded to its :80.
# Detach it (clear machine_id) to take the machine off the internet while the
# investigation runs; the port and its outside address stay allocated.
# The name is the one the data source below looks up: without it the cluster
# assigns a name of its own and the read finds nothing.
resource "virtax_public_port" "exposure" {
  name        = "incident-fork-exposure"
  range       = var.port_range
  protocol    = "tcp"
  machine_id  = virtax_machine.app.id
  net         = "net0"
  target_port = 80
  labels      = { app = "incident-fork", role = "exposure" }
}

# The exposure, read back from the cluster by name: this is what a responder's
# second, read-only configuration would use to CHECK the port while the
# investigation runs. It is a read, not a hand-off: do not re-point this port
# at the analysis fork — a compromised machine's fork holds the compromise,
# and publishing the fork on the affected machine's public address puts the
# captured state back on the internet. To serve something from the fork,
# detach the exposure (clear machine_id on the port) and give the fork its
# own port, if it needs one at all. depends_on defers the read to the apply
# that creates the port: a by-name lookup of an object this stack has yet to
# create would fail at plan time.
data "virtax_public_port" "exposure" {
  name       = "incident-fork-exposure"
  depends_on = [virtax_public_port.exposure]
}

# The forensic capture: freeze the affected machine's memory and disks, as
# close to "as found" as the responder manages. Capture happens once, when
# this resource is created.
resource "virtax_point" "evidence" {
  name       = "incident-fork-evidence"
  machine_id = virtax_machine.app.id
  labels     = { app = "incident-fork", role = "evidence" }
}

# The analysis fork's boot disk: a copy of the point's own (frozen) boot disk.
# From virtax 0.1.22 a fork only takes a boot disk that descends from the
# point's disk of the same name; a copy of the machine's live disk is refused.
resource "virtax_disk" "analysis_boot" {
  name    = "incident-fork-analysis-boot"
  copy_of = virtax_point.evidence.boot_disk
}

# The analysis machine: a fork of the evidence point. It carries on exactly
# where the captured machine was — same processes, same memory, same disk
# contents — so the incident can be examined without changing the evidence.
# Isolation is yours to add: this stack puts the fork on the affected
# machine's own network, so the fork shares the affected machine's network
# by default, and a captured compromise restarts with the fork. For a
# hostile capture, put the fork on its own network (its own virtax_network)
# and declare egress_rules: allow rules for what the analysis needs, ahead
# of a closing deny of 0.0.0.0/0. The rules are tried in order and traffic
# no rule matches is let out, so the closing deny is what keeps it from
# calling out or reaching the production network. (egress_all = false is
# deny-everything and cannot be combined with rules.)
resource "virtax_machine" "analysis" {
  name       = "incident-fork-analysis"
  point_id   = virtax_point.evidence.id
  disk_id    = virtax_disk.analysis_boot.id
  network_id = virtax_network.app.id
  labels     = { app = "incident-fork", role = "analysis" }
}

output "affected_machine_id" {
  value = virtax_machine.app.id
}

output "exposure_address" {
  value = "${virtax_public_port.exposure.address}:${virtax_public_port.exposure.port}"
}

output "exposure_data_source_id" {
  value = data.virtax_public_port.exposure.id
}

output "evidence_point_id" {
  value = virtax_point.evidence.id
}

output "analysis_machine_id" {
  value = virtax_machine.analysis.id
}

output "analysis_ip" {
  value = virtax_machine.analysis.ip_address
}
