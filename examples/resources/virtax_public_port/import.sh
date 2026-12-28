#!/usr/bin/env bash
# Import by id or by name. A name shared by more than one public port is
# refused; use the id. The example sets name = "web".
terraform import virtax_public_port.http prt_...
terraform import virtax_public_port.http web
