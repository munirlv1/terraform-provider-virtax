terraform {
  required_version = ">= 1.5.0"
  required_providers {
    virtax = {
      source  = "munirlv1/virtax"
      version = ">= 0.4.6, < 0.5.0"
    }
  }
}

provider "virtax" {}

resource "virtax_network" "app" {
  name  = "point-fork"
  range = "10.71.0.0/24"
}

resource "virtax_disk" "base" {
  name  = "point-fork-base"
  image = "docker.io/library/nginx:1.29"
}

resource "virtax_machine" "base" {
  name       = "base"
  disk_id    = virtax_disk.base.id
  network_id = virtax_network.app.id
  labels     = { role = "base" }
}

resource "virtax_point" "snap" {
  name       = "base-running"
  machine_id = virtax_machine.base.id
  labels     = { role = "snapshot" }
}

resource "virtax_disk" "fork_boot" {
  name    = "fork-boot"
  copy_of = virtax_point.snap.boot_disk
}

resource "virtax_machine" "fork" {
  name       = "fork"
  point_id   = virtax_point.snap.id
  disk_id    = virtax_disk.fork_boot.id
  network_id = virtax_network.app.id
  labels     = { role = "fork" }
}

output "base_ip" {
  value = virtax_machine.base.ip_address
}

output "fork_ip" {
  value = virtax_machine.fork.ip_address
}

output "point_id" {
  value = virtax_point.snap.id
}

output "fork_phase" {
  value = virtax_machine.fork.phase
}

output "fork_id" {
  value = virtax_machine.fork.id
}

output "base_id" {
  value = virtax_machine.base.id
}
