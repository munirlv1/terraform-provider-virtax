---
page_title: "virtax_network Resource - virtax"
subcategory: "Networking"
description: |-
  A virtax network machines attach net devices to.
---

# virtax_network

A virtax network machines attach net devices to.

## Example Usage

```terraform
resource "virtax_network" "app" {
  name  = "app"
  range = "10.71.0.0/24"

  labels = {
    env = "demo"
  }
  tags = ["terraform"]
}
```

## Schema

### Optional

- `name` (String) Name of the network. The cluster assigns one when omitted.
- `range` (String) IPv4 block (address/prefix, e.g. `10.30.0.0/24`) net devices on this network are addressed from. When omitted the cluster picks addresses itself. Fixed at creation; changing it forces replacement.
- `labels` (Map of String) Labels as key/value pairs.
- `tags` (List of String) Tags.

### Read-Only

- `id` (String) Network ID, e.g. `net_…`.

## Import

Import a network by ID or by name:

```shell
terraform import virtax_network.app net_...
terraform import virtax_network.app demo
```

A name shared by more than one network is refused; use the ID.
