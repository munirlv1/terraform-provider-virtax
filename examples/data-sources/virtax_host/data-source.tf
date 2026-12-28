data "virtax_host" "app" {
  name = "app"
}

output "app_hostname" {
  value = data.virtax_host.app.hostname
}

output "app_ready" {
  value = data.virtax_host.app.ready
}
