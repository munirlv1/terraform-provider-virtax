terraform {
  required_version = ">= 1.5.0"
  required_providers {
    virtax = {
      source  = "munirlv1/virtax"
      version = ">= 0.4.6, < 0.5.0"
    }
  }
}

# The public key material itself, not a file() call: the snippet must stay
# valid on any machine that validates it (a file() here makes terraform
# validate depend on ~/.ssh/id_ed25519.pub existing on the validating host).
# This is a placeholder key — replace it with your own public key before
# applying; and never a private key, which the schema refuses.
resource "virtax_ssh_key" "deploy" {
  gateway_id = "gtw_..."
  public_key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFkHtcPEaCWOZkHX3zEbj0s3xE2gy4wHdH5eWhTpamEU snippet-example"
  users      = ["ubuntu"]
  name       = "deploy"
}
