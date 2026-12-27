# Web server example

An nginx machine on the internet behind a virtax public port, with a point
captured *before* a simulated upgrade and a fork booted from it.

```
provider ── network "web-server" (10.72.0.0/24)
         ├─ disk    "web-server-nginx"   (nginx:1.29)
         ├─ machine "web-server"         boot: nginx disk, net0 on the network
         ├─ public_port "web"            range "ports" ──► web machine :80
         ├─ point   "web-server-before-upgrade"   captured from the web machine
         ├─ disk    "web-server-fork-boot"        copy of the point's boot disk
         └─ machine "web-server-fork"    fork: the point + the copied disk
```

The web machine is reachable from outside at `public_address` (an address:port
from the cluster's `ports` range, forwarded to the machine's port 80). The
point freezes the web machine's memory and disks at one instant; the fork
starts from exactly that state, so it carries on where the captured machine
was — here, before the "upgrade".

## Run it

`terraform init` is not needed with `dev_overrides`, which is how the main
README sets up a local build; with a registry-installed provider, run
`terraform init` first.

```sh
export VIRTAX_API=…          # e.g. 127.0.0.1 for a cluster on this host
export VIRTAX_API_KEY=…      # vx key create
export TF_CLI_CONFIG_FILE=…  # a dev_overrides config that points at the built provider

terraform apply
terraform output -raw public_address     # address:port to curl
terraform output -raw web_machine_id     # vx machine exec <id> -- curl -s http://127.0.0.1
terraform output -raw fork_machine_id    # the fork, booted from the point

terraform destroy
```

## Verify with vx

```sh
vx machine exec "$(terraform output -raw web_machine_id)" -- curl -s http://127.0.0.1
vx port list
vx point list
vx machine exec "$(terraform output -raw fork_machine_id)" -- hostname
```

To simulate an upgrade: capture the point *before* you change
`virtax_disk.nginx.image` (or the machine's command); the fork keeps the old
state because it boots from the point, while the web machine moves on.
