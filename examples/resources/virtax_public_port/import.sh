#!/usr/bin/env bash
# Import by id or by name. A name shared by more than one public port is
# refused; use the id. The example does not set a name, so the cluster
# assigns one: import by the id, or by a name you have given it.
terraform import virtax_public_port.http prt_...
terraform import virtax_public_port.http NAME
