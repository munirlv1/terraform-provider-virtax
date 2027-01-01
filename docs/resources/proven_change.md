---
page_title: "virtax_proven_change Resource - virtax"
subcategory: "Machines"
description: |-
  A machine change proven on forks before an approved apply promotes it to production.
---

# virtax_proven_change

A machine change proven before it is promoted. An apply without `approve`
captures a point of the target machine, forks a workshop from it where the
`agent_command` runs (the task and the agent's credentials on its stdin),
extracts the change script the agent wrote, re-runs that exact script on a
second, clean fork of the same point and runs `check` after it. Only when the
check passes does the apply end with `status = "proven"`, the script and its
`proof_id` (the first 12 characters of the SHA-256 over the script, the
target machine's id and the check — the proof is bound to the machine and
check it was earned under) in state.
Production is not mutated.

A second apply with `approve = <proof_id>` captures a fresh rollback point of
production, re-runs the same script once more on a third fork, then writes a
promotion marker on production and runs script and check there. That ends
with `status = "promoted"`. A failure of the script or the check **in the
run itself** ends with `status = "needs_human"` and the rollback point in
`rollback_point_id` — the provider never rolls back by itself. Once the run
has happened, no later failure runs the script again: a stamp write that
fails, or a marker that no longer names this proof when it is read back
after the run, also ends `needs_human` (the change has taken effect; a
human decides), and only a failure of the verify read-back keeps
`status = "proven"` — the run passed and the stamp is in place, so the next
approved apply verifies the record as a no-op and runs nothing. A failure
before the run (staging the files, writing the marker) keeps
`status = "proven"` too: the proof stands and the next apply retries the
promotion — by running the script again, which is safe there because
nothing has touched production under this marker yet. The machine's run
proof (`.ran`, written by the runner the moment the check passed) is an
artifact of that run, never a decision
input. An approve that is set on the
first apply is refused: nothing is proven yet, so there is no proof_id to
name.

Every helper name, label and tag travels to the cluster, but `name`,
`labels` and `tags` are also configuration an Update applies in place — on
every Update path, including an approve taken away (empty) and an approve
refused as wrong: only `machine_id`, `task`, `agent_command` and `check`
replace the resource. A replacement whose plan names an `approve` (any
non-empty value, or an unknown that may resolve to one) is refused at
plan: the replacement's create
refuses any approve, and that refusal used to surface
only at apply — after the destroy half had already removed the production
marker, the rollback point and the proof record. Empty and omitted are
the same "no approve": a replacement carrying neither plans fine, even
when the state still records an approve from an earlier failed apply (a
failed apply resets the approve to the state's empty value, and that ""
must not read as a changed approve). Approve only after the replacement
has applied and
reported `status = "proven"`, or split the plan:
keep the approve out of it and re-add it on the next apply.

The agent's LLM API key and SSH key come from the provider's own environment
(`VIRTAX_AGENT_LLM_KEY`, `VIRTAX_AGENT_SSH_KEY`), travel to the agent on its
standard input, and are refused from the change script and its verify output:
a script or verify output whose exact bytes carry one is rejected before
anything is proven (a transcript that merely discusses credentials is not
matched). When a failed agent run quotes its own output in the error, the
credentials are redacted from the quote. No credential enters the state, and
no agent output beyond the change script — the verify note only ever sits
inside a failure message.

### What the agent's environment really is

Setting an agent up to run for real needs these prerequisites, which the
deterministic test agent in `examples/proven-change` deliberately does not
have:

- **The agent binary must be inside the machine's image.** The provider
  runs `agent_command` on the workshop fork through `sh -c` and installs
  nothing: an image without the agent (and everything the agent needs
  locally) fails at the agent step.
- **The helper forks have no network device.** The provider creates them
  without one on purpose — the exec stream is the only channel in or out,
  and that is what keeps a fork's network reach at nothing while it
  exists. An agent that calls a hosted LLM API cannot reach it from
  inside a fork: the agent must run entirely inside the image (a local
  model, or a plain script), or the task cannot be proven this way.
- **Set only the keys the task needs.** An unset `VIRTAX_AGENT_SSH_KEY`
  simply omits the key line from the agent's stdin. The agent already
  has root on the fork through the exec stream; a change that edits
  files inside the fork needs no SSH key, and handing one over anyway
  widens what a manipulated agent can reach for nothing.

Every change to this resource other than `approve` — and to `name`,
`labels` and `tags` — replaces it: the proof is tied to the exact task,
agent command and check it ran under. An `approve` that does not name the
current script's `proof_id` is refused and marks the resource
`disapproved`; the matching approve after it promotes — no replace, no
re-proof.

## Example Usage

```terraform
# After reading script in state and deciding, promote:
#   terraform apply -var="approve=<proof_id from state>"
variable "approve" {
  type    = string
  default = ""
}

resource "virtax_proven_change" "tls" {
  machine_id    = virtax_machine.web.id
  name          = "web-tls-hardening"
  task          = "Make nginx on this machine serve TLS on 443 with the certificate at /etc/ssl/web.pem, and redirect port 80 to https. Keep the site answering on 443. Write the change script to /root/change-artifacts/change.sh."
  # The agent's key is NOT put in the prompt or the command: it travels on the
  # agent's stdin (the task, then a credentials marker, then the keys), read
  # by the agent from stdin. `claude -p "$(cat)"` here would be wrong — $(cat)
  # consumes stdin before the agent reads it, and putting the key in the
  # command line exposes it to `ps` and any command logging. The wrapper
  # below reads stdin exactly once into a variable (two readers would race
  # over one stream), cuts the credentials section out of the prompt, and
  # hands claude its LLM key and SSH key through the environment instead of
  # argv — no credential is written to a file the agent or its change script
  # could read:
  agent_command = "stdin=$(cat); prompt=$(printf '%s' \"$stdin\" | sed '/^--- credentials/,$d'); ANTHROPIC_API_KEY=$(printf '%s' \"$stdin\" | sed -n 's/^VIRTAX_AGENT_LLM_KEY=//p') VIRTAX_AGENT_SSH_KEY=$(printf '%s' \"$stdin\" | sed -n '/^VIRTAX_AGENT_SSH_KEY=/,$p' | sed '1s/^VIRTAX_AGENT_SSH_KEY=//') claude --dangerously-skip-permissions -p \"$prompt\""
  check = <<-EOT
    answer=$(curl -ksS -o /dev/null -w '%%{http_code}' https://127.0.0.1/) || exit 1
    redirect=$(curl -sS -o /dev/null -w '%%{http_code}' http://127.0.0.1/)
    test "$answer" = 200 || { echo "https does not answer 200: $answer"; exit 1; }
    test "$redirect" = 301 || { echo "http does not redirect: $redirect"; exit 1; }
  EOT
  approve       = var.approve
}
```

## Argument Reference

- `machine_id` (String) Machine whose change this resource proves and applies.
  Forks are cut from it; nothing on it changes until an approved promotion.
  Forces replacement when changed.
- `task` (String) The change task, given to the agent on its standard input.
  Describe the wanted end state, in the language of the check. Forces
  replacement when changed.
- `agent_command` (String) The command the provider runs on the workshop fork
  through `sh -c`, with the task and the credentials on stdin (the task
  first, then the LLM key and the SSH key on their own lines after a
  credentials marker) and the working directory already holding an empty
  `/root/change-artifacts`. It must write the change script to
  `/root/change-artifacts/change.sh` (and may add a `verify.txt` note) and
  exit 0. Forces replacement when changed.
- `check` (String) The check, run through `sh -c` after the change script on
  every fork and in production. It must be read-only, exit 0 when the machine
  holds the wanted end state, and say on its standard output what is wrong
  when it does not. A check shorter than 40 characters is refused at plan
  time: one that small cannot tell the wanted end state from a careless
  change. Forces replacement when changed.
- `approve` (String) The `proof_id` of the script to promote, copied from this
  resource's state once it reports `status = "proven"`. Empty (the default)
  means not yet approved; an approve on the create apply is refused, since
  nothing is proven to name. A value that does not match the current script's
  `proof_id` is refused and marks the resource `disapproved`; the matching
  value promotes, from `proven` and from `disapproved` alike. Omitted and
  empty are the same "no approve": either shape clears the other from the
  state (an omitted approve does not stay pinned as ""), so the unchanged
  configuration converges after the approve is taken away.
- `name` (String) Base of the resource's helper machines' and points' names;
  the cluster assigns one when omitted. The helper names build on it: base +
  `-pc-a`, `-pc-b`, `-pc-c` and the points' suffixes.
- `labels` (Map of String) Labels for the helper machines, disks and points,
  on top of the provider's own `proven-change` marker (a `proven-change` key
  here is overwritten by the marker).
- `tags` (List of String) Tags for the helper machines, disks and points.

## Attribute Reference

- `id` (String) The change's id: `pcv-` followed by the change's `proof_id`.
- `script` (String) The change script exactly as it ran on the clean fork and
  in production — the thing a human reads before approving. Null until one is
  proven. Sensitive: an agent-written script often embeds paths, hosts or
  secrets it read from the machine — keep it out of outputs and logs, and
  read it from the state when deciding on the approve. (The agent's optional
  `verify.txt` note enters state only inside a failure message's tail, not as
  a state attribute.)
- `proof_id` (String) The first 12 characters of the SHA-256 over the script,
  the target machine's id and the check together: the value `approve` must
  name, and what the promotion marker on production holds. Binding the three
  means a proof cannot be carried to another machine or another check by
  editing state — an update whose state no longer hashes to its own
  `proof_id` is refused before anything runs. Whoever can edit the
  `approve` variable can promote; the binding names *what* is approved,
  not who approved it. Null until a script is proven.
- `status` (String) `proven` once the script ran clean on the forks or a
  post-run verify read-back failed with the stamp in place, `promoted` once
  an approved apply ran it on production, `needs_human` when the script or
  the check failed in production or a failure hit after a passing run (the
  rollback point is in `rollback_point_id`, no rollback was performed), or
  `disapproved` when an `approve` did not match the `proof_id` (the
  matching approve after it promotes).
- `rollback_point_id` (String) The point captured from production at the
  promotion, kept until destroy: what a human rolls back to with
  `virtax_point` when the change must leave.
- `leftover_forks` (Set of String) Helper fork machines a failed removal left
  behind, retried by the next apply or destroy. They carry the label
  `proven-change=fork`.
- `leftover_disks` (Set of String) The helper forks' copied boot disks a
  failed removal left behind — a disk with no fork left (its fork was
  removed, or the removal failed before the fork was recorded) is removed
  too — retried by the next apply or destroy.
- `leftover_points` (Set of String) Captured points a failed removal left
  behind, retried by the next apply or destroy. They carry the label
  `proven-change=rollback`.

## Import

Not supported: the proof lives in this resource's state and cannot be
re-derived from the cluster. Apply a new capture instead.

## Notes

- The workshop fork (A), the proof fork (B) and the re-test fork (C) are
  removed as soon as their part is done; a failed removal leaves their ids in
  the `leftover_*` sets and the next apply or destroy retries them. When a
  failed create cannot remove its helpers either, the state goes out with
  those ids in the `leftover_*` sets, so the retry never depends on reading
  a warning. A helper fork also carries no network device of its own: the
  script travels in and the artifacts out through the exec stream, so the
  fork's network reach is nothing while it exists. If the captured point
  holds disks besides its boot disk, the fork runs the boot disk's state
  only — the provider warns and the change should say so in its check. A fork boots the point's full captured state — memory included:
  the machine's environment variables, secret files and anything else in
  that snapshot are present inside every fork while it exists. Do not prove
  a change on a machine whose point you could not hand to the agent anyway.
- Destroy removes the helper leftovers and the rollback point, and with
  them the promotion's files from production: the marker, its `.done` file
  and the staged script at `/root/proven-change/change.sh`. Only a marker
  naming this script's own `proof_id` is removed — another change's marker
  (and the files beside it) belongs to that change and stays. The
  production files are the **last** thing a destroy removes: when the
  rollback point or a helper leftover cannot be removed, destroy reports
  the failure and leaves marker, stamp and script in place, so the next
  apply still sees "a promotion stands here (unfinished)" instead of
  reading a wiped machine as a clean slate while its rollback record may
  be alive. Destroy does **not** roll production back: the change stays,
  and a human who wants the rollback point afterwards should capture its
  id before destroying.
- The promotion marker (`/var/lib/proven-change/marker`) holds the promoted
  script's `proof_id`, and the `.done` file next to it carries the same
  `proof_id`; it is written only after the script and the check passed
  in production. Both the marker and the stamp are written through a
  sibling temp file and a rename, so a torn write never leaves a half
  proof_id under the real name. The runner itself writes a run proof
  (`.ran`, same proof_id) the moment the check passes — an artifact of the
  run, cleared with the promotion's files and before a re-staged marker,
  never a substitute the provider finishes a promotion from. The proof forks (B
  and C) hold the **same marker, written before the script runs**, so a
  script that probes the marker cannot tell the proof fork from production
  and behave differently; the fork's marker is removed with the fork. After
  a passing run the provider reads the marker back and verifies it still
  names this proof_id before reporting `promoted`. A second promotion
  of the same script is a no-op; a promotion of another script is refused
  while the marker stands. A marker whose stamp is missing **or holds
  other content** is not a completed promotion: an approved apply of a
  resource that still reports `proven` runs the script again — no file on
  the machine substitutes for a run the apply observes. (A previous apply
  that failed writing the stamp after a passing run ends `needs_human`
  instead, and the gate refuses its next apply — see below.) The rollback
  point that predates the run is kept.
- A failure staging the files in production (the script or the marker
  write, or clearing a stale stamp) leaves the status `proven`: the proof
  stands and the next apply retries the promotion — running the script
  again, which is safe there because nothing has touched production under
  this marker yet. A failure **after** the run is different: the change has
  already taken effect, so it is never answered by running the script
  again. A failed `.done` stamp write or a marker that no longer names
  this proof when it is read back after the run ends `needs_human` for a
  human to decide; only a failure of the verify read-back itself keeps
  `proven` — the run passed and the stamp is in place, so the next
  approved apply verifies the record as an already-promoted no-op and runs
  nothing. Only a failed script or check run also ends `needs_human`.
- `needs_human` is a decision for a person: no apply promotes it again,
  even with the matching approve. It ends the apply whenever the script or
  its check failed in production, and whenever a failure hit **after** a
  passing run (the completion stamp could not be written, or the marker no
  longer names this proof) — the change has taken effect in both cases, and
  the provider will not decide over it by running the script again. Roll
  production back from the rollback point
  with `virtax_point` (a manual restore), or replace the resource for a
  fresh proof. A `disapproved` status is different: it only marked one
  refused approve, and the matching approve after it promotes.

## Applied changes, rollbacks and lost state

### Applying several changes in sequence

Each `virtax_proven_change` applies **one** script. Applying a second
change to the same machine is a separate resource with its own proof — and
the first change's promotion marker stands in its way: promotion refuses
while production holds a marker this change does not own. The intended
sequence is:

1. First change: apply without `approve` (prove), read `script` and
   `proof_id`, then apply with `approve = <proof_id>` (promote). The
   marker on production now names change 1.
2. Destroy change 1's resource **before** promoting change 2. Destroy
   removes the rollback point and — once that held — change 1's marker
   and stamp from production; the change itself stays on the machine.
   Destroying here sacrifices change 1's rollback point: it photographed
   the machine before change 1, and change 2's promotion captures a fresh
   one anyway. Read its id first if you may ever need it.
3. Second change proves and promotes against the marker-free machine.

Skipping step 2 makes change 2's promotion refuse with "production holds
the promotion marker of another change" — that refusal is the guard, not
an error to work around by deleting the marker by hand.

### When the state is lost

The proof, script, status and rollback point live **only in this
resource's state**; the cluster cannot re-derive them. When the state is
lost (a deleted workspace, an overwritten local state):

- Do **not** re-apply the same config as a fresh resource: it re-proves
  from scratch and then refuses to promote, because production still
  holds the old change's marker.
- Recover manually instead: read the marker on the machine
  (`cat /var/lib/proven-change/marker`) — it holds the old proof_id — and
  find the rollback point on the cluster by its label:
  `vx point list` filtered for `proven-change=rollback` (helpers carry
  `proven-change=fork`). Keep or remove what you find deliberately; a
  resource that no longer exists will never clean it up.
- The recovery is manual by design: a proof that could be re-derived from
  the cluster would also be forgeable from the cluster.

### A point is not a backup; restore is fork + rewire

A rollback point is a frozen photograph of one instant — a way out of one
failed change, not a backup regime. There is no in-place restore: a
machine cannot be rewound onto a point's state. Rolling back means
forking a new machine from the point (virtax_machine with `point_id` and
a copy of the point's boot disk) and rewiring whatever reached the old
machine — hosts (virtax_host `machine_id`), public ports
(virtax_public_port `machine_id`) — to the fork, then retiring the old
machine. Plan the rewire before you need it: a rollback under pressure is
the wrong moment to discover which names pointed where.

### Timeouts

The agent on the workshop fork gets **8 minutes** (`agent_command` runs
under this bound; a run that has not finished by then fails the create).
The change script plus check get **10 minutes** on each fork and in
production. A change whose script legitimately needs longer cannot be
proven by this resource — split it.

The artifacts the agent writes (`change.sh`, `verify.txt`) are read back
through the exec stream with a **4 MiB** cap: a larger dump fails the
create. `agent_command` runs on a workshop fork booting the point's
captured state, so whatever it needs must already be in that machine or
fetchable from it — the provider hands the command only the task on stdin
and the two credential lines after the marker (no environment, no extra
files), and it must write the change script to
`/root/change-artifacts/change.sh` and exit 0.

## Honest limits

What a proof covers — and what it does not. Read this before trusting
`status = "proven"` for anything that matters.

- **The proof is only as good as the check.** The provider proves that the
  script's change made *this one check* pass on a fork of the captured
  machine and in production. A check that also passes on a careless or
  half-applied change makes the proof hollow; nothing in the provider can
  tell a strong check from a weak one. Writing a check that can only pass
  on the wanted end state is the human's part of the deal.
- **The script can manipulate the check.** Script and check run on the
  same machine, as the same root user. A script that edits the check's
  inputs (overwrites the file the check reads, restarts the service the
  check probes with a decoy, edits the check itself where it is staged)
  makes a lying check pass. Reading the script — the thing `approve` is
  for — is the real gate.
- **An external payload is not bound by the proof.** A script that
  downloads something at run time (`curl … | sh`, unpinned package
  installs) proves whatever the remote served *that* time; the next run
  can get something else and the earlier proof says nothing about it. The
  provider warns at plan time when the task or agent command pipes a
  fetched script into a shell or installs packages without a version pin;
  a pinned fetch with a verified checksum is the fix.
- **The captured snapshot is untrusted input for the agent.** The fork the
  agent works in boots the point's full captured state — files, cron jobs,
  anything the machine held. A machine an attacker could write to before
  the capture gives the agent a workspace the attacker helped prepare.
  Prove changes on machines you control the capture of.
- **`approve` is a capability, not an identity.** The proof_id binds
  script, machine and check; it does not bind a person. Anyone who can
  set the `approve` variable can promote. Gate who runs applies with the
  marker that holds the proof — the marker verifies, not the approver.
- **No proof expiry.** A proof stands until the state changes: a script
  proven against a machine's state last month is still `proven` today,
  even if the machine has moved on since (the promotion re-runs the
  script on a fresh fork of *today's* captured state, so the re-test
  does cover the machine as it is now — but the create-phase proof
  itself never goes stale on its own).
- **`promoted` means the run passed, not that the change is still in
  place.** Anything on the machine can undo the change after the run; the
  marker and stamp record that the run happened and passed, and the
  post-run read-back verifies the marker survived. They are not a
  guarantee about the machine's current state — the `check` as a data
  source or a periodic run is the tool for that.
