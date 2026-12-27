#!/usr/bin/env bash
# Import by id or by name. A name shared by more than one machine is
# refused; use the id.
terraform import virtax_machine.web mch_...
terraform import virtax_machine.web web
