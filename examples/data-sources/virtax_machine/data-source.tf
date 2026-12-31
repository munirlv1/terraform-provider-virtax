terraform {
  required_version = ">= 1.5.0"
  required_providers {
    virtax = {
      source  = "munirlv1/virtax"
      version = ">= 0.4.6, < 0.5.0"
    }
  }
}

data "virtax_machine" "web" {
  name = "web"
}

output "web_ip" {
  value = data.virtax_machine.web.ip_address
}

output "web_phase" {
  value = data.virtax_machine.web.phase
}
