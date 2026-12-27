#!/usr/bin/env bash
# Import by id or by name. A name shared by more than one network is
# refused; use the id.
terraform import virtax_network.app net_...
terraform import virtax_network.app demo
