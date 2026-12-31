terraform {
  required_version = ">= 1.5.0"
  required_providers {
    virtax = {
      source  = "munirlv1/virtax"
      version = ">= 0.4.6, < 0.5.0"
    }
  }
}

# The change to prove. The ids are placeholders: give real ones (from your
# cluster) to apply, validate alone passes without.
resource "virtax_machine" "web" {
  name       = "web"
  disk_id    = "dsk_..."
  network_id = "net_..."
}

# Apply 1 proves: an agent works out the change on a fork, the script it wrote
# runs on a clean fork and the check must pass. Production is untouched.
# Apply 2 with -var="approve=<proof_id from state>" promotes it.
resource "virtax_proven_change" "tls" {
  machine_id = virtax_machine.web.id
  name       = "web-tls-hardening"
  task       = "Make nginx on this machine serve TLS on 443 with the certificate at /etc/ssl/web.pem, and redirect port 80 to https. Keep the site answering on 443."
  # The agent's key travels on stdin (task, credentials marker, keys) — never
  # argv or the prompt. The wrapper below reads stdin once into a variable
  # (two readers would race over one stream), keeps the credentials section
  # out of the prompt, and hands claude its keys through the environment;
  # nothing is written to a file in the agent's working directory:
  agent_command = "stdin=$(cat); prompt=$(printf '%s' \"$stdin\" | sed '/^--- credentials/,$d'); ANTHROPIC_API_KEY=$(printf '%s' \"$stdin\" | sed -n 's/^VIRTAX_AGENT_LLM_KEY=//p') VIRTAX_AGENT_SSH_KEY=$(printf '%s' \"$stdin\" | sed -n '/^VIRTAX_AGENT_SSH_KEY=/,$p' | sed '1s/^VIRTAX_AGENT_SSH_KEY=//') claude --dangerously-skip-permissions -p \"$prompt\""
  check         = <<-EOT
    answer=$(curl -ksS -o /dev/null -w '%%{http_code}' https://127.0.0.1/) || exit 1
    redirect=$(curl -sS -o /dev/null -w '%%{http_code}' http://127.0.0.1/)
    test "$answer" = 200 || { echo "https does not answer 200: $answer"; exit 1; }
    test "$redirect" = 301 || { echo "http does not redirect: $redirect"; exit 1; }
  EOT
  approve       = var.approve
}

variable "approve" {
  type        = string
  default     = ""
  description = "The proof_id of the proven script, from the resource's state. Empty means prove only."
}
