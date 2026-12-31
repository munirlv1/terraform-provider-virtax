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
  # memory_bytes defaults to 1 GiB, running defaults to true:
  # apply waits until the machine is actually running.

  labels = {
    app = "demo"
  }
}

output "machine_phase" {
  value = virtax_machine.web.phase
}

output "machine_ip" {
  value = virtax_machine.web.ip_address
}

output "machine_id" {
  value = virtax_machine.web.id
}
