data "virtax_public_port" "web" {
  name = "web"
}

output "web_address" {
  value = "${data.virtax_public_port.web.address}:${data.virtax_public_port.web.port}"
}
