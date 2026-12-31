terraform {
  required_version = ">= 1.5.0"
  required_providers {
    virtax = {
      source  = "munirlv1/virtax"
      version = ">= 0.4.6, < 0.5.0"
    }
  }
}

data "virtax_public_port" "web" {
  name = "web"
}

output "web_address" {
  value = "${data.virtax_public_port.web.address}:${data.virtax_public_port.web.port}"
}
