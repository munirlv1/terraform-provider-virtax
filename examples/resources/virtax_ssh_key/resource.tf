resource "virtax_ssh_key" "deploy" {
  gateway_id = "gtw_..."
  public_key = file(pathexpand("~/.ssh/id_ed25519.pub"))
  users      = ["ubuntu"]
  name       = "deploy"
}
