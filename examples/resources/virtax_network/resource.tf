terraform {
  required_version = ">= 1.5.0"
  required_providers {
    virtax = {
      source  = "munirlv1/virtax"
      version = ">= 0.4.6, < 0.5.0"
    }
  }
}

resource "virtax_network" "app" {
  name  = "app"
  range = "10.71.0.0/24"

  labels = {
    env = "demo"
  }
  tags = ["terraform"]
}
