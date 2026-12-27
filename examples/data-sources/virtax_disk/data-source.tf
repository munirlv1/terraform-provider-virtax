data "virtax_disk" "boot" {
  id = "dsk_..."
}

output "boot_size" {
  value = data.virtax_disk.boot.size_bytes
}
