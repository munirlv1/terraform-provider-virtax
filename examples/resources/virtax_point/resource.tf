terraform {
  required_version = ">= 1.5.0"
  required_providers {
    virtax = {
      source  = "munirlv1/virtax"
      version = ">= 0.4.6, < 0.5.0"
    }
  }
}

# The machine to capture must exist. Capture happens once, at create. Its
# ids are placeholders: give real ones (from your cluster) to apply,
# validate alone passes without.
resource "virtax_machine" "web" {
  name       = "web"
  disk_id    = "dsk_..."
  network_id = "net_..."
}

resource "virtax_point" "snap" {
  name       = "before-upgrade"
  machine_id = virtax_machine.web.id
  labels     = { purpose = "rollback" }
}
