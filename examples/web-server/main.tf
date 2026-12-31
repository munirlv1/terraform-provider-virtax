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

# A public port range on this cluster is named "ports" (see `vx range list`).
# FROM is cluster-specific: this stack points its public port at the range
# named below (see `vx range list`); every cluster names its own. Apply with
# -var="port_range=<your range>" or a tfvars file that sets it.
variable "port_range" {
  type    = string
  default = "ports"
}

resource "virtax_network" "app" {
  name  = "web-server"
  range = "10.72.0.0/24"
}

# The web boot disk: nginx serving on 80.
resource "virtax_disk" "nginx" {
  name  = "web-server-nginx"
  image = "docker.io/library/nginx:1.29"
}

# The web machine the public port points at.
resource "virtax_machine" "web" {
  name       = "web-server"
  disk_id    = virtax_disk.nginx.id
  network_id = virtax_network.app.id
  cpus       = 1
  labels     = { app = "web-server", role = "web" }
}

# Put it on the internet: an outsider port forwarded to the machine's :80.
resource "virtax_public_port" "web" {
  range       = var.port_range
  protocol    = "tcp"
  machine_id  = virtax_machine.web.id
  net         = "net0"
  target_port = 80
}

# A point captured before a simulated upgrade. Pointing at the running web
# machine freezes its memory and disks; the fork below starts from that state.
resource "virtax_point" "before_upgrade" {
  name       = "web-server-before-upgrade"
  machine_id = virtax_machine.web.id
}

# A fork boots from the point on the same shared network: same nginx and
# captured state, with its own address. Copy the point's own (frozen)
# boot disk first: from 0.1.22 a fork only takes a boot disk that descends
# from the point's disk, and a copy of the machine's live disk carries
# writes the capture does not hold.
resource "virtax_disk" "fork_boot" {
  name    = "web-server-fork-boot"
  copy_of = virtax_point.before_upgrade.boot_disk
}

resource "virtax_machine" "fork" {
  name       = "web-server-fork"
  point_id   = virtax_point.before_upgrade.id
  disk_id    = virtax_disk.fork_boot.id
  network_id = virtax_network.app.id
  labels     = { app = "web-server", role = "fork" }
}

output "web_machine_id" {
  value = virtax_machine.web.id
}

output "web_ip" {
  value = virtax_machine.web.ip_address
}

output "public_address" {
  value = "${virtax_public_port.web.address}:${virtax_public_port.web.port}"
}

output "fork_machine_id" {
  value = virtax_machine.fork.id
}

output "point_id" {
  value = virtax_point.before_upgrade.id
}
