terraform {
  required_version = ">= 1.5.0"
  required_providers {
    virtax = {
      source  = "munirlv1/virtax"
      version = ">= 0.4.6, < 0.5.0"
    }
  }
}

data "virtax_network" "app" {
  name = "app"
}

output "app_cidr" {
  value = data.virtax_network.app.range
}
