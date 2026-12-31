terraform {
  required_version = ">= 1.5.0"
  required_providers {
    virtax = {
      source  = "munirlv1/virtax"
      version = ">= 0.4.6, < 0.5.0"
    }
  }
}

# The machine to route to must exist. The port range name comes from
# `vx range list`. The machine's ids are placeholders: give real ones
# (from your cluster) to apply, validate alone passes without.
resource "virtax_machine" "web" {
  name       = "web"
  disk_id    = "dsk_..."
  network_id = "net_..."
}

resource "virtax_public_port" "http" {
  name        = "web"
  range       = "ports"
  protocol    = "tcp"
  machine_id  = virtax_machine.web.id
  net         = "net0"
  target_port = 80

  # Optional: restrict who may reach the port. Empty allows everyone.
  from = ["203.0.113.0/24"]

  labels = { service = "web" }
}
