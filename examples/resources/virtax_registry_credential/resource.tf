terraform {
  required_version = ">= 1.5.0"
  required_providers {
    virtax = {
      source  = "munirlv1/virtax"
      version = ">= 0.4.6, < 0.5.0"
    }
  }
}

# The store holding the registry password must exist.
resource "virtax_secret_store" "app" {
  name    = "app"
  secrets = { API_KEY = var.api_key }
}

resource "virtax_registry_credential" "ghcr" {
  registry     = "ghcr.io"
  username     = "ci"
  secret_store = virtax_secret_store.app.id
  secret_name  = "API_KEY"
  name         = "ghcr-pull"
}
