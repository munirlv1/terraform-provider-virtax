# Host example

`virtax_host` creates a DNS name routed to a machine's port. Creation waits
until the cluster says the name resolves and, for `mode = "tls"`, its
certificate is issued. A fresh cluster without a delegated DNS zone will create
the host but its `Host/Ready` call will stay open, so it is left commented out
in `main.tf` rather than presented as a one-command demo on a local cluster.

Uncomment the resource and set `hostname` once a zone is delegated (or once
you can point the name at the addresses the host reports).
