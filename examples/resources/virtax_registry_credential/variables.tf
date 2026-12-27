# The example's secret value, declared as a sensitive input variable so no
# secret value is written into this folder. `terraform validate` runs without
# it; a plan or apply reads it from the environment or a tfvars file:
#   terraform plan -var api_key=...
variable "api_key" {
  type      = string
  sensitive = true
}
