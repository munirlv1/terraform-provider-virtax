terraform {
  required_version = ">= 1.5.0"
  required_providers {
    virtax = {
      source  = "munirlv1/virtax"
      version = ">= 0.4.6, < 0.5.0"
    }
  }
}

data "virtax_point" "snap" {
  name = "before-upgrade"
}

output "snap_machine" {
  value = data.virtax_point.snap.machine_id
}
