# The machine to capture must exist. Capture happens once, at create.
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
