# A runnable stack proving one small change end to end — with a TEST AGENT,
# not a real one. The agent_command below is a deterministic shell script
# that always writes the same change.sh, so this stack's apply 1 proves
# without an LLM, without a key, and without the network. To run a real
# agent instead, swap agent_command for one that reads its stdin — the task
# first, then a "--- credentials" marker line, then the keys on their own
# lines — and set the keys it needs in the provider's environment
# (VIRTAX_AGENT_LLM_KEY, VIRTAX_AGENT_SSH_KEY; set only what the task
# needs). Prerequisites a real agent brings, which this stack deliberately
# does not:
#
#   - The agent binary must be inside the machine's image. The provider
#     installs nothing on the fork; this stack's alpine image holds no
#     agent, so use an image that carries the agent and everything it
#     needs.
#   - The workshop and proof forks have NO network device. The provider
#     creates them without one on purpose — the exec stream is the only
#     channel in or out — so an agent that calls a hosted LLM API cannot
#     reach it from inside a fork. The agent must run entirely inside the
#     image (a local/offline model, or a plain script), or the proof must
#     stay with the deterministic test agent below.
#   - Do not hand the agent an SSH key it does not need: an unset
#     VIRTAX_AGENT_SSH_KEY simply omits the key line from the agent's
#     stdin. The agent already has root on the fork through the exec
#     stream; a task that changes files inside the fork needs no SSH key
#     at all.
#
# Everything else stays the same. Do not move a key into the command line
# or the prompt: it would be visible to `ps` and any command logging.
#
# The target is a tiny OCI machine (256 MiB) whose only job is to hold a
# marker file the check reads.

terraform {
  required_version = ">= 1.5.0"
  required_providers {
    virtax = {
      source  = "munirlv1/virtax"
      version = ">= 0.4.6, < 0.5.0"
    }
  }
}

# Endpoint and key come from VIRTAX_API / VIRTAX_API_KEY, as with vx.
provider "virtax" {}

variable "approve" {
  type        = string
  default     = ""
  description = "The proof_id of the proven script, from the resource's state. Empty means prove only."
}

resource "virtax_disk" "boot" {
  name   = "proven-demo-boot"
  image  = "docker.io/library/alpine:3.20"
  labels = { demo = "proven-change" }
}

resource "virtax_machine" "target" {
  name         = "proven-demo-target"
  disk_id      = virtax_disk.boot.id
  memory_bytes = 268435456 # 256 MiB: a marker file needs no more
  command      = ["sh", "-c", "mkdir -p /var/lib/demo && echo original > /var/lib/demo/marker && sleep infinity"]
  labels       = { demo = "proven-change" }
}

# The TEST AGENT: deterministic, clearly labeled, no LLM. It reads its stdin
# (the task, then the credentials — which are empty here) and writes a change
# script that repoints the marker file. A real agent goes here unchanged.
locals {
  test_agent = <<-AGENT
    # TEST AGENT — deterministic stand-in, not a real agent.
    cat > change.sh <<'CHANGE'
    #!/bin/sh
    echo changed-by-proven-demo > /var/lib/demo/marker
    CHANGE
    echo "wrote change.sh for the task; credentials were: $(sed -n '/credentials/,$p' | wc -c) bytes" > verify.txt
  AGENT
}

resource "virtax_proven_change" "marker" {
  machine_id    = virtax_machine.target.id
  name          = "proven-demo"
  task          = "Make /var/lib/demo/marker on this machine say changed-by-proven-demo. Write the change script to /root/change-artifacts/change.sh."
  agent_command = local.test_agent
  check         = <<-EOT
    content=$(cat /var/lib/demo/marker 2>/dev/null)
    test "$content" = changed-by-proven-demo || { echo "marker says '$content', want changed-by-proven-demo"; exit 1; }
  EOT
  approve       = var.approve
}

output "proof_id" {
  value = virtax_proven_change.marker.proof_id
}

output "status" {
  value = virtax_proven_change.marker.status
}

# The script is sensitive: an agent-written change script often names hosts,
# paths or credential locations it read from the machine. An output would
# print it into CI logs and plan files, so it is not exported here — read it
# from `terraform show` or the state when deciding on the approve, and keep
# it out of outputs.
# output "script" {
#   value = virtax_proven_change.marker.script
# }
output "rollback_point_id" {
  value = virtax_proven_change.marker.rollback_point_id
}
