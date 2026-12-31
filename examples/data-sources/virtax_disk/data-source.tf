terraform {
  required_version = ">= 1.5.0"
  required_providers {
    virtax = {
      source  = "munirlv1/virtax"
      version = ">= 0.4.6, < 0.5.0"
    }
  }
}

data "virtax_disk" "boot" {
  id = "dsk_..."
}

output "boot_size" {
  value = data.virtax_disk.boot.size_bytes
}
