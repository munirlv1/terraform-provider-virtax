terraform {
  required_version = ">= 1.5.0"
  required_providers {
    virtax = {
      source  = "munirlv1/virtax"
      version = ">= 0.4.6, < 0.5.0"
    }
  }
}

provider "virtax" {}

variable "hostname" {
  type        = string
  default     = "app.example.com"
  description = "A name managed by the cluster's DNS zone, or one you point at the host's DNS addresses yourself. Only read by the commented-out host resource below."
}

# Route the hostname to a machine's port. Creating a host waits for the name to
# resolve and, in TLS mode, for its certificate, so the cluster needs a hosted
# zone (or you must point the name at the address the host reports).
#
# resource "virtax_host" "app" {
#   hostname   = var.hostname
#   machine_id = "mch_..."
#   port       = 80
#   mode       = "http"
#   wakes      = true
# }
