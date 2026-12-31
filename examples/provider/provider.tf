# Provider configuration, as the per-resource examples assume it.
# Endpoint and API key default to VIRTAX_API and VIRTAX_API_KEY,
# the same environment variables `vx` reads.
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
