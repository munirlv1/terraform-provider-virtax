#!/usr/bin/env bash
# A key is known by its gateway and its public key text, or by its gateway
# and its shk_ id, given as GATEWAY_ID|KEY (a ':' works too). A gateway
# that keeps more than one copy of a key cannot be imported by its text;
# give the shk_ id instead.
terraform import virtax_ssh_key.deploy 'gtw_...|ssh-ed25519 AAAA... deploy'
terraform import virtax_ssh_key.deploy 'gtw_...|shk_...'
