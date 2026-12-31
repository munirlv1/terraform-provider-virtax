terraform {
  required_version = ">= 1.5.0"
  required_providers {
    virtax = {
      source  = "munirlv1/virtax"
      version = ">= 0.4.0"
    }
  }
}

resource "virtax_ssh_key" "deploy" {
  gateway_id = "gtw_..."
  public_key = file(pathexpand("~/.ssh/id_ed25519.pub"))
  users      = ["ubuntu"]
  name       = "deploy"
}
