# Point + fork example

Captures a point of a running nginx machine, copies the point's boot disk, and
starts a second machine from that point. The second machine resumes from the
captured state (same nginx process and environment) on the same shared network.

```sh
terraform init   # not needed with dev_overrides (see the main README)
terraform apply
vx machine list
vx machine exec "$(terraform output -raw fork_id)" -- hostname
terraform destroy
```

If a machine from a previous run already exists in your state, destroy it
first; the example uses fixed names and cluster-local CIDR ranges.
