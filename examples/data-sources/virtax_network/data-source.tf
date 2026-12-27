data "virtax_network" "app" {
  name = "app"
}

output "app_cidr" {
  value = data.virtax_network.app.range
}
