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

resource "virtax_network" "app" {
  name  = "migration-dry-run"
  range = "10.73.0.0/24"
}

# The "production" boot disk and machine the migration would touch.
resource "virtax_disk" "app" {
  name  = "migration-dry-run-app"
  image = "docker.io/library/nginx:1.29"
}

resource "virtax_machine" "app" {
  name       = "migration-dry-run-app"
  disk_id    = virtax_disk.app.id
  network_id = virtax_network.app.id
  cpus       = 1
  labels     = { app = "migration-dry-run", role = "prod" }
}

# The capture: freeze the app machine's memory and disks at one instant,
# before any migration step. Capture happens once, when this resource is
# created; later applies only read it back.
resource "virtax_point" "before" {
  name       = "migration-dry-run-before"
  machine_id = virtax_machine.app.id
  labels     = { app = "migration-dry-run", role = "capture" }
}

# The fork's boot disk: a copy of the point's own (frozen) boot disk. From
# virtax 0.1.22 a fork only takes a boot disk that descends from the point's
# disk of the same name; a copy of the machine's live disk is refused.
resource "virtax_disk" "dry_run_boot" {
  name    = "migration-dry-run-boot"
  copy_of = virtax_point.before.boot_disk
}

# The dry-run machine: a fork of the point. It carries on where the captured
# machine was — same image, same captured memory — under a different name and
# address, so migration steps can be rehearsed on it without touching the app
# machine. This stack puts the fork on the same network as the app
# machine; that is the
# point of a dry run (real requests, real services). If the migration steps
# must not reach production services while rehearsing, give the fork its own
# network and egress_rules — allow rules for what the rehearsal needs, ahead
# of a closing deny of 0.0.0.0/0 (egress_all = false is deny-everything and
# cannot be combined with rules) — instead of assuming isolation this stack
# does not provide.
resource "virtax_machine" "dry_run" {
  name       = "migration-dry-run-fork"
  point_id   = virtax_point.before.id
  disk_id    = virtax_disk.dry_run_boot.id
  network_id = virtax_network.app.id
  labels     = { app = "migration-dry-run", role = "dry-run" }
}

# What the fork was made from, read back from the cluster by name.
# depends_on defers the read to the apply that creates the point: a by-name
# lookup of an object this stack has yet to create would fail at plan time.
data "virtax_point" "before" {
  name       = "migration-dry-run-before"
  depends_on = [virtax_point.before]
}

output "app_machine_id" {
  value = virtax_machine.app.id
}

output "app_ip" {
  value = virtax_machine.app.ip_address
}

output "point_id" {
  value = virtax_point.before.id
}

output "point_data_source_id" {
  value = data.virtax_point.before.id
}

output "dry_run_machine_id" {
  value = virtax_machine.dry_run.id
}

output "dry_run_ip" {
  value = virtax_machine.dry_run.ip_address
}
