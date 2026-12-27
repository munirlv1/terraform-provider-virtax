data "virtax_machine" "web" {
  name = "web"
}

output "web_ip" {
  value = data.virtax_machine.web.ip_address
}

output "web_phase" {
  value = data.virtax_machine.web.phase
}
