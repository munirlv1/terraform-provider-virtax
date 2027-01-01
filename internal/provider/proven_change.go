package provider

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/mapplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

// The statuses virtax_proven_change reports, in the order a change reaches
// them.
const (
	provenStatusPending     = "pending"     // created, not yet proven (unused: create proves at once, kept for the docs' story)
	provenStatusProven      = "proven"      // the script ran clean on fork A and fork B
	provenStatusPromoted    = "promoted"    // approved, re-tested on fork C, applied to production
	provenStatusNeedsHuman  = "needs_human" // the script or check failed in production; a human decides
	provenStatusDisapproved = "disapproved" // an approve did not match this script's proof_id
)

// provenForkSuffixes name the helper forks, so leftovers of an interrupted
// apply are recognisable by name as well as by label.
const (
	provenForkAgent          = "-pc-a" // fork A: the agent's workshop, its artifacts come out
	provenForkProof          = "-pc-b" // fork B: the clean fork the script is proven on
	provenForkRetest         = "-pc-c" // fork C: the promotion's re-test fork
	provenAgentScriptTimeout = 8 * time.Minute
	provenScriptTimeout      = 10 * time.Minute
)

// The promotion marker on production: its content is the proof_id of the
// script that was promoted. A marker present is what stops a second run.
const (
	provenMarkerPath  = "/var/lib/proven-change/marker"
	provenScriptPath  = "/root/proven-change/change.sh"
	provenArtifactDir = "/root/change-artifacts"
)

// proofID is the first 12 hex characters of the change's SHA-256 — the
// change script, the machine it was proven against and the check it ran
// under, bound together so a proof cannot be carried to another machine or
// another check by editing state. approve must name it; anyone who can edit
// the approve variable can promote, so the binding is what the approve
// names, not who typed it.
func proofID(script, machineID, check string) string {
	h := sha256.New()
	h.Write([]byte(script))
	h.Write([]byte{0})
	h.Write([]byte(machineID))
	h.Write([]byte{0})
	h.Write([]byte(check))
	return hex.EncodeToString(h.Sum(nil))[:12]
}

// provenChangeResource proves a machine change on forks before an approved
// apply may put it on production.
type provenChangeResource struct{ baseResource }

// provenChangeModel is the resource's state. task, agent_command, check and
// approve are configuration; script, proof_id, status, the rollback point
// and the leftover sets are computed. The agent's credentials never enter
// any of it.
type provenChangeModel struct {
	ID              types.String `tfsdk:"id"`
	MachineID       types.String `tfsdk:"machine_id"`
	Task            types.String `tfsdk:"task"`
	AgentCommand    types.String `tfsdk:"agent_command"`
	Check           types.String `tfsdk:"check"`
	Approve         types.String `tfsdk:"approve"`
	Script          types.String `tfsdk:"script"`
	ProofID         types.String `tfsdk:"proof_id"`
	Status          types.String `tfsdk:"status"`
	RollbackPointID types.String `tfsdk:"rollback_point_id"`
	LeftoverForks   types.Set    `tfsdk:"leftover_forks"`
	LeftoverDisks   types.Set    `tfsdk:"leftover_disks"`
	LeftoverPoints  types.Set    `tfsdk:"leftover_points"`
	Name            types.String `tfsdk:"name"`
	Labels          types.Map    `tfsdk:"labels"`
	Tags            types.List   `tfsdk:"tags"`
}

func NewProvenChangeResource() resource.Resource { return &provenChangeResource{} }

func (r *provenChangeResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_proven_change"
}

func (r *provenChangeResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	resp.Schema = schema.Schema{
		Description: "A change proven before it is promoted: an agent works out a change script on a fork of " +
			"the target machine, the script is re-run and checked on a clean fork of the same point, and only " +
			"an approve naming the script's proof_id applies it to production. The agent's credentials come " +
			"from the provider's environment and never enter the state; the check runs read-only.",
		Attributes: mergeAttrs(describedAttrs(), map[string]schema.Attribute{
			"id": idAttr(),
			"name": schema.StringAttribute{
				Optional: true,
				Computed: true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
				Description: "Base of the helper machines' and points' names; the cluster assigns one when not given. The helper names build on it: base + '-pc-a', '-pc-b', '-pc-c' and the points' suffixes.",
			},
			"labels": schema.MapAttribute{
				Optional:    true,
				Computed:    true,
				ElementType: types.StringType,
				Validators:  []validator.Map{nonNullStringElements{}},
				PlanModifiers: []planmodifier.Map{
					mapplanmodifier.UseStateForUnknown(),
				},
				Description: "Labels for the helper machines, disks and points, on top of the provider's own proven-change marker (a proven-change key here is overwritten by the marker).",
			},
			"tags": schema.ListAttribute{
				Optional:    true,
				Computed:    true,
				ElementType: types.StringType,
				Validators:  []validator.List{nonNullStringElements{}},
				PlanModifiers: []planmodifier.List{
					listplanmodifier.UseStateForUnknown(),
				},
				Description: "Tags for the helper machines, disks and points.",
			},
			"machine_id": schema.StringAttribute{
				Required:      true,
				Validators:    []validator.String{nonEmptyString{hint: "ID of the machine the change is proven against"}},
				PlanModifiers: replace,
				Description:   "Machine whose change this resource proves and applies. Forks are cut from it; nothing on it changes until an approved promotion.",
			},
			"task": schema.StringAttribute{
				Required:      true,
				Sensitive:     true,
				Validators:    []validator.String{nonEmptyString{hint: "what the agent should accomplish"}},
				PlanModifiers: replace,
				Description:   "The change task, given to the agent on stdin. Describe the wanted end state, in the language of the check. Sensitive: a task often names internal hosts, paths or credentials' locations.",
			},
			"agent_command": schema.StringAttribute{
				Required:      true,
				Sensitive:     true,
				Validators:    []validator.String{nonEmptyString{hint: "how the provider starts the agent"}},
				PlanModifiers: replace,
				Description:   "The command the provider runs on fork A through sh -c, with the task on stdin followed by the agent's credentials (the LLM key and the SSH key, on their own lines after a credentials marker). It must write the change script to /root/change-artifacts/change.sh and exit 0.",
			},
			"check": schema.StringAttribute{
				Required:      true,
				Sensitive:     true,
				Validators:    []validator.String{nonEmptyString{hint: "how the provider tells the wanted end state from a careless change"}},
				PlanModifiers: replace,
				Description:   "The check, run through sh -c after the change script on every fork and in production. It must be read-only, exit 0 when the machine holds the wanted end state, and say on stdout what is wrong when it does not. Sensitive: it names the internals the wanted end state lives in.",
			},
			"approve": schema.StringAttribute{
				Optional:    true,
				Validators:  []validator.String{provenApproveFormat{}},
				Description: "The proof_id of the script to promote, copied from this resource's state once it reports status proven. Empty means not yet approved. Any value other than the current script's proof_id is refused and marks the resource disapproved; the attributes that decide the proof (machine_id, task, agent_command, check) replace the resource, name/labels/tags apply in place.",
			},
			"script": schema.StringAttribute{
				Computed:    true,
				Sensitive:   true,
				Description: "The change script exactly as it ran on the clean fork and in production, the thing a human reads before approving. Null until one is proven. Sensitive: the script may embed paths, hosts or secrets it read from the machine.",
			},
			"proof_id": schema.StringAttribute{
				Computed:    true,
				Description: "The first 12 characters of the script's SHA-256: the value approve must name, and what the promotion marker on production holds. Null until a script is proven.",
			},
			"status": schema.StringAttribute{
				Computed: true,
				Validators: []validator.String{oneOfString{
					provenStatusProven, provenStatusPromoted,
					provenStatusNeedsHuman, provenStatusDisapproved,
				}},
				Description: "proven once the script ran clean on the forks (and again when only a post-run verify read failed with the stamp in place), promoted once an approved apply ran it on production, needs_human when the script or check failed in production or a failure hit after a passing run — the change has taken effect, a human decides (no rollback is performed), disapproved when an approve did not match the proof_id.",
			},
			"rollback_point_id": schema.StringAttribute{
				Computed:    true,
				Description: "The point captured from production at the promotion, kept until destroy: what a human rolls back to with virtax_point when the change must leave. The provider never rolls back by itself.",
			},
			"leftover_forks": schema.SetAttribute{
				ElementType: types.StringType,
				Computed:    true,
				Description: "Helper fork machines a failed removal left behind, retried by the next apply or destroy. Usually empty; a non-empty set means something on the cluster could not be removed — the machines also carry the label proven-change=fork.",
			},
			"leftover_disks": schema.SetAttribute{
				ElementType: types.StringType,
				Computed:    true,
				Description: "The helper forks' copied boot disks a failed removal left behind — a disk with no fork left is removed too — retried by the next apply or destroy.",
			},
			"leftover_points": schema.SetAttribute{
				ElementType: types.StringType,
				Computed:    true,
				Description: "Captured points a failed removal left behind, retried by the next apply or destroy. They carry the label proven-change=rollback.",
			},
		}),
	}
}

// provenApproveFormat keeps approve to empty or a proof_id shape, so a
// pasted script or digest fails at plan, not as a refusal later.
type provenApproveFormat struct{}

func (provenApproveFormat) Description(_ context.Context) string {
	return "must be empty or a proof_id: 12 lowercase hex characters"
}

func (v provenApproveFormat) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v provenApproveFormat) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	value := req.ConfigValue.ValueString()
	if value == "" || provenProofIDRe.MatchString(value) {
		return
	}
	resp.Diagnostics.AddAttributeError(req.Path, "Invalid approve value",
		"approve must be empty or the proof_id of the proven script (12 lowercase hex characters, read it "+
			"from this resource's state), not the script itself or its whole digest.")
}

var provenProofIDRe = regexp.MustCompile(`^[0-9a-f]{12}$`)

func (r *provenChangeResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientOf(req.ProviderData, &resp.Diagnostics)
}

// ModifyPlan refuses an approve combined with a replacement at plan time.
// The proof-deciding attributes (machine_id, task, agent_command, check) all
// carry RequiresReplace, so a plan that changes one of them destroys the
// resource and creates it again — and the CREATE half refuses an approve
// (nothing is proven yet, there is no proof_id to match). Without this check
// the refusal surfaced only at apply, as the create of the replacement, with
// the destroy already confirmed: the destroy removes the production marker,
// the rollback point and the proof record, and the operator asked for none
// of that — the apply they thought would promote destroys the proof instead.
// Refusing here fails the plan while everything still stands.
//
// An approve that CHANGES (including cleared, null) alongside a replacement
// is refused too: the replacement's create would refuse any approve, and the
// apply's destroy would run first. Only a replacement whose approve is
// unchanged from state (or absent) plans.
func (r *provenChangeResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if resp.Diagnostics.HasError() || req.Plan.Raw.IsNull() {
		// Destroy (null plan): the destroy path owns its own story.
		return
	}
	if req.State.Raw.IsNull() {
		// Create: the create's own refusal (approve cannot be set on
		// create) covers this, at apply, before any mutation. There is
		// nothing to destroy on a create, so plan-time is fine to leave it.
		return
	}
	var plan, state provenChangeModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// The same replace decisions the schema's plan modifiers make, read from
	// the plan and state in hand: any difference in a proof-deciding
	// attribute replaces.
	replacing := !plan.MachineID.Equal(state.MachineID) ||
		!plan.Task.Equal(state.Task) ||
		!plan.AgentCommand.Equal(state.AgentCommand) ||
		!plan.Check.Equal(state.Check)
	if !replacing {
		return
	}
	// The plan's approve is what the configuration names: the attribute has
	// no Computed side and no UseStateForUnknown, so the plan carries the
	// config's value verbatim — including the null an omitted approve
	// plans. Null and "" are the same "no approve" everywhere else in this
	// resource (a failed apply resets the state's approve to "", an omitted
	// approve plans null), so the two shapes must not read as a changed
	// approve: the documented recovery from needs_human — replace the
	// resource for a fresh proof, approve left out — would otherwise be
	// refused at plan, because the failed apply left "" in the state. Only
	// a real approve value, or an unknown one that may still resolve to a
	// value, rides into the replacement's create and is refused here.
	approving := plan.Approve.IsUnknown() ||
		(!plan.Approve.IsNull() && plan.Approve.ValueString() != "")
	if approving || plan.Approve.ValueString() != state.Approve.ValueString() {
		resp.Diagnostics.AddError("Approve cannot ride a replacement",
			"this plan replaces the resource (machine_id, task, agent_command or check changed), and a replacement's "+
				"create refuses an approve: nothing is proven yet, there is no proof_id to match. The destroy half of "+
				"the replacement would run first and remove the production marker, the rollback point and the proof "+
				"record — none of which this apply was asked to touch. Approve only after the replacement has applied "+
				"and reported status proven, or split this plan: keep the approve out of it and re-add it on the next "+
				"apply.")
	}
}

// provenPrivate is the resource's cleanup record, kept in the state's
// leftover_* sets: the ids of the helper machines, disks and points a
// failed removal left behind, retried by the next apply or destroy. Only
// ids go here, never output or credentials.
type provenPrivate struct {
	ForkIDs  []string
	DiskIDs  []string
	PointIDs []string
}

// The agent's credential environment variables. The values come from the
// provider's own process environment at apply time; the resource passes
// them to the agent on its stdin and holds nothing in the state.
const (
	agentLLMKeyEnv = "VIRTAX_AGENT_LLM_KEY"
	agentSSHKeyEnv = "VIRTAX_AGENT_SSH_KEY"
)

// agentKeys reads the agent's credentials from the provider's own process
// environment. They travel to the agent on stdin, are held in memory for
// the apply's length, and never reach the state, the cluster, or the
// machine's disk through this resource.
func agentKeys() (llm, ssh string) {
	return os.Getenv(agentLLMKeyEnv), os.Getenv(agentSSHKeyEnv)
}

// provenAgentStdin is what the agent receives on its standard input: the
// task first, then a blank line, then the credentials on their own lines.
// An agent that echoes its stdin cannot leak the key into the artifacts
// without this resource seeing it.
func provenAgentStdin(task, llmKey, sshKey string) string {
	var b strings.Builder
	b.WriteString(task)
	if !strings.HasSuffix(task, "\n") {
		b.WriteString("\n")
	}
	b.WriteString("\n--- credentials (do not write these anywhere) ---\n")
	b.WriteString(agentLLMKeyEnv + "=" + llmKey + "\n")
	if sshKey != "" {
		b.WriteString(agentSSHKeyEnv + "=" + sshKey + "\n")
	}
	return b.String()
}

// The scripts the resource runs on forks and in production. Each travels to
// the machine on stdin of one exec and runs through sh -c, so nothing in
// the configuration can inject into the runner.

// provenAgentExampleWrapper is the agent_command the docs, the Registry
// snippet and the README show for a real agent. stdin is read exactly once
// into a shell variable (two readers would race over one stream), the
// credentials section is cut out of the prompt, and both keys are extracted
// into the shell's memory as the two prefix assignments of the ONE command
// that follows — no `;` between them, so neither assignment outlives the
// claude process it belongs to. The LLM key is mapped to ANTHROPIC_API_KEY,
// the variable claude itself reads; the SSH key is taken from its marker
// line through the end of stdin (not just that one line), so a multi-line
// private key survives whole. Nothing redirects the credential-bearing
// stdin into a file, so no key lands on the machine's disk where the agent
// (or the change script it writes) could read it or a later fork could
// carry it. The prompt travels to claude as an argument, the keys travel
// only through claude's environment.
const provenAgentExampleWrapper = `stdin=$(cat)` +
	`; prompt=$(printf '%s' "$stdin" | sed '/^--- credentials/,$d')` +
	`; ANTHROPIC_API_KEY=$(printf '%s' "$stdin" | sed -n 's/^VIRTAX_AGENT_LLM_KEY=//p')` +
	` VIRTAX_AGENT_SSH_KEY=$(printf '%s' "$stdin" | sed -n '/^VIRTAX_AGENT_SSH_KEY=/,$p' | sed '1s/^VIRTAX_AGENT_SSH_KEY=//')` +
	` claude --dangerously-skip-permissions -p "$prompt"`

// provenAgentDriver wraps agent_command on fork A: the artifacts directory
// cleared and made fresh (a stale change.sh from an earlier attempt on the
// same fork must never be dumped as this run's artifact), the command run,
// then the artifacts dumped base64 on stdout for the provider to split out.
// Whatever the agent prints on stderr travels with the exec error path, not
// into the artifacts. set -e comes first: a failed mkdir or clear aborts the
// driver instead of leaving it to dump whatever an old run left behind.
func provenAgentDriver(agentCommand string) string {
	return "set -e\n" +
		"rm -rf " + provenArtifactDir + "\n" +
		"mkdir -p " + provenArtifactDir + "\n" +
		"cd " + provenArtifactDir + "\n" +
		agentCommand + "\n" +
		"set +e\n" +
		"for f in change.sh verify.txt; do\n" +
		"  if [ -f \"$f\" ]; then\n" +
		"    printf '===ARTIFACT:%s===\\n' \"$f\"\n" +
		"    base64 < \"$f\"\n" +
		"  fi\n" +
		"done\n" +
		"printf '===ARTIFACT-END===\\n'\n"
}

// provenRunnerScript is what fork B, fork C and production run: the change
// script once, then the check. The verdict is the exit code; the last line
// of output is the reason. No stamp is checked or written here: a stamp on
// the machine's disk would leak into every fork taken of it and refuse the
// next change's proof. The double-run guards live in the provider (the
// marker read before a promotion). On production the runner additionally
// writes the run proof (runProof non-empty): right after the check passes,
// the proof_id lands in `<marker>.ran` through a temp file and a rename —
// a record of the run the provider then completes with the `.done` stamp.
// The proof is an artifact of the run, never a decision input: the provider
// finishes an unstamped promotion by running the script again, and clears
// old proofs before it stages the marker, so the file beside a finished
// stamp is always this run's own write.
func provenRunnerScript(check, runProof string) string {
	s := "set -e\n" +
		"mkdir -p \"$(dirname " + provenScriptPath + ")\"\n" +
		"if [ ! -f " + provenScriptPath + " ]; then\n" +
		"  echo 'PROVEN:FAIL no change script at " + provenScriptPath + "'\n" +
		"  exit 3\n" +
		"fi\n" +
		"sh " + provenScriptPath + "\n" +
		"sh -c " + shQuote(check) + "\n"
	if runProof != "" {
		s += "printf '%s' " + runProof + " > " + provenMarkerPath + ".ran.tmp\n" +
			"mv -f " + provenMarkerPath + ".ran.tmp " + provenMarkerPath + ".ran\n"
	}
	return s + "echo 'PROVEN:OK'\n"
}

// shQuote quotes s for one shell word, so a check with quotes, dollars or
// newlines cannot break out of the runner.
func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

// provenNameBase is the base helper names build on when the configuration
// left the name out: a suffix alone would name a machine "-pc-a".
const provenNameBase = "proven-change"

// provenForkName is a helper's name: the resource's name (the default base
// when the configuration omitted it) cut to leave room, plus the suffix.
func provenForkName(name, suffix string) string {
	base := name
	if base == "" {
		base = provenNameBase
	}
	if len(base) > 40-len(suffix) {
		base = base[:40-len(suffix)]
	}
	return base + suffix
}

// provenForkLabels mark every machine and disk the resource makes: the
// proven-change=fork marker plus the configuration's labels and tags, so
// leftovers are findable by what the configuration asked for too.
func provenForkLabels(labels map[string]string, tags []string) (map[string]string, []string) {
	return provenMergedLabels(labels, tags, "fork")
}

// provenPointLabels mark the points the resource captures: the
// proven-change=rollback marker plus the configuration's labels and tags.
func provenPointLabels(labels map[string]string, tags []string) (map[string]string, []string) {
	return provenMergedLabels(labels, tags, "rollback")
}

// provenMergedLabels merges the configuration's labels and tags with the
// marker label; the marker wins on a conflict.
func provenMergedLabels(labels map[string]string, tags []string, role string) (map[string]string, []string) {
	out := make(map[string]string, len(labels)+1)
	for k, v := range labels {
		out[k] = v
	}
	out["proven-change"] = role
	if tags == nil {
		tags = []string{}
	}
	return out, tags
}

// provenDescribed builds one Described carrying the name, the merged labels
// and the tags. Empty collections go over the wire as absent, not as an
// empty replace: the helpers are fresh objects and carry nothing to clear.
func provenDescribed(name string, labels map[string]string, tags []string) client.Described {
	if len(labels) == 0 {
		labels = nil
	}
	if len(tags) == 0 {
		tags = nil
	}
	return client.Described{Name: &name, Labels: labels, Tags: tags}
}

// diskIDOf reads a disk's id back ("" when the object is nil): the id the
// cluster already assigned survives a failed readiness wait or translation.
func diskIDOf(d *client.Disk) string {
	if d == nil {
		return ""
	}
	return d.ID
}

// capturePoint captures one point of the production machine, recorded in
// the cleanup record the moment its id is known.
func (r *provenChangeResource) capturePoint(ctx context.Context, machineID, name string, record *provenPrivate, described func() client.Described) (string, error) {
	p, err := r.client.CapturePoint(ctx, machineID, described())
	if err != nil {
		// The capture returns the created point beside some errors (a
		// translation or readiness failure after the create itself held):
		// its id goes into the record, so cleanup can still remove it.
		if p != nil && p.ID != "" {
			record.PointIDs = append(record.PointIDs, p.ID)
			return p.ID, fmt.Errorf("capture point %s of %s: %w", name, machineID, err)
		}
		return "", fmt.Errorf("capture point %s of %s: %w", name, machineID, err)
	}
	if p == nil || p.ID == "" {
		return "", fmt.Errorf("capture point %s of %s: the cluster returned no point", name, machineID)
	}
	record.PointIDs = append(record.PointIDs, p.ID)
	return p.ID, nil
}

// forkFromPoint makes one helper fork: a copy of the point's boot disk and
// a machine on it, waited until running. The fork joins no network: its
// machine spec carries no NetworkID and no egress policy, so the helper is
// unreachable from and to the target's network while it exists (it needs
// none — the script travels in through exec and the artifacts out the same
// way). Both ids are recorded at once. A point that carries disks besides
// its boot disk is warned about and refused after the fork exists only when
// the copy cannot proceed; the warning documents that the helper ran only
// the boot disk's state.
func (r *provenChangeResource) forkFromPoint(ctx context.Context, pointID, name string, record *provenPrivate, described func() client.Described, extraDisks *[]string) (*client.Machine, string, error) {
	point, err := r.client.GetPoint(ctx, pointID)
	if err != nil {
		return nil, "", fmt.Errorf("read point %s: %w", pointID, err)
	}
	boot, ok := point.Disks["boot"]
	if !ok || boot == "" {
		return nil, "", fmt.Errorf("point %s holds no boot disk to fork from", pointID)
	}
	for dev, id := range point.Disks {
		if dev != "boot" && id != "" && extraDisks != nil {
			*extraDisks = append(*extraDisks, dev)
		}
	}
	disk, err := r.client.CreateDisk(ctx, client.DiskSource{CopyOf: boot}, described())
	if err != nil {
		// The disk create returns the created disk beside some errors (a
		// readiness or translation failure after the create itself held):
		// its id goes into the record, so cleanup can still remove it.
		if disk != nil && disk.ID != "" {
			record.DiskIDs = append(record.DiskIDs, disk.ID)
		}
		return nil, diskIDOf(disk), fmt.Errorf("copy the boot disk for fork %s: %w", name, err)
	}
	record.DiskIDs = append(record.DiskIDs, disk.ID)
	// No NetworkID and no egress: the fork is born without a net device, so
	// the machine's inherited identity (its inside environment, its address,
	// anything its network reached) is exactly the captured machine's, and
	// the helper's network reach is nothing while it exists. Identity
	// inheritance is documented on the resource: a fork boots the point's
	// full captured state.
	m, err := r.client.CreateMachine(ctx, client.MachineSpec{
		Start:     client.MachineStart{PointID: pointID, DiskID: disk.ID},
		Described: described(),
	}, true)
	if err != nil {
		// Same for the fork machine: an id the cluster already assigned
		// must reach the record even when the create errored after it.
		if m != nil && m.ID != "" {
			record.ForkIDs = append(record.ForkIDs, m.ID)
		}
		return m, disk.ID, fmt.Errorf("fork %s from point %s: %w", name, pointID, err)
	}
	record.ForkIDs = append(record.ForkIDs, m.ID)
	return m, disk.ID, nil
}

// removeFork stops and removes one fork machine (its copied boot disk goes
// separately, with the record's other disks).
func (r *provenChangeResource) removeFork(ctx context.Context, machineID string) error {
	if machineID == "" {
		return nil
	}
	if m, err := r.client.GetMachine(ctx, machineID); err == nil && m.Phase != "stopped" && m.Phase != "hibernated" {
		if _, err := r.client.StopMachine(ctx, machineID, true); err != nil && !gone(err) {
			return fmt.Errorf("stop fork %s: %w", machineID, err)
		}
	}
	if err := r.client.RemoveMachine(ctx, machineID); err != nil && !gone(err) {
		return fmt.Errorf("remove fork %s: %w", machineID, err)
	}
	return nil
}

// removeDisk removes one of the record's disks.
func (r *provenChangeResource) removeDisk(ctx context.Context, diskID string) error {
	if diskID == "" {
		return nil
	}
	if err := r.client.RemoveDisk(ctx, diskID); err != nil && !gone(err) {
		return fmt.Errorf("remove fork disk %s: %w", diskID, err)
	}
	return nil
}

// removePoint removes one captured point.
func (r *provenChangeResource) removePoint(ctx context.Context, pointID string) error {
	if pointID == "" {
		return nil
	}
	if err := r.client.RemovePoint(ctx, pointID); err != nil && !gone(err) {
		return fmt.Errorf("remove point %s: %w", pointID, err)
	}
	return nil
}

// cleanupRemoves removes every id the record names, blanking the ones it
// removed and keeping the ones it could not: the next apply or destroy
// retries them. cleanupCtx is the context the removals run under — a
// detached one, so a cancelled apply still cleans up. Forks go first, then
// disks, then points, with no pairing between the fork and disk lists: the
// set state they come from is unordered, so an index pairing could remove
// the boot disk of a fork that is still running while another fork's disk
// outlives it. A leftover disk without its fork (or without any fork) is
// removed here too, never orphaned forever.
func (r *provenChangeResource) cleanupRemoves(ctx context.Context, record *provenPrivate) error {
	var first error
	note := func(err error) {
		if err != nil && first == nil {
			first = err
		}
	}
	for i := len(record.ForkIDs) - 1; i >= 0; i-- {
		if err := r.removeFork(ctx, record.ForkIDs[i]); err != nil {
			note(err)
			continue
		}
		record.ForkIDs[i] = ""
	}
	for i := len(record.DiskIDs) - 1; i >= 0; i-- {
		if err := r.removeDisk(ctx, record.DiskIDs[i]); err != nil {
			note(err)
			continue
		}
		record.DiskIDs[i] = ""
	}
	for i := range record.PointIDs {
		if err := r.removePoint(ctx, record.PointIDs[i]); err != nil {
			note(err)
			continue
		}
		record.PointIDs[i] = ""
	}
	record.ForkIDs = compactIDs(record.ForkIDs)
	record.DiskIDs = compactIDs(record.DiskIDs)
	record.PointIDs = compactIDs(record.PointIDs)
	return first
}

// cleanupContext is the context cleanup runs under: the apply's values
// without its cancellation, so Ctrl+C or a failed apply still removes the
// forks it made. It inherits nothing else of the request.
func cleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
}

// compactIDs drops empty ids from a list.
func compactIDs(ids []string) []string {
	out := ids[:0]
	for _, id := range ids {
		if id != "" {
			out = append(out, id)
		}
	}
	return out
}

// withoutID returns ids without the one named: the live rollback point and
// fork C's disk are named elsewhere (rollback_point_id, the fork's own
// removal), never as leftovers.
func withoutID(ids []string, id string) []string {
	if id == "" {
		return ids
	}
	out := ids
	for i, v := range ids {
		if v == id {
			out = append(out[:i:i], ids[i+1:]...)
			break
		}
	}
	return out
}

// setOfStrings builds a set attribute from a list of ids (an empty set when
// the list is empty).
func setOfStrings(ctx context.Context, ids []string, diags *diag.Diagnostics) types.Set {
	if len(ids) == 0 {
		return types.SetNull(types.StringType)
	}
	s, d := types.SetValueFrom(ctx, types.StringType, ids)
	diags.Append(d...)
	return s
}

// stringsOfSet reads a set attribute's strings out (empty when null).
func stringsOfSet(ctx context.Context, s types.Set, diags *diag.Diagnostics) []string {
	if s.IsNull() || s.IsUnknown() {
		return nil
	}
	var out []string
	d := s.ElementsAs(ctx, &out, false)
	diags.Append(d...)
	return out
}

// extractArtifacts splits the artifact dump out of fork A's output.
func extractArtifacts(out string) (change, verify string, ok bool) {
	change, ok = artifactOf(out, "change.sh")
	if !ok {
		return "", "", false
	}
	verify, _ = artifactOf(out, "verify.txt")
	return change, verify, true
}

// artifactOf pulls one file's base64 out of the artifact dump: the bytes
// between this file's sentinel and the next (another file's, or the dump's
// end marker).
func artifactOf(out, name string) (string, bool) {
	_, after, found := strings.Cut(out, "===ARTIFACT:"+name+"===\n")
	if !found {
		return "", false
	}
	end := strings.Index(after, "===ARTIFACT:")
	endDash := strings.Index(after, "===ARTIFACT-END===")
	if endDash >= 0 && (end < 0 || endDash < end) {
		end = endDash
	}
	if end < 0 {
		return "", false
	}
	b64 := after[:end]
	raw, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(b64), ""))
	if err != nil {
		return "", false
	}
	return string(raw), true
}

// carriesKey reports whether s holds an agent credential: such a script or
// output is refused before it can reach production or the state.
func carriesKey(s, llmKey, sshKey string) bool {
	return (llmKey != "" && strings.Contains(s, llmKey)) ||
		(sshKey != "" && strings.Contains(s, sshKey))
}

// writeMachineFile puts one file on a machine through exec stdin.
func writeMachineFile(ctx context.Context, c client.Client, machineID, path, content string) error {
	res, err := c.ExecMachine(ctx, machineID, []string{"sh", "-c",
		"mkdir -p \"$(dirname \"" + path + "\")\" && cat > \"" + path + "\""}, []byte(content), time.Minute)
	if err != nil {
		return fmt.Errorf("write %s on %s: %w", path, machineID, err)
	}
	if !res.Ok() {
		return fmt.Errorf("write %s on %s: exited %d: %s", path, machineID, res.ExitCode, res.Tail("stderr", 400))
	}
	return nil
}

// readMarker reads the promotion marker's payload from production ("" when
// none is there).
func readMarker(ctx context.Context, c client.Client, machineID string) (string, error) {
	res, err := c.ExecMachine(ctx, machineID, []string{"sh", "-c",
		// The sentinel separates "no file" from "unreadable": missing is
		// fine, anything else (permissions, a directory in the way) fails
		// the read loudly instead of reading as no marker — a failed read
		// must never look like "no promotion stands here".
		"if [ -e " + shQuote(provenMarkerPath) + " ]; then cat " + shQuote(provenMarkerPath) +
			" || exit 91; else printf nomarker; fi"}, nil, time.Minute)
	if err != nil {
		return "", fmt.Errorf("read the promotion marker on %s: %w", machineID, err)
	}
	if !res.Ok() {
		return "", fmt.Errorf("read the promotion marker on %s: exited %d: %s", machineID, res.ExitCode, res.Tail("stderr", 400))
	}
	out := strings.TrimSpace(res.Tail("stdout", 64))
	if out == "nomarker" {
		return "", nil
	}
	return out, nil
}

// readDoneStamp reads a marker-sibling file's content from production (""
// when none is there): the `.done` completion stamp and the `.ran` run
// proof are both written only after the production run passed, and both
// carry the proof_id of the change that completed. A file only counts once
// its content matches the proof asked about — a bare existing file says
// nothing, and content another proof left behind must never read as this
// promotion's evidence. Like readMarker, a read that fails is an error
// that says so, never "".
func readDoneStamp(ctx context.Context, c client.Client, machineID, path string) (string, error) {
	res, err := c.ExecMachine(ctx, machineID, []string{"sh", "-c",
		"if [ -e " + shQuote(path) + " ]; then cat " + shQuote(path) +
			" || exit 91; else printf nostamp; fi"}, nil, time.Minute)
	if err != nil {
		return "", fmt.Errorf("read %s on %s: %w", path, machineID, err)
	}
	if !res.Ok() {
		return "", fmt.Errorf("read %s on %s: exited %d: %s", path, machineID, res.ExitCode, res.Tail("stderr", 400))
	}
	out := strings.TrimSpace(res.Tail("stdout", 64))
	if out == "nostamp" {
		return "", nil
	}
	return out, nil
}

// tmpName is the sibling temp path writeMachineFileAtomic stages through.
func tmpName(path string) string { return path + ".tmp" }

// writeMachineFileAtomic writes one file through a sibling temp file and a
// rename, so a run that dies mid-write never leaves a half-written file
// under the real name — a cut-off promotion marker would be unreadable as
// either this change's or another's without the prefix check that retries
// it. The temp file sits in the same directory, so the rename is a same-
// filesystem rename, the one the kernel does atomically. The rename refuses
// a symlink at the destination: a marker path turned into a symlink (by
// whatever wrote it) must not redirect the provider's writes elsewhere on
// the machine.
func writeMachineFileAtomic(ctx context.Context, c client.Client, machineID, path, content string) error {
	// A symlink at the temp name would take the content write into
	// whatever it points at, and a directory in its place fails the write —
	// refused here, before anything is staged. The real path's symlink
	// check rides with the rename below. The directory exists or the
	// content write's mkdir -p makes it.
	if err := refuseMachineSymlink(ctx, c, machineID, tmpName(path)); err != nil {
		return err
	}
	// The content stages through the sibling temp file first: the rename
	// below only ever moves a fully written file.
	if err := writeMachineFile(ctx, c, machineID, tmpName(path), content); err != nil {
		return err
	}
	// The check rides with the rename: a real file passes; a symlink fails
	// (-h tests the link itself) and the write is refused before the mv.
	res, err := c.ExecMachine(ctx, machineID, []string{"sh", "-c",
		"if [ -h " + shQuote(path) + " ]; then echo " + shQuote("refusing: "+path+" is a symlink") + " >&2; exit 92; fi; " +
			"mv -f " + shQuote(tmpName(path)) + " " + shQuote(path)}, nil, time.Minute)
	if err != nil {
		return fmt.Errorf("move %s into place on %s: %w", path, machineID, err)
	}
	if !res.Ok() {
		return fmt.Errorf("move %s into place on %s: exited %d: %s", path, machineID, res.ExitCode, res.Tail("stderr", 400))
	}
	return nil
}

// refuseMachineSymlink fails the write when the path is a symlink, before
// any content is written through it.
func refuseMachineSymlink(ctx context.Context, c client.Client, machineID, path string) error {
	res, err := c.ExecMachine(ctx, machineID, []string{"sh", "-c",
		"if [ -h " + shQuote(path) + " ]; then echo " + shQuote("refusing: "+path+" is a symlink") + " >&2; exit 92; fi"}, nil, time.Minute)
	if err != nil {
		return fmt.Errorf("check %s on %s: %w", path, machineID, err)
	}
	if !res.Ok() {
		return fmt.Errorf("check %s on %s: exited %d: %s", path, machineID, res.ExitCode, res.Tail("stderr", 400))
	}
	return nil
}

// redactKeys replaces every occurrence of the agent's credentials in s with
// a marker, so an agent that echoed its stdin (task and keys) and then
// failed cannot leak the keys through an error's quoted output.
func redactKeys(s, llmKey, sshKey string) string {
	if llmKey != "" {
		s = strings.ReplaceAll(s, llmKey, "[redacted]")
	}
	if sshKey != "" {
		s = strings.ReplaceAll(s, sshKey, "[redacted]")
	}
	return s
}

// agentOutputTail is what a failed agent run quotes in its error, with the
// agent's credentials redacted: the tail can hold anything the agent or its
// driver printed, including an echoed stdin that carried the keys.
func agentOutputTail(res client.ExecResult, llmKey, sshKey string) string {
	// Redact before truncating, so a key straddling the tail boundary
	// cannot leave a fragment behind.
	if t := redactKeys(string(res.Stderr), llmKey, sshKey); t != "" {
		return ": " + tailString(t, 400)
	}
	if t := redactKeys(string(res.Stdout), llmKey, sshKey); t != "" {
		return ": " + tailString(t, 400)
	}
	return ""
}

func tailString(s string, n int) string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

// checkOutputTail is the check's own verdict, the last line it printed,
// with the agent's credentials redacted: the check runs beside the script
// the agent wrote, and output quoting an echoed credential must not carry
// it through a diagnostic into plan output.
func checkOutputTail(res client.ExecResult, llmKey, sshKey string) string {
	return lastLine(redactKeys(res.Tail("stdout", 4000), llmKey, sshKey))
}

// lastLine returns the final non-empty line of s, cut to 300 characters:
// the check's verdict ("CHECK-FAIL: marker says …") is what the runner
// prints last, so that — not a first banner line — is what a failed proof
// or promotion names.
func lastLine(s string) string {
	s = strings.TrimRight(s, " \t\n\r")
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}

func (r *provenChangeResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var cfg provenChangeModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// The whole flow is only as good as its check: one that cannot tell the
	// wanted end state from a careless change proves nothing. This is a
	// shape check, not a content check — the proof is still the fork run.
	if !cfg.Check.IsNull() && !cfg.Check.IsUnknown() && len(strings.TrimSpace(cfg.Check.ValueString())) < 40 {
		resp.Diagnostics.AddAttributeError(path.Root("check"), "Check too small to be a proof",
			"The check is what tells the wanted end state from a careless change, and this one is too small "+
				"to do that. Write a check that looks at the real thing the task is about — the service's "+
				"answer, the file's contents, the marker's fields — and says on stdout what is wrong when it is.")
	}
	// A script that pipes a fetched script into a shell, or installs
	// packages without a version pin, binds its proof to whatever the remote
	// serves at run time — the proof then covers a moving target. This is a
	// warning, not a refusal: a pinned, legitimate fetch may be exactly what
	// the change is.
	for _, attr := range []struct{ name, value string }{
		{"task", cfg.Task.ValueString()},
		{"agent_command", cfg.AgentCommand.ValueString()},
	} {
		if cfg.Task.IsNull() || cfg.Task.IsUnknown() || cfg.AgentCommand.IsNull() || cfg.AgentCommand.IsUnknown() {
			continue
		}
		for _, w := range provenScriptLint(attr.value) {
			resp.Diagnostics.AddAttributeWarning(path.Root(attr.name), "Change may not be reproducible", w)
		}
	}
}

// provenScriptLint returns warnings for patterns that bind a change's
// behavior to an unpinned remote: piping a fetched script straight into a
// shell, and a package install whose command line names no version pin
// ('=' — pkg=1.2.3 for apt, pkg=1.2 for apk). Both make a later run do
// something the earlier proof never covered.
func provenScriptLint(s string) []string {
	var out []string
	low := strings.ToLower(s)
	if (strings.Contains(low, "curl") || strings.Contains(low, "wget")) &&
		(strings.Contains(low, "| sh") || strings.Contains(low, "|sh") ||
			strings.Contains(low, "| bash") || strings.Contains(low, "|bash")) {
		out = append(out, "pipes a fetched script straight into a shell; whatever the remote serves at "+
			"run time is what runs and what the proof covers. Download first, verify a checksum, then run.")
	}
	if (strings.Contains(low, "apt-get install") || strings.Contains(low, "apt install") ||
		strings.Contains(low, "apk add") || strings.Contains(low, "dnf install") ||
		strings.Contains(low, "yum install")) && !strings.Contains(low, "=") {
		out = append(out, "installs packages without a version pin; a later run gets different versions "+
			"and the earlier proof says nothing about them. Pin versions for the proof to mean the same change every run.")
	}
	return out
}

func (r *provenChangeResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan provenChangeModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	record := provenPrivate{}
	// The configuration's labels and tags reach every helper this apply
	// makes; the marker label (proven-change=…) joins them per helper kind.
	cfgLabels := map[string]string{}
	if !plan.Labels.IsNull() && !plan.Labels.IsUnknown() {
		d := plan.Labels.ElementsAs(ctx, &cfgLabels, false)
		if d.HasError() {
			resp.Diagnostics.Append(d...)
			return
		}
	}
	cfgTags := []string{}
	if !plan.Tags.IsNull() && !plan.Tags.IsUnknown() {
		d := plan.Tags.ElementsAs(ctx, &cfgTags, false)
		if d.HasError() {
			resp.Diagnostics.Append(d...)
			return
		}
	}
	nameBase := plan.Name.ValueString()
	if nameBase == "" {
		nameBase = provenNameBase
	}
	// Each fork carries its own name: fork A the agent's workshop ("-pc-a"),
	// fork B the clean proof fork ("-pc-b"). A single closure naming both
	// would put two "-pc-a" machines on the cluster — indistinguishable in
	// `vx machine list`, and the label hunt in a failed apply's cleanup would
	// name one machine where two exist.
	forkADesc := func() client.Described {
		labels, tags := provenForkLabels(cfgLabels, cfgTags)
		return provenDescribed(provenForkName(nameBase, provenForkAgent), labels, tags)
	}
	forkBDesc := func() client.Described {
		labels, tags := provenForkLabels(cfgLabels, cfgTags)
		return provenDescribed(provenForkName(nameBase, provenForkProof), labels, tags)
	}
	pointDesc := func() client.Described {
		labels, tags := provenPointLabels(cfgLabels, cfgTags)
		return provenDescribed(provenForkName(nameBase, "-pc-point"), labels, tags)
	}
	// An approve in the create plan cannot do anything: the proof does not
	// exist yet, so there is no proof_id to match. Refuse it loudly instead
	// of silently storing it (a silent store also pinned the approve in
	// state, so no later apply ever saw a change to promote with).
	if !plan.Approve.IsNull() && !plan.Approve.IsUnknown() && plan.Approve.ValueString() != "" {
		resp.Diagnostics.AddError("Approve cannot be set on create",
			"virtax_proven_change must prove a script before anything can be approved: the create apply runs "+
				"without approve (empty), reads script and proof_id from the resulting state, and only the next "+
				"apply, with approve set to that proof_id, promotes. Remove approve from this apply and run it again.")
		return
	}

	// One capture of production, from which every fork of this apply is cut.
	// Production itself is never written to in this apply.
	proofPoint, err := r.capturePoint(ctx, plan.MachineID.ValueString(),
		provenForkName(nameBase, "-pc-point"), &record, pointDesc)
	if err != nil {
		r.failCreate(ctx, resp, plan, nameBase, record, "Capture point failed", err)
		return
	}

	// Fork A: the agent's workshop. The agent gets the task and credentials
	// on stdin and the driver wraps its command; its artifacts come back on
	// the exec's stdout.
	forkA, _, err := r.forkFromPoint(ctx, proofPoint,
		provenForkName(nameBase, provenForkAgent), &record, forkADesc, nil)
	if err != nil {
		r.failCreate(ctx, resp, plan, nameBase, record, "Fork A failed", err)
		return
	}
	llmKey, sshKey := agentKeys()
	agentRes, err := r.client.ExecMachine(ctx, forkA.ID, []string{"sh", "-c",
		provenAgentDriver(plan.AgentCommand.ValueString())},
		[]byte(provenAgentStdin(plan.Task.ValueString(), llmKey, sshKey)), provenAgentScriptTimeout)
	if err != nil {
		r.failCreate(ctx, resp, plan, nameBase, record, "Agent run failed", err)
		return
	}
	if !agentRes.Ok() {
		r.failCreate(ctx, resp, plan, nameBase, record, "Agent run failed",
			fmt.Errorf("the agent exited %d%s", agentRes.ExitCode, agentOutputTail(agentRes, llmKey, sshKey)))
		return
	}
	change, verify, ok := extractArtifacts(agentRes.Tail("stdout", 4<<20))
	if !ok {
		r.failCreate(ctx, resp, plan, nameBase, record, "Agent produced no change script",
			fmt.Errorf("no change.sh artifact came back from fork A%s", agentOutputTail(agentRes, llmKey, sshKey)))
		return
	}
	if carriesKey(change, llmKey, sshKey) || (verify != "" && carriesKey(verify, llmKey, sshKey)) {
		r.failCreate(ctx, resp, plan, nameBase, record, "Agent leaked a credential",
			fmt.Errorf("the change script or its verify output carries an agent credential; "+
				"the script is refused and nothing was proven"))
		return
	}

	// Fork B: a clean fork of the same point. The script runs there without
	// the agent, then the check; that is the proof. The promotion marker is
	// written here too, before the script runs: identical to production's,
	// so a script cannot tell fork B from production by probing the marker
	// and behave differently — the fork the proof was earned on is
	// environment-identical to the machine that will run it. It is removed
	// with the fork, so it never reads as a promotion on anything else.
	var extraDisks []string
	forkB, _, err := r.forkFromPoint(ctx, proofPoint,
		provenForkName(nameBase, provenForkProof), &record, forkBDesc, &extraDisks)
	if err != nil {
		r.failCreate(ctx, resp, plan, nameBase, record, "Fork B failed", err)
		return
	}
	if len(extraDisks) > 0 {
		resp.Diagnostics.AddWarning("Point holds disks besides boot",
			fmt.Sprintf("the captured point also holds %s; the proof fork ran the boot disk's state only. "+
				"A change that must cover those disks needs a check that reads them in production.",
				strings.Join(extraDisks, ", ")))
	}
	proofIDB := proofID(change, plan.MachineID.ValueString(), plan.Check.ValueString())
	if err := writeMachineFileAtomic(ctx, r.client, forkB.ID, provenMarkerPath, proofIDB); err != nil {
		r.failCreate(ctx, resp, plan, nameBase, record, "Stage the proof marker failed", err)
		return
	}
	if err := writeMachineFile(ctx, r.client, forkB.ID, provenScriptPath, change); err != nil {
		r.failCreate(ctx, resp, plan, nameBase, record, "Stage the change script failed", err)
		return
	}
	proofRes, err := r.client.ExecMachine(ctx, forkB.ID, []string{"sh", "-c",
		provenRunnerScript(plan.Check.ValueString(), "")}, nil, provenScriptTimeout)
	if err != nil {
		r.failCreate(ctx, resp, plan, nameBase, record, "Proof run failed", err)
		return
	}
	if !proofRes.Ok() {
		r.failCreate(ctx, resp, plan, nameBase, record, "Proof run failed",
			fmt.Errorf("the change script or its check failed on the clean fork: %s%s",
				checkOutputTail(proofRes, llmKey, sshKey), verifyNote(verify)))
		return
	}

	// Proven. Forks A and B and the proof point go away; the promotion
	// captures its own from production.
	cleanupCtx, cancel := cleanupContext(ctx)
	cleanup := r.cleanupRemoves(cleanupCtx, &record)
	cancel()
	if cleanup != nil {
		resp.Diagnostics.AddWarning("Fork cleanup incomplete",
			"The change is proven, but removing the helper machines failed; the next apply or destroy retries: "+cleanup.Error())
	}

	model := plan
	proof := proofID(change, plan.MachineID.ValueString(), plan.Check.ValueString())
	model.ID = types.StringValue("pcv-" + proof)
	model.Script = types.StringValue(change)
	model.ProofID = types.StringValue(proof)
	model.Status = types.StringValue(provenStatusProven)
	model.RollbackPointID = types.StringNull()
	model.LeftoverForks = setOfStrings(ctx, record.ForkIDs, &resp.Diagnostics)
	model.LeftoverDisks = setOfStrings(ctx, record.DiskIDs, &resp.Diagnostics)
	model.LeftoverPoints = setOfStrings(ctx, record.PointIDs, &resp.Diagnostics)
	// The described attributes stay what the plan asked for: the helper
	// machines and points carry them on the cluster, but the change itself
	// is no cluster object to read them back from. An unknown (not
	// configured) value becomes the empty collection, exactly what the
	// cluster would report for none. An omitted name becomes the base the
	// helpers were actually named on, so the state answers what the apply
	// did.
	if plan.Labels.IsUnknown() {
		model.Labels = labelsValue(ctx, nil)
	}
	if plan.Tags.IsUnknown() {
		model.Tags = listValue(nil)
	}
	if plan.Name.IsUnknown() || plan.Name.IsNull() {
		model.Name = types.StringValue(nameBase)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, model)...)
}

// failCreate is Create's error path: cleanup runs detached from the
// request's context. When the cleanup removed everything, the state stays
// empty — the create retries whole and nothing of the proof survives. When
// it could not, the leftovers' ids are written into the state's leftover_*
// sets (the state goes out tainted): an id only the warning named would be
// lost, and the label hunt is a last resort, not the plan. Either way the
// error is reported.
func (r *provenChangeResource) failCreate(ctx context.Context, resp *resource.CreateResponse, plan provenChangeModel, nameBase string, record provenPrivate, summary string, err error) {
	cleanupCtx, cancel := cleanupContext(ctx)
	cleanup := r.cleanupRemoves(cleanupCtx, &record)
	cancel()
	if cleanup != nil {
		out := plan
		out.ID = types.StringNull()
		out.Script = types.StringNull()
		out.ProofID = types.StringNull()
		out.Status = types.StringNull()
		out.RollbackPointID = types.StringNull()
		out.Approve = types.StringValue("")
		out.LeftoverForks = setOfStrings(ctx, record.ForkIDs, &resp.Diagnostics)
		out.LeftoverDisks = setOfStrings(ctx, record.DiskIDs, &resp.Diagnostics)
		out.LeftoverPoints = setOfStrings(ctx, record.PointIDs, &resp.Diagnostics)
		// The same normalizations as a successful create: an unknown or
		// null name becomes the base the helpers carried, unknown
		// collections become the empty ones.
		if out.Name.IsUnknown() || out.Name.IsNull() {
			out.Name = types.StringValue(nameBase)
		}
		if out.Labels.IsUnknown() {
			out.Labels = labelsValue(ctx, nil)
		}
		if out.Tags.IsUnknown() {
			out.Tags = listValue(nil)
		}
		resp.Diagnostics.Append(resp.State.Set(ctx, out)...)
		resp.Diagnostics.AddWarning("Cleanup incomplete",
			"The helper machines, disks or points of the failed proof could not all be removed; their ids are in "+
				"this state's leftover_forks, leftover_disks and leftover_points sets and the next apply or destroy "+
				"retries them (they also carry the labels proven-change=fork and proven-change=rollback): "+
				cleanup.Error())
	}
	resp.Diagnostics.AddError(summary, err.Error())
}

func verifyNote(verify string) string {
	if verify == "" {
		return ""
	}
	return " (the agent's verify output: " + firstLine(verify) + ")"
}

func (r *provenChangeResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state provenChangeModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// The change lives in this state and in the marker the promotion wrote
	// on production; the cluster holds no object of its own. The read
	// verifies what a promoted change still stands on — the machine, the
	// rollback point, the marker and its stamp — and reports everything
	// that no longer holds as drift. Drift never reads as a clean bill:
	// these are diagnostics, and the state stays so destroy keeps its
	// cleanup duties.
	machine, machineErr := r.client.GetMachine(ctx, state.MachineID.ValueString())
	if machineErr != nil && gone(machineErr) {
		// The machine is gone: the change can neither be promoted nor run
		// again, but its rollback point and helper leftovers still hold on
		// the cluster. Dropping the state here would orphan them silently —
		// no owner, no retry — so the state stays and the diagnostic names
		// the way out: destroy this resource (its destroy removes the point
		// and retries the leftovers), or find what survived by its labels.
		resp.Diagnostics.AddWarning("Machine gone",
			fmt.Sprintf("the machine this change was proven against (%s) no longer exists; the change can "+
				"neither be promoted nor re-run. Its rollback point and any helper leftovers still hold on "+
				"the cluster. Destroy this resource to remove them (a failed removal is retried by the next "+
				"destroy), or find them on the cluster by their labels proven-change=rollback and "+
				"proven-change=fork.", state.MachineID.ValueString()))
		return
	}
	// A machine whose phase cannot serve the exec stream (stopped, paused,
	// hibernated) fails every marker and stamp read. That is the machine's
	// power state, not drift in the promotion record: reading it as a failed
	// promotion record would report an error on every refresh of a change
	// whose machine is merely off. The phase is reported as a warning and
	// the state stays — the marker is verified again once the machine runs.
	if machineErr == nil && machine != nil && machine.Phase != "running" {
		resp.Diagnostics.AddWarning("Machine is not running",
			fmt.Sprintf("the machine this change was proven against (%s) is %s, so the promotion marker on "+
				"it cannot be read and this change's record is not verified. A machine that is not running "+
				"is not drift: start it to have the marker checked again.", state.MachineID.ValueString(), machine.Phase))
		return
	}
	// A promoted change's rollback point is the way out of a failed run: its
	// vanishing out of band is drift, not a quiet downgrade of the record.
	if state.Status.ValueString() == provenStatusPromoted && !state.RollbackPointID.IsNull() {
		if _, err := r.client.GetPoint(ctx, state.RollbackPointID.ValueString()); gone(err) {
			resp.Diagnostics.AddWarning("Rollback point is gone",
				fmt.Sprintf("the rollback point %s of this promoted change no longer exists: the way out of a "+
					"failed production run is gone with it. The point may have been removed out of band; this "+
					"resource's state still names it.", state.RollbackPointID.ValueString()))
		}
	}
	if state.ProofID.ValueString() == "" {
		// Nothing proven yet (a state a failed create left): the marker holds
		// nothing of this change's, so there is no drift to look for.
		return
	}
	marker, err := readMarker(ctx, r.client, state.MachineID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Read promotion marker failed", err.Error())
		return
	}
	if marker == "" {
		if state.Status.ValueString() == provenStatusPromoted {
			resp.Diagnostics.AddWarning("Promotion marker is gone",
				"production no longer holds this change's promotion marker: the record that the run happened "+
					"and passed is gone. A different change can now promote without this one being cleared, "+
					"and this resource cannot verify its promotion any more.")
		}
		return
	}
	if marker != state.ProofID.ValueString() {
		resp.Diagnostics.AddWarning("Promotion marker holds another change",
			fmt.Sprintf("production holds the promotion marker %q, not this change's proof %q: another change "+
				"was promoted after this one (or the marker was moved). This resource cannot promote again "+
				"while that marker stands.", marker, state.ProofID.ValueString()))
		return
	}
	// This change's marker stands. A promoted change's stamp beside it must
	// say the run completed; anything else is a promotion whose record is
	// unfinished, which the next approved apply picks up.
	if state.Status.ValueString() == provenStatusPromoted {
		stamp, derr := readDoneStamp(ctx, r.client, state.MachineID.ValueString(), provenMarkerPath+".done")
		if derr != nil {
			resp.Diagnostics.AddError("Read promotion marker failed", derr.Error())
			return
		}
		if stamp != state.ProofID.ValueString() {
			resp.Diagnostics.AddWarning("Promotion stamp does not hold the proof",
				"production holds this change's marker but its completion stamp is missing or names another "+
					"proof: the recorded promotion is unfinished. The next approved apply runs the script again.")
		}
	}
}

func (r *provenChangeResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state provenChangeModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// Only approve ever reaches Update. A promotion needs a proven script
	// and an approve that names its proof_id. A disapproved resource holds
	// its proof too: the wrong approve only marked the refusal, and the
	// matching approve after it must promote — a typo must not force a
	// replace and a full re-proof. A promoted resource may have its approve
	// re-asserted (it was cleared and set again): the marker check below
	// answers that no-op, not this gate.
	// applyDescribed lands the plan's name, labels and tags in the state.
	// They are configuration an Update applies in place (only machine_id,
	// task, agent_command and check replace), so every Update path — the
	// empty-approve no-op and the refused approve included — must carry
	// them, or a labels-only change would silently plan forever.
	applyDescribed := func(out *provenChangeModel) {
		if !plan.Name.IsUnknown() {
			out.Name = plan.Name
		}
		if !plan.Labels.IsUnknown() {
			out.Labels = plan.Labels
		}
		if !plan.Tags.IsUnknown() {
			out.Tags = plan.Tags
		}
	}
	// The state's proof_id must still be this script's proof: a state edited
	// by hand (or a provider bug) that renamed the proof could otherwise
	// promote a script no fork ever proved. Recomputed before anything runs,
	// against the machine and check the state names.
	recomputed := proofID(state.Script.ValueString(), state.MachineID.ValueString(), state.Check.ValueString())
	if recomputed != state.ProofID.ValueString() {
		resp.Diagnostics.AddError("Proof integrity failed",
			fmt.Sprintf("script, machine_id and check in state hash to proof %q, but state names proof %q: "+
				"the state does not describe the proof it claims. Read the script from state, decide, and "+
				"approve the proof_id the state reports — or replace the resource for a fresh capture.",
				recomputed, state.ProofID.ValueString()))
		return
	}
	llmKey, sshKey := agentKeys()
	approve := plan.Approve.ValueString()
	if approve == "" {
		// The approve was taken away again: the proof stays, the gate clears.
		// This is a no-op whatever the status is — a promoted change keeps
		// its status, its marker and its rollback point — but a name, labels
		// or tags change in the same plan still applies in place.
		//
		// The approve the state records mirrors the plan's shape, not a
		// forced "": an omitted approve plans null (the attribute has no
		// UseStateForUnknown), and writing "" over that null pins a value
		// the configuration does not carry — the null-vs-"" pair never
		// converges, so every later apply of the unchanged configuration
		// plans the same in-place diff forever.
		out := state
		out.Approve = plan.Approve
		applyDescribed(&out)
		resp.Diagnostics.Append(resp.State.Set(ctx, out)...)
		return
	}
	switch status := state.Status.ValueString(); status {
	case provenStatusProven, provenStatusDisapproved, provenStatusPromoted:
		// The approve can act on all three: prove-and-promote, recover from
		// a refused approve, or re-assert a promotion already done.
	default:
		resp.Diagnostics.AddError("Promotion refused",
			fmt.Sprintf("status is %q, not %q: there is no proven script to promote. Capture the change "+
				"again (apply the create) and approve the new proof_id.",
				status, provenStatusProven))
		return
	}
	// A promoted change whose marker vanished must not silently re-run: the
	// marker is the record that the promotion stands, and its absence means
	// someone (or something) removed it. The rollback point also predates
	// any new capture this apply would make, so a fresh capture here would
	// photograph the unexplained state and discard the real way out. A
	// human decides first.
	if state.Status.ValueString() == provenStatusPromoted && !state.RollbackPointID.IsNull() {
		marker, merr := readMarker(ctx, r.client, state.MachineID.ValueString())
		if merr != nil {
			resp.Diagnostics.AddError("Read promotion marker failed", merr.Error())
			return
		}
		if marker == "" {
			resp.Diagnostics.AddError("Promotion marker is gone",
				fmt.Sprintf("this change is promoted but production no longer holds its promotion marker: "+
					"the record that the run happened and passed is gone, and the reason it is gone is "+
					"unknown. The script is NOT run again and the rollback point %s is kept as it is — "+
					"find out what removed the marker before applying anything here.",
					state.RollbackPointID.ValueString()))
			return
		}
	}
	if approve != state.ProofID.ValueString() {
		// The wrong proof: refuse and mark the resource disapproved, every
		// computed value kept. A correct approve after still promotes. The
		// described attributes still apply in place: they are configuration
		// like any other, and the refusal only decides the status.
		out := state
		out.Approve = types.StringValue(approve)
		out.Status = types.StringValue(provenStatusDisapproved)
		applyDescribed(&out)
		resp.Diagnostics.Append(resp.State.Set(ctx, out)...)
		resp.Diagnostics.AddError("Approve refused",
			fmt.Sprintf("approve names proof %q but the proven script's proof_id is %q: the script in state "+
				"is not what the approve decided on. Read script from the state, decide, and approve its "+
				"proof_id.", approve, state.ProofID.ValueString()))
		return
	}
	// A marker on production says another change ran here. This script's own
	// marker with a matching .done stamp means the run completed: nothing
	// runs twice. The check reads the machine, not the status: an approve
	// re-asserted on a promoted resource (cleared, then set again) lands
	// here too and is answered the same no-op. It is read before the
	// cleanup record is built, because a completed or unfinished run decides
	// the fate of the rollback point: a no-op keeps it, a retry of an
	// unfinished run keeps it (it predates the run, so it is still the live
	// way out), and only a fresh capture replaces it — after the new capture
	// exists, never before.
	existing, err := readMarker(ctx, r.client, state.MachineID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Read promotion marker failed", err.Error())
		return
	}
	// The stamp read comes after the marker read, so a marker-less machine
	// never pays for the second exec.
	stamp := ""
	if existing != "" {
		var derr error
		stamp, derr = readDoneStamp(ctx, r.client, state.MachineID.ValueString(), provenMarkerPath+".done")
		if derr != nil {
			resp.Diagnostics.AddError("Read promotion marker failed", derr.Error())
			return
		}
	}
	// The stamp counts only when it names this proof: a stamp with other
	// content (another change's proof_id, or anything else) is a stale stamp
	// a failed earlier run or an old promotion left, never evidence that
	// this promotion completed.
	alreadyDone := existing == state.ProofID.ValueString() && stamp == state.ProofID.ValueString()
	// An unfinished run — this proof's marker without its stamp (absent, or
	// holding other content) — is what the retry below picks up, and it
	// always runs the script again. The `.ran` file the runner writes after
	// a passing check is evidence on the machine's disk, never a decision
	// input: when the stamp is missing, the provider cannot tell a `.ran`
	// this run's own lifecycle wrote from one an earlier life of an
	// identical promotion (or a fork restored from a point captured after a
	// run) wrote — so no file proves the run passed here. A run that passed
	// but lost its stamp before the provider could write one runs again;
	// the script is required to be idempotent-shaped anyway.
	unfinished := existing == state.ProofID.ValueString() && !alreadyDone
	// A torn marker — a strict prefix of this proof (a cut-off write) and
	// not the whole proof, which the unfinished case above already covers —
	// is retryable too: the marker write is re-done atomically below.
	tornMarker := existing != "" && existing != state.ProofID.ValueString() &&
		strings.HasPrefix(state.ProofID.ValueString(), existing)

	// The previous apply's leftovers go first: their ids are read out of the
	// state's leftover_* sets and removed here.
	record := provenPrivate{
		ForkIDs:  stringsOfSet(ctx, state.LeftoverForks, &resp.Diagnostics),
		DiskIDs:  stringsOfSet(ctx, state.LeftoverDisks, &resp.Diagnostics),
		PointIDs: stringsOfSet(ctx, state.LeftoverPoints, &resp.Diagnostics),
	}
	// The rollback point is named by rollback_point_id, never by a leftover
	// set: strip it defensively, so a state an older apply wrote wrong (the
	// rollback id inside leftover_points) cannot see its way out cleaned as
	// stale. A fresh capture below removes the old point explicitly, after
	// the new one exists.
	if !state.RollbackPointID.IsNull() {
		record.PointIDs = withoutID(record.PointIDs, state.RollbackPointID.ValueString())
	}
	if err := r.cleanupStale(ctx, &record); err != nil {
		resp.Diagnostics.AddWarning("Stale helper cleanup incomplete", err.Error())
	}

	out := state
	out.Approve = types.StringValue(approve)
	// From here to the end of the function the approve is a retryable
	// claim: if this apply fails on the cluster's side (a capture, a fork,
	// a stage, a run that never finished), the state must keep the proof
	// and RESET the approve to what the state carried, so the unchanged
	// configuration still plans a diff and the next apply can retry the
	// promotion. Leaving the approve in the state on these paths would
	// make the re-apply a no-op ("already handled") with nothing retried.
	// The disapproved path above and the already-done no-op path below
	// keep the approve the plan carries, on purpose: the first marks a
	// human decision, the second a completed promotion.
	retryApprove := state.Approve
	out.RollbackPointID = state.RollbackPointID
	// name, labels and tags are configuration an Update applies in place
	// (only machine_id, task, agent_command and check replace), so the
	// plan's values land in the state instead of being dropped.
	applyDescribed(&out)
	out.LeftoverForks = setOfStrings(ctx, record.ForkIDs, &resp.Diagnostics)
	out.LeftoverDisks = setOfStrings(ctx, record.DiskIDs, &resp.Diagnostics)
	out.LeftoverPoints = setOfStrings(ctx, record.PointIDs, &resp.Diagnostics)
	if alreadyDone {
		// The promotion already stands: keep the status the state reports
		// (promoted, or proven when the state somehow lagged) and everything
		// else — the marker and the rollback point stay. The rollback point
		// was stripped from the cleanup record above, so it must go back
		// into the state explicitly.
		out.Status = types.StringValue(provenStatusPromoted)
		if !state.RollbackPointID.IsNull() {
			out.RollbackPointID = state.RollbackPointID
		}
		resp.Diagnostics.Append(resp.State.Set(ctx, out)...)
		resp.Diagnostics.AddWarning("Already promoted",
			"Production already holds this script's completed promotion marker; the script was not run again.")
		return
	}
	if existing != "" && !tornMarker {
		// This script's marker without the stamp: the run never completed —
		// the retry below runs the script again (no machine file is a
		// substitute for a run this apply observed). A torn prefix of this
		// proof: retry below, the marker write is redone. Another script's
		// marker: refused.
		if existing != state.ProofID.ValueString() {
			// Another change's marker: this promotion never ran. Reset the
			// approve like every other retryable failure, so the next apply
			// (after the human removed the other marker) still plans the
			// promotion instead of reading as already handled.
			out.Approve = retryApprove
			resp.Diagnostics.Append(resp.State.Set(ctx, out)...)
			resp.Diagnostics.AddError("Promotion refused",
				fmt.Sprintf("production holds the promotion marker %q of another change; remove that marker "+
					"(or that change's resource) before promoting this one.", existing))
			return
		}
		resp.Diagnostics.AddWarning("Retrying an unfinished promotion",
			"Production holds this script's marker but no completed-run stamp; the promotion runs again.")
	}

	// The configuration's labels and tags reach the helpers this apply
	// makes (the rollback point and fork C), as in Create.
	cfgLabels := map[string]string{}
	if !plan.Labels.IsNull() && !plan.Labels.IsUnknown() {
		d := plan.Labels.ElementsAs(ctx, &cfgLabels, false)
		if d.HasError() {
			resp.Diagnostics.Append(d...)
			return
		}
	}
	cfgTags := []string{}
	if !plan.Tags.IsNull() && !plan.Tags.IsUnknown() {
		d := plan.Tags.ElementsAs(ctx, &cfgTags, false)
		if d.HasError() {
			resp.Diagnostics.Append(d...)
			return
		}
	}
	nameBase := plan.Name.ValueString()
	if nameBase == "" {
		nameBase = state.Name.ValueString()
	}
	if nameBase == "" {
		nameBase = provenNameBase
	}
	forkDesc := func() client.Described {
		labels, tags := provenForkLabels(cfgLabels, cfgTags)
		return provenDescribed(provenForkName(nameBase, provenForkRetest), labels, tags)
	}
	pointDesc := func() client.Described {
		labels, tags := provenPointLabels(cfgLabels, cfgTags)
		return provenDescribed(provenForkName(nameBase, "-pc-rollback"), labels, tags)
	}

	// The rollback point: production as it is now, kept until destroy. A
	// retry of an unfinished run reuses the point the failed attempt
	// captured — it predates the run, so it is still the live way out, and
	// a fresh capture now would photograph the half-applied change. Any
	// other path captures fresh; the record carries any id cleanup could
	// not remove, and the new capture joins it the moment its id is known,
	// so no path orphans it.
	var rollback string
	if unfinished && !state.RollbackPointID.IsNull() {
		rollback = state.RollbackPointID.ValueString()
		out.RollbackPointID = state.RollbackPointID
	} else {
		var err error
		rollback, err = r.capturePoint(ctx, state.MachineID.ValueString(),
			provenForkName(nameBase, "-pc-rollback"), &record, pointDesc)
		if err != nil {
			// capturePoint may have appended the half-created point's id
			// to the record (the cluster can return the point beside an
			// error), and this path may have removed the previous apply's
			// stale helpers just above. Those ids are the next apply's
			// cleanup duties: they go to the state here, before the
			// error — writeState is not yet in scope, and returning
			// without it would strand them (the next apply would start
			// from a state that names no leftovers and never remove
			// them). The approve resets to the state's old value: the
			// promotion did not happen, and the unchanged configuration
			// must still plan a diff to retry.
			out.LeftoverForks = setOfStrings(ctx, record.ForkIDs, &resp.Diagnostics)
			out.LeftoverDisks = setOfStrings(ctx, record.DiskIDs, &resp.Diagnostics)
			out.LeftoverPoints = setOfStrings(ctx, record.PointIDs, &resp.Diagnostics)
			out.Approve = retryApprove
			resp.Diagnostics.Append(resp.State.Set(ctx, out)...)
			resp.Diagnostics.AddError("Capture rollback point failed", err.Error())
			return
		}
		out.RollbackPointID = types.StringValue(rollback)
		// The new rollback point exists: the old one (a retry after a
		// failed fork C) is replaced and goes now, after — never before —
		// the capture held. It is not in the record, so its removal cannot
		// take the new point with it.
		if old := state.RollbackPointID.ValueString(); old != "" && old != rollback {
			if err := r.removePoint(ctx, old); err != nil {
				// Keep it findable: the ids go back to the state's leftover set.
				record.PointIDs = append(record.PointIDs, old)
				resp.Diagnostics.AddWarning("Old rollback point cleanup incomplete",
					"The replaced rollback point could not be removed; the next apply or destroy retries: "+err.Error())
			}
			record.PointIDs = compactIDs(record.PointIDs)
		}
	}
	// From here, every failure path keeps the rollback point in state.
	// writeState records the approve the caller names: every failure path
	// passes the reset (retryApprove, the state's old claim — the next
	// apply of the unchanged configuration must still plan a diff to
	// retry), and the success tail passes the plan's approve, whose
	// promotion the cluster has verified by then.
	writeState := func(approveToRecord types.String) {
		out.LeftoverForks = setOfStrings(ctx, record.ForkIDs, &resp.Diagnostics)
		out.LeftoverDisks = setOfStrings(ctx, record.DiskIDs, &resp.Diagnostics)
		// The live rollback point never sits in leftover_points: it is
		// named by rollback_point_id, and destroy removes it from there.
		out.LeftoverPoints = setOfStrings(ctx, withoutID(record.PointIDs, rollback), &resp.Diagnostics)
		out.Approve = approveToRecord
		resp.Diagnostics.Append(resp.State.Set(ctx, out)...)
	}

	// The run itself always runs on the retry: the machine's `.ran` file is
	// never a substitute for a run this apply observed (see the unfinished
	// note above). The fresh-run path clears any old `.ran` before the
	// marker is staged, so nothing but this run's own write can stand
	// beside the finished stamp.

	// Fork C: one more clean fork of the rollback point; the script runs
	// there unchanged, and the check must pass, before production is
	// touched. Its disk joins the record like every other helper disk and
	// goes with the record's removals, not with the fork's.
	forkC, forkCDisk, err := r.forkFromPoint(ctx, rollback,
		provenForkName(nameBase, provenForkRetest), &record, forkDesc, nil)
	if err != nil {
		out.Status = types.StringValue(provenStatusProven)
		writeState(retryApprove)
		resp.Diagnostics.AddError("Fork C failed", err.Error())
		return
	}
	// The same marker production will hold, written before the re-test runs:
	// the re-test fork is environment-identical to production at the moment
	// the script runs there, so a script that probes the marker cannot tell
	// the re-test from the real thing.
	// removeForkC drops fork C's machine and its copied boot disk: the disk
	// is a helper object of this apply the same way the fork is, so a
	// successful promotion can not leave it behind in leftover_disks.
	removeForkC := func() error {
		cleanupCtx, cancel := cleanupContext(ctx)
		defer cancel()
		if err := r.removeFork(cleanupCtx, forkC.ID); err != nil {
			return err
		}
		return r.removeDisk(cleanupCtx, forkCDisk)
	}
	failC := func(summary string, err error) {
		cleanup := removeForkC()
		if cleanup != nil {
			// Fork C (or its disk) stayed: the ids remain in the record
			// (they were recorded there the moment they were created) and
			// go back to the state.
			resp.Diagnostics.AddWarning("Fork C cleanup incomplete", cleanup.Error())
		} else {
			record.ForkIDs = compactIDs(withoutID(record.ForkIDs, forkC.ID))
			record.DiskIDs = compactIDs(withoutID(record.DiskIDs, forkCDisk))
		}
		out.Status = types.StringValue(provenStatusProven)
		writeState(retryApprove)
		resp.Diagnostics.AddError(summary, err.Error())
	}
	if err := writeMachineFileAtomic(ctx, r.client, forkC.ID, provenMarkerPath, state.ProofID.ValueString()); err != nil {
		failC("Stage the proof marker failed", err)
		return
	}
	if err := writeMachineFile(ctx, r.client, forkC.ID, provenScriptPath, state.Script.ValueString()); err != nil {
		failC("Stage the change script failed", err)
		return
	}
	retestRes, err := r.client.ExecMachine(ctx, forkC.ID, []string{"sh", "-c",
		provenRunnerScript(state.Check.ValueString(), "")}, nil, provenScriptTimeout)
	if err != nil {
		failC("Re-test run failed", err)
		return
	}
	if !retestRes.Ok() {
		failC("Re-test run failed",
			fmt.Errorf("the change script or its check failed on the re-test fork: %s",
				checkOutputTail(retestRes, llmKey, sshKey)))
		return
	}

	// The re-test held. Fork C and its disk go before production is
	// touched.
	cleanup := removeForkC()
	if cleanup != nil {
		// The removal failed: the fork's and disk's ids stay in the record
		// (and in the state at the end), the next apply or destroy retries
		// them.
		resp.Diagnostics.AddWarning("Fork C cleanup incomplete",
			"The re-test fork could not be removed; the next apply or destroy retries: "+cleanup.Error())
	} else {
		record.ForkIDs = compactIDs(withoutID(record.ForkIDs, forkC.ID))
		record.DiskIDs = compactIDs(withoutID(record.DiskIDs, forkCDisk))
	}

	// Production: the script goes first, then the marker — a script that
	// dies halfway cannot run twice — then script and check run. The stamp
	// is written only after the run passed, so a marker with no stamp (or
	// with a stamp naming another proof) is a run that never completed, and
	// the next apply may try again.
	//
	// Failures split at the run. Before it (staging the script, writing the
	// marker) nothing has touched production under this marker, so the
	// status stays proven: the proof still holds, and the next apply
	// re-enters here — an unstamped marker (when the marker itself landed)
	// makes the promotion run again, a missing marker rewrites the files
	// from scratch. Once the run has happened, the change has already taken
	// effect, and no failure after it may be answered by running the script
	// again — that re-run would be the provider's own decision over a
	// production it already changed. So the stamp write and a moved post-run
	// marker end needs_human for a human to decide, and only the verify
	// read's own failure stays proven: the run passed and the stamp is in
	// place, so the next apply's already-promoted check completes the
	// record without running anything. A failed run is the third thing: the
	// change may be half-applied, a human decides, and needs_human stands.
	failStage := func(summary string, err error) {
		out.Status = types.StringValue(provenStatusProven)
		writeState(retryApprove)
		resp.Diagnostics.AddError(summary, err.Error()+
			" — the proof stands, and the next apply retries the promotion.")
	}
	if err := writeMachineFile(ctx, r.client, state.MachineID.ValueString(), provenScriptPath, state.Script.ValueString()); err != nil {
		failStage("Stage the change script on production failed", err)
		return
	}
	// A stale stamp or run proof of an earlier run must not survive into
	// this run: an old stamp naming another proof would read as unfinished,
	// but a *matching* stale stamp could make a torn run read as completed,
	// and a stale `.ran` beside a re-captured identical script (same proof
	// id) would let a failed run's retry finish without running the script.
	// They go before the marker — once the marker stands, the stamp pair
	// decides "promoted" and `.ran` decides "the run passed here" — and
	// their removal is best-effort: a failure here is a failure before the
	// marker, which the retry below rewrites whole.
	if err := removeMachineFile(ctx, r.client, state.MachineID.ValueString(), provenMarkerPath+".done"); err != nil {
		failStage("Clear the promotion's old done stamp failed", err)
		return
	}
	if err := removeMachineFile(ctx, r.client, state.MachineID.ValueString(), provenMarkerPath+".ran"); err != nil {
		failStage("Clear the promotion's old run proof failed", err)
		return
	}
	if err := writeMachineFileAtomic(ctx, r.client, state.MachineID.ValueString(), provenMarkerPath, state.ProofID.ValueString()); err != nil {
		failStage("Write promotion marker failed", err)
		return
	}
	runRes, err := r.client.ExecMachine(ctx, state.MachineID.ValueString(),
		[]string{"sh", "-c", provenRunnerScript(state.Check.ValueString(), state.ProofID.ValueString())}, nil, provenScriptTimeout)
	if err != nil {
		out.Status = types.StringValue(provenStatusNeedsHuman)
		writeState(retryApprove)
		resp.Diagnostics.AddError("Change script on production failed", err.Error()+
			" — production may hold a half-applied change; the rollback point is in rollback_point_id and no rollback was performed.")
		return
	}
	if !runRes.Ok() {
		out.Status = types.StringValue(provenStatusNeedsHuman)
		writeState(retryApprove)
		resp.Diagnostics.AddError("Change script or check on production failed",
			fmt.Sprintf("the change script or its check failed in production: %s — the rollback point is "+
				"in rollback_point_id; no rollback was performed.", checkOutputTail(runRes, llmKey, sshKey)))
		return
	}
	// The run passed: the completion stamp. Its content is the proof_id the
	// marker names, so the stamp is checkable proof of *which* change
	// completed, not an anonymous "done". Written after, so the marker
	// alone never claims a completed promotion — and through a temp file
	// plus rename, so a torn write cannot leave a half proof_id under the
	// stamp's name.
	if err := writeMachineFileAtomic(ctx, r.client, state.MachineID.ValueString(), provenMarkerPath+".done", state.ProofID.ValueString()); err != nil {
		// The run passed, the change has taken effect, and only the record
		// is incomplete. Re-running the script would be the provider's own
		// decision over a production it already changed, so no apply may
		// take it: the status leaves proven, whose unstamped-marker rule
		// would run it again, and needs_human hands the decision to a
		// person — finish the record or roll back. The approve resets to
		// the state's old value, so the unchanged configuration still plans
		// a diff and the human's next apply of it reaches the gate.
		out.Status = types.StringValue(provenStatusNeedsHuman)
		writeState(retryApprove)
		resp.Diagnostics.AddError("Write the promotion's done stamp failed", err.Error()+
			" — the production run passed; the change has taken effect, only the completion stamp is missing. "+
			"The script is NOT run again: a human decides (finish the record or roll back from the rollback point).")
		return
	}
	// Verified, not assumed: the marker and its stamp are read back once the
	// promotion is done. The marker surviving the run is the record the next
	// apply and the destroy path rely on; its content naming this proof is
	// what ties both files to this change.
	finalMarker, merr := readMarker(ctx, r.client, state.MachineID.ValueString())
	if merr != nil {
		// The verify read's own failure: the run passed and the stamp is in
		// place, so the promotion stands — only its verification is missing.
		// The status stays proven and the marker's stamp makes the next
		// approved apply an already-promoted no-op: it verifies the record
		// without running the script again. The approve still resets (the
		// claim does not survive a failed apply), so that next apply of the
		// unchanged configuration plans a diff and reaches the gate.
		writeState(retryApprove)
		resp.Diagnostics.AddError("Verify promotion marker failed", merr.Error()+
			" — the run passed and the stamp is written; the next approved apply verifies the promotion without running the script again.")
		return
	}
	if finalMarker != state.ProofID.ValueString() {
		// The run passed but the marker did not survive it: the record the
		// whole protocol stands on is gone or was moved. Re-running the
		// script cannot help and would decide over a production the change
		// already took effect on, so a human decides what stands. The
		// approve resets so the human's next apply still reaches the gate.
		out.Status = types.StringValue(provenStatusNeedsHuman)
		writeState(retryApprove)
		resp.Diagnostics.AddError("Promotion marker does not hold the proof",
			fmt.Sprintf("after the run, the marker on production reads %q, not this change's proof %q: "+
				"something on the machine moved it. The run itself passed; the script is NOT run again — "+
				"a human decides what stands (the rollback point is in rollback_point_id).",
				finalMarker, state.ProofID.ValueString()))
		return
	}
	out.Status = types.StringValue(provenStatusPromoted)
	// The promotion stands, verified on the cluster: the approve that made
	// it becomes the state's — every earlier writeState on the way here
	// carried the reset, this one is the success the claim paid for.
	writeState(types.StringValue(approve))
}

// cleanupStale removes the leftovers of earlier applies the state's
// leftover_* sets named (a failed removal leaves them tainted there), and
// keeps what it could not remove in the record.
func (r *provenChangeResource) cleanupStale(ctx context.Context, record *provenPrivate) error {
	if len(record.ForkIDs) == 0 && len(record.DiskIDs) == 0 && len(record.PointIDs) == 0 {
		return nil
	}
	cleanupCtx, cancel := cleanupContext(ctx)
	defer cancel()
	return r.cleanupRemoves(cleanupCtx, record)
}

func (r *provenChangeResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state provenChangeModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// Destroy removes the helper leftovers (the state's leftover_* sets) and
	// the rollback point. Production is not rolled back: the change stays.
	record := provenPrivate{
		ForkIDs:  stringsOfSet(ctx, state.LeftoverForks, &resp.Diagnostics),
		DiskIDs:  stringsOfSet(ctx, state.LeftoverDisks, &resp.Diagnostics),
		PointIDs: stringsOfSet(ctx, state.LeftoverPoints, &resp.Diagnostics),
	}
	// The rollback point is not in the leftover sets; destroy removes it
	// with the rest.
	if !state.RollbackPointID.IsNull() {
		record.PointIDs = append(record.PointIDs, state.RollbackPointID.ValueString())
	}
	cleanupCtx, cancel := cleanupContext(ctx)
	cleanup := r.cleanupRemoves(cleanupCtx, &record)
	cancel()
	if cleanup != nil {
		resp.Diagnostics.AddError("Destroy cleanup incomplete", cleanup.Error()+
			" — the remaining machines or points carry the labels proven-change=fork or proven-change=rollback; remove them with virtax_machine and virtax_point.")
		// The production files stay this apply: marker, stamp and script are
		// the last things to go, and they go only when the cluster-side
		// cleanup above held. Removing them now would tell the next apply
		// "no promotion stands here" while its rollback point and helpers
		// may still be alive — the next apply would then run the script on a
		// production whose rollback record this destroy failed to remove.
		// The files are read-only records; a failed cleanup retries them.
		return
	}
	// The promotion's files come off production last, only after the
	// rollback point and every helper leftover were removed: the marker is
	// what stops a second promotion while the rollback record lives. Only a
	// marker naming this script's own proof_id is this change's — another
	// change's marker (and the stamp beside it) belongs to that change's
	// resource and stays. A failed read or a failed removal is a warning:
	// destroy must not strand the leftover/rollback cleanup it already did,
	// and the label hunt above names what survived.
	if state.ProofID.ValueString() != "" && !state.MachineID.IsNull() {
		r.cleanupProductionFiles(ctx, &resp.Diagnostics, state.MachineID.ValueString(), state.ProofID.ValueString())
	}
}

// cleanupProductionFiles removes the promotion marker, its done stamp and
// the staged change script from production — but only what this change's
// proof_id owns. A machine that is gone (destroyed with its point) or an
// exec that fails for any other reason is a warning, never an error: the
// leftover cleanup already ran and must not be stranded by a second look
// at a machine that may not answer any more.
func (r *provenChangeResource) cleanupProductionFiles(ctx context.Context, diags *diag.Diagnostics, machineID, proof string) {
	marker, err := readMarker(ctx, r.client, machineID)
	if err != nil {
		diags.AddWarning("Read promotion marker failed",
			"the marker, stamp and script may be left on the machine: "+err.Error())
		return
	}
	// Another change's marker is not ours to remove. The stamp goes only
	// when it names this proof: a stamp is always the marker's proof_id
	// here, but the check keeps the two decisions independent.
	if marker != "" && marker != proof {
		return
	}
	remove := func(path string) {
		if err := removeMachineFile(ctx, r.client, machineID, path); err != nil {
			diags.AddWarning("Remove the promotion's files failed",
				path+" may be left on the machine: "+err.Error())
		}
	}
	if marker != "" {
		// The run proof goes with them: it is this promotion's evidence,
		// and a stale one beside a re-captured identical script (same
		// machine, same script and check — the same proof_id) would let a
		// later unfinished run finish from a proof the machine never made.
		remove(provenMarkerPath + ".ran")
		remove(provenMarkerPath + ".done")
		remove(provenMarkerPath)
	}
	remove(provenScriptPath)
}

// removeMachineFile deletes one file from a machine through exec. A file
// that is not there is fine (-f): the caller wants it gone, not a report.
func removeMachineFile(ctx context.Context, c client.Client, machineID, path string) error {
	res, err := c.ExecMachine(ctx, machineID, []string{"sh", "-c",
		"rm -f " + shQuote(path)}, nil, time.Minute)
	if err != nil {
		return fmt.Errorf("remove %s on %s: %w", path, machineID, err)
	}
	if !res.Ok() {
		return fmt.Errorf("remove %s on %s: exited %d: %s", path, machineID, res.ExitCode, res.Tail("stderr", 400))
	}
	return nil
}

// ImportState is not supported: the proof lives in this resource's state,
// and an import cannot re-derive it from the cluster.
func (r *provenChangeResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resp.Diagnostics.AddError("virtax_proven_change cannot be imported",
		"The change's script, proof_id and status live in this resource's state and cannot be re-derived "+
			"from the cluster. Apply a new capture instead.")
}
