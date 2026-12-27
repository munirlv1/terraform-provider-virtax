resource "virtax_secret_store" "app" {
  name = "app"
  secrets = {
    DB_PASSWORD = var.db_password # Sensitive; never appears in plan output
    API_KEY     = var.api_key
  }
}
