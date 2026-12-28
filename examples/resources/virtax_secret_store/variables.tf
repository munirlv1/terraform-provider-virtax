# The example's secret values, declared as sensitive input variables to hide
# them in normal CLI rendering. This does not prevent storage in Terraform
# state or tfvars files. `terraform validate` runs without them; a plan or
# apply reads them from the environment or a tfvars file:
#   terraform plan -var db_password=... -var api_key=...
variable "db_password" {
  type      = string
  sensitive = true
}

variable "api_key" {
  type      = string
  sensitive = true
}
