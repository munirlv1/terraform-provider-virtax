resource "virtax_secret_store" "app" {
  name = "app"
  secrets = {
    DB_PASSWORD = var.db_password # Sensitive; hidden in normal CLI rendering
    API_KEY     = var.api_key
  }
}
