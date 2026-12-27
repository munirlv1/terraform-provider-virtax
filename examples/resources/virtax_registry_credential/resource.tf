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
