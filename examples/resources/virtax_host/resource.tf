terraform {
  required_version = ">= 1.5.0"
  required_providers {
    virtax = {
      source  = "munirlv1/virtax"
      version = ">= 0.4.6, < 0.5.0"
    }
  }
}

# The machine to route to must exist. Its ids are placeholders: give real
# ones (from your cluster) to apply, validate alone passes without.
resource "virtax_machine" "web" {
  name       = "web"
  disk_id    = "dsk_..."
  network_id = "net_..."
}

resource "virtax_host" "app" {
  hostname   = "app.example.com"
  machine_id = virtax_machine.web.id
  port       = 80
  mode       = "http"
  wakes      = true
}
