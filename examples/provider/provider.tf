# Provider configuration, as the per-resource examples assume it.
# Endpoint and API key default to VIRTAX_API and VIRTAX_API_KEY,
# the same environment variables `vx` reads.
terraform {
  required_providers {
    virtax = {
      source = "munirlv1/virtax"
    }
  }
}

provider "virtax" {}
