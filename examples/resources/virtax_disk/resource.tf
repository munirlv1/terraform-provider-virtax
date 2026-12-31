terraform {
  required_version = ">= 1.5.0"
  required_providers {
    virtax = {
      source  = "munirlv1/virtax"
      version = ">= 0.4.6, < 0.5.0"
    }
  }
}

# Boot disk from an OCI image
resource "virtax_disk" "nginx" {
  name  = "nginx-boot"
  image = "docker.io/library/nginx:1.29"
}

# Empty disk, grown in place
resource "virtax_disk" "data" {
  name       = "data"
  size_bytes = 10737418240
}

# Copy of another disk
resource "virtax_disk" "fork_boot" {
  name    = "fork-boot"
  copy_of = virtax_disk.nginx.id
}
