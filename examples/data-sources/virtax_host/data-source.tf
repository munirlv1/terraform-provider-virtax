terraform {
  required_version = ">= 1.5.0"
  required_providers {
    virtax = {
      source  = "munirlv1/virtax"
      version = ">= 0.4.6, < 0.5.0"
    }
  }
}

data "virtax_host" "app" {
  name = "app"
}

output "app_hostname" {
  value = data.virtax_host.app.hostname
}

output "app_ready" {
  value = data.virtax_host.app.ready
}
