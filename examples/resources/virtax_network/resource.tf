resource "virtax_network" "app" {
  name  = "app"
  range = "10.71.0.0/24"

  labels = {
    env = "demo"
  }
  tags = ["terraform"]
}
