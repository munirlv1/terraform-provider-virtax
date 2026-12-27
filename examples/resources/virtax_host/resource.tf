# The machine to route to must exist.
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
