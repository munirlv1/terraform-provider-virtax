# The example's secret value, declared as a sensitive input variable to hide
# it in normal CLI rendering. This does not prevent storage in Terraform state
# or tfvars files. `terraform validate` runs without it; a plan or apply reads
# it from the environment or a tfvars file:
#   terraform plan -var api_key=...
variable "api_key" {
  type      = string
  sensitive = true
}
