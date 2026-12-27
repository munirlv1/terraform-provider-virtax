# Demo: network + disk + machine

A small demo stack: a network, an nginx boot disk, and a running microVM.
Applying it against the test cluster took around 19 seconds (mostly the
image fetch and the boot); the walkthrough video below runs 54 seconds.

```sh
terraform apply
terraform output machine_phase   # running
terraform output machine_ip
terraform output machine_id
vx machine list
vx machine exec "$(terraform output -raw machine_id)" -- uname -a
terraform destroy
```

`VIRTAX_API` and `VIRTAX_API_KEY` are read from the environment, the same as
`vx`. `VIRTAX_API=127.0.0.1` targets a control node on port 7400; use
`https://api.example.com` for an ingress endpoint.
