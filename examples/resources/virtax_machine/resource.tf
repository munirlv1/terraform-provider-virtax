terraform {
  required_version = ">= 1.5.0"
  required_providers {
    virtax = {
      source  = "munirlv1/virtax"
      version = ">= 0.4.6, < 0.5.0"
    }
  }
}

resource "virtax_network" "demo" {
  name  = "demo"
  range = "10.70.0.0/24"
}

resource "virtax_disk" "nginx" {
  name  = "nginx-boot"
  image = "docker.io/library/nginx:1.29"
}

resource "virtax_machine" "web" {
  name       = "web"
  disk_id    = virtax_disk.nginx.id
  network_id = virtax_network.demo.id
  cpus       = 1
  labels     = { app = "demo" }

  # NOT an allowlist on its own: rules are tried in order and traffic no rule
  # matches is LET OUT. These two rules deny SMTP and pin inside traffic, but
  # everything else still leaves. For a machine that may reach only what it
  # needs, end the list with a deny to 0.0.0.0/0 (egress_all cannot be set
  # beside rules, and egress_all = false on its own is deny-everything).
  egress_rules = [
    {
      action   = "deny"
      to       = "0.0.0.0/0"
      protocol = "tcp"
      ports    = ["25"]
    },
    {
      action   = "allow"
      to       = "10.0.0.0/8"
      protocol = "tcp"
      ports    = ["80", "443", "8000-8099"]
    },
  ]
}
