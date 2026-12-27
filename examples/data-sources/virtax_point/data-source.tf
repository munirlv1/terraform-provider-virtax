data "virtax_point" "snap" {
  name = "before-upgrade"
}

output "snap_machine" {
  value = data.virtax_point.snap.machine_id
}
