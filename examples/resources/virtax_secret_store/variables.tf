# The example's secret values, declared as sensitive input variables so no
# secret value is written into this folder. `terraform validate` runs without
# them; a plan or apply reads them from the environment or a tfvars file:
#   terraform plan -var db_password=... -var api_key=...
variable "db_password" {
  type      = string
  sensitive = true
}

variable "api_key" {
  type      = string
  sensitive = true
}
