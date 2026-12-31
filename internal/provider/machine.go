package provider

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

type machineResource struct{ baseResource }

// machineKindRequiresReplace preserves immutable kind behavior for disk boots.
// A point fork inherits an omitted kind; an explicit change still replaces.
type machineKindRequiresReplace struct{}

func (machineKindRequiresReplace) Description(context.Context) string {
	return "Require replacement when a disk boot's kind changes; a fork inherits its kind."
}

func (m machineKindRequiresReplace) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (machineKindRequiresReplace) PlanModifyString(ctx context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	var cfg machineModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !emptyString(cfg.PointID) {
		if req.State.Raw.IsNull() {
			if cfg.Kind.IsNull() || cfg.Kind.IsUnknown() {
				resp.PlanValue = types.StringUnknown()
			}
			return
		}
		if req.Plan.Raw.IsNull() {
			return
		}
		if cfg.Kind.IsNull() {
			resp.PlanValue = req.StateValue
			return
		}
		if cfg.Kind.IsUnknown() {
			// An explicitly configured expression may resolve to the other kind.
			// Keep it unknown and plan replacement rather than pinning old state.
			resp.PlanValue = types.StringUnknown()
			resp.RequiresReplace = true
			return
		}
	}
	// The standard RequiresReplace modifier ignores creates and destroys.
	if req.State.Raw.IsNull() || req.Plan.Raw.IsNull() {
		return
	}
	if !req.PlanValue.Equal(req.StateValue) {
		resp.RequiresReplace = true
	}
}

type machineModel struct {
	ID          types.String `tfsdk:"id"`
	DiskID      types.String `tfsdk:"disk_id"`
	PointID     types.String `tfsdk:"point_id"`
	Kind        types.String `tfsdk:"kind"`
	CPUs        types.Int64  `tfsdk:"cpus"`
	MemoryBytes types.Int64  `tfsdk:"memory_bytes"`
	MaxCPUs     types.Int64  `tfsdk:"max_cpus"`
	MaxMemory   types.Int64  `tfsdk:"max_memory_bytes"`
	Command     types.List   `tfsdk:"command"`
	Args        types.List   `tfsdk:"args"`
	Env         types.Map    `tfsdk:"env"`
	EnvSecret   types.Map    `tfsdk:"env_secret"`
	EnvFrom     types.List   `tfsdk:"env_from"`
	SecretFiles types.List   `tfsdk:"secret_files"`
	NetworkID   types.String `tfsdk:"network_id"`
	Running     types.Bool   `tfsdk:"running"`
	Phase       types.String `tfsdk:"phase"`
	On          types.String `tfsdk:"on"`
	IPAddress   types.String `tfsdk:"ip_address"`
	EgressAll   types.Bool   `tfsdk:"egress_all"`
	EgressRules types.List   `tfsdk:"egress_rules"`
	describedModel
}

func NewMachineResource() resource.Resource { return &machineResource{} }

func (r *machineResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_machine"
}

func (r *machineResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	resp.Schema = schema.Schema{
		Description: "A virtax machine (microVM). Boots from disk_id (oci by default, efi for a firmware " +
			"disk) or forks from point_id with disk_id as its copied boot disk. Creation waits until " +
			"the machine is running when running is true.",
		Attributes: mergeAttrs(describedAttrs(), map[string]schema.Attribute{
			"id": idAttr(),
			"disk_id": schema.StringAttribute{
				Optional:      true,
				PlanModifiers: replace,
				Validators:    []validator.String{nonEmptyString{hint: "omit disk_id to fork without naming a disk (point_id still needs one)"}},
				Description:   "Boot disk ID, e.g. from virtax_disk. Required for direct boot and fork; for a fork, set it to a copy of the point's frozen boot disk.",
			},
			"point_id": schema.StringAttribute{
				Optional:      true,
				PlanModifiers: []planmodifier.String{adoptOriginWhenEmpty{}},
				Description: "Point to fork from: the new machine carries on where the captured one left off, memory included. " +
					"Adopted in place from the configuration when the cluster no longer reports it (a fork that has run). " +
					"A value that is not known at plan time (one that depends on a resource made in the same apply) " +
					"plans the replacement too on a change, so the apply does not fail with an inconsistent plan.",
			},
			"kind": schema.StringAttribute{
				Optional:      true,
				Computed:      true,
				PlanModifiers: []planmodifier.String{keepStateUnlessConfigured{}, defaultWhenNew{stringValue: "oci"}, machineKindRequiresReplace{}},
				Validators:    []validator.String{oneOfString{"oci", "efi"}},
				Description:   "\"oci\" (container image disk) or \"efi\" (firmware boot). A fork inherits the point's kind when omitted; an explicit value must match it.",
			},
			"cpus": schema.Int64Attribute{
				Optional: true,
				Computed: true,
				PlanModifiers: []planmodifier.Int64{
					keepStateUnlessConfigured{},
					defaultWhenNew{int64Value: 1},
				},
				Validators: []validator.Int64{intBetween{1, 1<<32 - 1}},
				Description: "Processors. Defaults to 1; a fork inherits the point's size when omitted and an explicit value must match it. " +
					"Changing it resizes the machine in place.",
			},
			"memory_bytes": schema.Int64Attribute{
				Optional: true,
				Computed: true,
				PlanModifiers: []planmodifier.Int64{
					keepStateUnlessConfigured{},
					defaultWhenNew{int64Value: 1 << 30},
				},
				Validators: []validator.Int64{intBetween{1, 1<<63 - 1}},
				Description: "Memory in bytes. Defaults to 1 GiB; a fork inherits the point's size when omitted and an explicit value must match it. " +
					"Changing it resizes the machine in place.",
			},
			"max_cpus": schema.Int64Attribute{
				Optional:      true,
				Computed:      true,
				PlanModifiers: []planmodifier.Int64{keepStateUnlessConfigured{}, int64planmodifier.RequiresReplace()},
				Validators:    []validator.Int64{intBetween{1, 1<<32 - 1}},
				Description: "Ceiling cpus can grow to with an in-place resize. Omit to keep the machine " +
					"at its cpus. Fixed at creation: to grow past it, set a larger value (which recreates " +
					"the machine) or use the API; the cluster's resize cannot change the ceiling.",
			},
			"max_memory_bytes": schema.Int64Attribute{
				Optional:      true,
				Computed:      true,
				PlanModifiers: []planmodifier.Int64{keepStateUnlessConfigured{}, int64planmodifier.RequiresReplace()},
				Validators:    []validator.Int64{intBetween{1, 1<<63 - 1}},
				Description: "Ceiling memory_bytes can grow to with an in-place resize. Omit to keep the " +
					"machine at its memory_bytes. Fixed at creation.",
			},
			"command": schema.ListAttribute{
				Optional:    true,
				Sensitive:   true,
				ElementType: types.StringType,
				Validators:  []validator.List{nonNullStringElements{}},
				PlanModifiers: []planmodifier.List{
					requiresReplaceUnlessEmpty{},
				},
				Description: "Command to run inside an oci machine, over what its image says. Sensitive: a command line often carries hosts, paths or connection strings.",
			},
			"args": schema.ListAttribute{
				Optional:    true,
				Sensitive:   true,
				ElementType: types.StringType,
				Validators:  []validator.List{nonNullStringElements{}},
				PlanModifiers: []planmodifier.List{
					requiresReplaceUnlessEmpty{},
				},
				Description: "Arguments for the command. Sensitive for the same reason: arguments often carry hosts, tokens or paths.",
			},
			"env": schema.MapAttribute{
				Optional:    true,
				Sensitive:   true,
				ElementType: types.StringType,
				Validators:  []validator.Map{envVarName{}, nonNullStringElements{}},
				PlanModifiers: []planmodifier.Map{
					requiresReplaceUnlessEmpty{},
				},
				Description: "Environment variables for an oci machine. Names must be valid environment " +
					"variable names (start with a letter or _, then letters, digits, _): the cluster " +
					"stores anything, but nothing else is usable as $NAME inside the machine. Sensitive: " +
					"values may carry tokens; store-managed secrets (env_secret, secret_files) are the " +
					"stronger path and never enter the provider's state.",
			},
			"env_secret": schema.MapAttribute{
				Optional:    true,
				ElementType: types.StringType,
				Validators:  []validator.Map{envVarName{}, nonNullStringElements{}, eachMapValue{secretRefFormat{}}},
				PlanModifiers: []planmodifier.Map{
					requiresReplaceUnlessEmpty{},
				},
				Description: "Environment variables whose value is a secret, as name to STORE/SECRET " +
					"(from a virtax_secret_store). The name is an attribute key, so the value itself " +
					"is not sensitive here; the secret's value never enters state. Names must be valid " +
					"environment variable names, as for env.",
			},
			"env_from": schema.ListAttribute{
				Optional:    true,
				ElementType: types.StringType,
				Validators:  []validator.List{nonNullStringElements{}},
				PlanModifiers: []planmodifier.List{
					requiresReplaceUnlessEmpty{},
				},
				Description: "Secret stores (store IDs) whose every secret becomes a variable of its " +
					"own name inside the machine.",
			},
			"secret_files": schema.ListNestedAttribute{
				Optional: true,
				PlanModifiers: []planmodifier.List{
					requiresReplaceUnlessEmptyOrEmptyUser{},
				},
				Description: "Secrets mounted as files inside the machine. Each names a path, a " +
					"STORE/SECRET to take the file's contents from, and an optional mode (octal, " +
					"e.g. \"0400\") and user. An empty user is the cluster's no-user and is kept " +
					"in state. An omitted mode sends 0400, so the mounted secret is not readable " +
					"by every user on the machine.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"path": schema.StringAttribute{
							Required:    true,
							Validators:  []validator.String{nonEmptyString{}, absolutePath{}},
							Description: "Path of the file, e.g. /run/secrets/db.",
						},
						"secret": schema.StringAttribute{
							Required:    true,
							Validators:  []validator.String{nonEmptyString{}, secretRefFormat{}},
							Description: "The secret, STORE/SECRET.",
						},
						"mode": schema.StringAttribute{
							Optional:    true,
							Validators:  []validator.String{octalMode{}},
							Description: "Octal mode such as \"0400\". Omitted sends the provider's 0400 default, read-only to the file's owner, instead of the cluster's group- and world-readable 0644; a cluster that reports the sent mode back is kept equal to an omitted mode and plans no replacement.",
						},
						"user": schema.StringAttribute{
							Optional:    true,
							Validators:  []validator.String{secretFileUser{}},
							Description: "User that may read it.",
						},
					},
				},
				Validators: []validator.List{secretFilesList{}},
			},
			"network_id": schema.StringAttribute{
				Optional:      true,
				PlanModifiers: []planmodifier.String{requiresReplaceUnlessEmptyString{}},
				Description: "Network to attach a net device (net0) to. An empty network_id is the " +
					"cluster's no-network and is kept in state.",
			},
			"egress_all": schema.BoolAttribute{
				Optional:      true,
				Computed:      true,
				PlanModifiers: []planmodifier.Bool{keepStateUnlessConfigured{}},
				Description: "Let everything out of net0 (true) or nothing out (false). A new machine with " +
					"neither egress attribute set lets everything out, and a network device made or plugged " +
					"without a policy also gets everything out, read as true. A cluster that stores no policy " +
					"at all (Egress::Unsaid, an older build) lets nothing out and is read as false. When " +
					"egress_rules is set, the rules decide and this must not be set. A configuration that " +
					"sets neither attribute means no rules, so on an existing machine it clears the rules " +
					"the machine holds, and the plan shows that.",
			},
			"egress_rules": schema.ListNestedAttribute{
				Optional:      true,
				Computed:      true,
				PlanModifiers: []planmodifier.List{listplanmodifier.UseStateForUnknown()},
				Description: "Egress rules for net0, tried in order; traffic no rule matches is let out. " +
					"Each rule has action (allow|deny), to (IPv4 block), optional protocol (tcp|udp|icmp) " +
					"and optional ports (port numbers or from-to spans, e.g. [80, 8000-8099]). " +
					"Omit for no rules: everything out (egress_all = true) or nothing out (egress_all = false); " +
					"an empty list is rejected at plan time, or at apply when the list was not known at " +
					"plan and resolves to empty. On an existing machine, omitting the " +
					"attribute with egress_all unset clears the rules the machine holds, and the plan " +
					"shows that removal. A value that is not known at plan time (one that depends on a " +
					"resource made in the same apply) is read from the resolved configuration at apply. " +
					"A network device made or plugged without a policy gets everything out, read as no rules " +
					"with egress_all = true; a cluster that stores no policy at all (Egress::Unsaid) lets " +
					"nothing out and reads as false.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"action": schema.StringAttribute{
							Required:    true,
							Validators:  []validator.String{oneOfString{"allow", "deny"}},
							Description: "allow or deny.",
						},
						"to": schema.StringAttribute{
							Required:    true,
							Description: "IPv4 block the rule matches, e.g. 0.0.0.0/0.",
						},
						"protocol": schema.StringAttribute{
							Optional:    true,
							Validators:  []validator.String{oneOfString{"tcp", "udp", "icmp"}},
							Description: "tcp, udp or icmp. Omit to match every protocol.",
						},
						"ports": schema.ListAttribute{
							Optional:    true,
							ElementType: types.StringType,
							Description: "Ports the rule matches: numbers or from-to spans, e.g. [80, 8000-8099].",
						},
					},
				},
			},
			"running": schema.BoolAttribute{
				Optional: true,
				Computed: true,
				PlanModifiers: []planmodifier.Bool{
					keepStateUnlessConfigured{},
					defaultWhenNew{boolValue: true},
				},
				Description: "Whether the machine should be running. Defaults to true. Apply starts/stops it and waits for the phase.",
			},
			"phase": schema.StringAttribute{
				Computed: true,
				// No UseStateForUnknown: the phase the replaced machine held
				// is not the new machine's. Pinned here, a replacement's
				// create ran with the old machine's phase/on/ip_address in
				// the plan and the read-back that disagrees diffed forever
				// (or, with running flipped in the same plan, planned
				// "stopped" while the create started it). A fresh object
				// plans them unknown; the read-back fills the real ones.
				Description: "stopped, running, paused or hibernated, as last read.",
			},
			"on": schema.StringAttribute{
				Computed:    true,
				Description: "Worker node the machine is placed on.",
			},
			"ip_address": schema.StringAttribute{
				Computed:    true,
				Description: "Address of the first net device, when assigned. Refreshed on every read: an address the machine gained or lost after creation is picked up by the next plan, not pinned to the value at create time.",
			},
		}),
	}
}

func (r *machineResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientOf(req.ProviderData, &resp.Diagnostics)
}

func (r *machineResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var cfg machineModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	validateEgressConfig(ctx, cfg.EgressAll, cfg.EgressRules, cfg.NetworkID, &resp.Diagnostics)

	// A key in both env and env_secret is contradictory: the secret reference
	// overwrites the literal before any RPC, and read-back can only classify
	// the one value the API holds. Reject the intersection when both maps are
	// known.
	if !cfg.Env.IsNull() && !cfg.Env.IsUnknown() && !cfg.EnvSecret.IsNull() && !cfg.EnvSecret.IsUnknown() {
		for name := range cfg.Env.Elements() {
			if _, ok := cfg.EnvSecret.Elements()[name]; !ok {
				continue
			}
			resp.Diagnostics.AddAttributeError(path.Root("env_secret"),
				"Duplicate environment variable",
				fmt.Sprintf("%q is set in both env and env_secret; set it in one or the other.", name))
		}
	}

	// A fork (a create with point_id, including a replacement whose config
	// names one) cannot carry ceilings: the cluster's FromPoint has no size
	// ceiling field. Rejecting it here, at plan, keeps the failure before any
	// destroy of the replaced machine — the create-side check runs too late
	// to save the old object.
	validateMachineCeilings(cfg, &resp.Diagnostics)

	// Boot source: disk_id alone boots it (OCI or EFI); point_id forks and
	// also needs disk_id as the copied boot disk. Neither is an error the
	// client would only find at create time.
	diskSet := !cfg.DiskID.IsNull() && !cfg.DiskID.IsUnknown() && cfg.DiskID.ValueString() != ""
	pointSet := !cfg.PointID.IsNull() && !cfg.PointID.IsUnknown() && cfg.PointID.ValueString() != ""
	if !cfg.DiskID.IsUnknown() && !cfg.PointID.IsUnknown() {
		if !diskSet && !pointSet {
			resp.Diagnostics.AddAttributeError(path.Root("disk_id"),
				"Missing boot source",
				"Set disk_id to boot a disk, or point_id (with disk_id as the copied boot disk) to fork.")
		}
		if pointSet && !diskSet {
			resp.Diagnostics.AddAttributeError(path.Root("disk_id"),
				"Fork needs a copied boot disk",
				"point_id forks from a point and also needs disk_id: a copy of the point's boot disk.")
		}
	}
}

// validateResolvedBootSource repeats the cross-field check at apply, when
// values that were unknown during ValidateConfig have resolved.
func validateResolvedBootSource(cfg machineModel, diags *diag.Diagnostics) {
	if cfg.DiskID.IsUnknown() || cfg.PointID.IsUnknown() {
		diags.AddAttributeError(path.Root("disk_id"), "Unresolved boot source", "disk_id and point_id must be known before create; no machine RPC was sent.")
		return
	}
	diskSet := !cfg.DiskID.IsNull() && cfg.DiskID.ValueString() != ""
	pointSet := !cfg.PointID.IsNull() && cfg.PointID.ValueString() != ""
	if !diskSet && !pointSet {
		diags.AddAttributeError(path.Root("disk_id"), "Missing boot source", "Set disk_id to boot a disk, or point_id with disk_id as the copied boot disk.")
	}
	if pointSet && !diskSet {
		diags.AddAttributeError(path.Root("disk_id"), "Fork needs a copied boot disk", "point_id forks from a point and also needs disk_id: a copy of the point's boot disk.")
	}
}

// validateNonOCICreate rejects settings an EFI start cannot represent or the
// cluster refuses. This belongs to Create, not general ValidateConfig, which
// also runs for updates of existing resources.
func validateNonOCICreate(cfg machineModel, env client.MachineEnvironment, diags *diag.Diagnostics) {
	fork := !emptyString(cfg.PointID)
	efi := !fork && !cfg.Kind.IsNull() && !cfg.Kind.IsUnknown() && cfg.Kind.ValueString() == "efi"
	if !fork && !efi {
		return
	}
	for name, value := range map[string]types.List{"command": cfg.Command, "args": cfg.Args} {
		if !value.IsNull() && !value.IsUnknown() && len(value.Elements()) > 0 {
			diags.AddAttributeError(path.Root(name), "Unsupported on a non-OCI create",
				name+" cannot be sent in an EFI or point-fork create request; use an OCI boot.")
		}
	}
	if efi && !environmentEmpty(env) {
		diags.AddAttributeError(path.Root("env"), "Unsupported on an EFI create",
			"EFI machines reject inside environment updates; remove env, env_secret, env_from and secret_files.")
	}
}

// validateForkCreate checks explicit inherited values against the point before
// any mutation. Omitted values stay unknown and need no lookup. Environment
// can be applied after an OCI fork, but an EFI fork rejects it like a direct
// EFI create.
func validateForkCreate(ctx context.Context, cfg, plan machineModel, env client.MachineEnvironment, c client.Client, diags *diag.Diagnostics) {
	if plan.PointID.IsNull() || plan.PointID.IsUnknown() || plan.PointID.ValueString() == "" || diags.HasError() {
		return
	}
	// Only an omitted (null) value inherits. An unknown configured expression
	// is explicit too: once the plan resolves it, compare that planned value.
	explicitKind := !cfg.Kind.IsNull()
	explicitCPUs := !cfg.CPUs.IsNull()
	explicitMemory := !cfg.MemoryBytes.IsNull()
	if !explicitKind && !explicitCPUs && !explicitMemory && environmentEmpty(env) {
		return
	}
	point, err := c.GetPoint(ctx, plan.PointID.ValueString())
	if err != nil {
		diags.AddError("Read fork point failed", err.Error())
		return
	}
	if point == nil || point.Kind != "oci" && point.Kind != "efi" {
		diags.AddAttributeError(path.Root("point_id"), "Unknown fork kind",
			"The point did not report an OCI or EFI shape; explicit fork settings cannot be validated.")
		return
	}
	if explicitKind && plan.Kind.ValueString() != point.Kind {
		diags.AddAttributeError(path.Root("kind"), "Fork kind mismatch",
			fmt.Sprintf("kind is %q but the point is %q; omit kind to inherit it.", plan.Kind.ValueString(), point.Kind))
	}
	if explicitCPUs && (point.CPUs == 0 || plan.CPUs.ValueInt64() != int64(point.CPUs)) {
		diags.AddAttributeError(path.Root("cpus"), "Fork size mismatch",
			fmt.Sprintf("cpus is %d but the point has %d; omit cpus to inherit it.", plan.CPUs.ValueInt64(), point.CPUs))
	}
	if explicitMemory && (point.MemoryBytes == 0 || plan.MemoryBytes.ValueInt64() != int64(point.MemoryBytes)) {
		diags.AddAttributeError(path.Root("memory_bytes"), "Fork size mismatch",
			fmt.Sprintf("memory_bytes is %d but the point has %d; omit memory_bytes to inherit it.", plan.MemoryBytes.ValueInt64(), point.MemoryBytes))
	}
	if point.Kind == "efi" && !environmentEmpty(env) {
		diags.AddAttributeError(path.Root("env"), "Unsupported on an EFI fork create",
			"EFI machines reject inside environment updates; remove env, env_secret, env_from and secret_files.")
	}
}

// ModifyPlan keeps the two egress attributes consistent when only one is
// configured, so a rules-only or egress_all-only config does not plan the
// other as unknown on every change.
//
// A configured value Terraform has not resolved yet is left unknown: a known
// plan value for it is refused at plan ("Provider produced invalid plan") and,
// when the resolved value differs from it, at apply ("inconsistent final
// plan"). The resolved value is read from the configuration at apply instead
// (egressAtApply), so the rule the configuration names is the one applied.
// validateResizeCeilings checks a planned size against both the configured
// ceiling and the ceiling recorded for an existing machine. It runs before the
// first update RPC, so an invalid resize cannot follow a metadata mutation.
func validateResizeCeilings(plan, state machineModel, diags *diag.Diagnostics) {
	for _, pair := range []struct {
		current, configured, recorded types.Int64
		attribute                     string
	}{
		{plan.CPUs, plan.MaxCPUs, state.MaxCPUs, "max_cpus"},
		{plan.MemoryBytes, plan.MaxMemory, state.MaxMemory, "max_memory_bytes"},
	} {
		if pair.current.IsNull() || pair.current.IsUnknown() {
			continue
		}
		for _, maximum := range []types.Int64{pair.configured, pair.recorded} {
			if maximum.IsNull() || maximum.IsUnknown() || maximum.ValueInt64() <= 0 {
				continue
			}
			if maximum.ValueInt64() < pair.current.ValueInt64() {
				diags.AddAttributeError(path.Root(pair.attribute), "Invalid grow ceiling",
					pair.attribute+" must be greater than or equal to its current size; raising it requires replacement.")
				break
			}
		}
	}
}

func validateMachineCeilings(cfg machineModel, diags *diag.Diagnostics) {
	validateResizeCeilings(cfg, cfg, diags)
	if !emptyString(cfg.PointID) &&
		((!cfg.MaxCPUs.IsNull() && !cfg.MaxCPUs.IsUnknown() && cfg.MaxCPUs.ValueInt64() != 0) ||
			(!cfg.MaxMemory.IsNull() && !cfg.MaxMemory.IsUnknown() && cfg.MaxMemory.ValueInt64() != 0)) {
		diags.AddAttributeError(path.Root("point_id"), "Unsupported fork ceiling",
			"A point fork inherits its size; max_cpus and max_memory_bytes cannot be sent in a fork create request.")
	}
}

// machinePlansReplacement mirrors the replace-time plan modifiers on the
// attributes that force replacement, so ModifyPlan can tell a planned
// replacement from an in-place update. It runs after the schema's own plan
// modification, so unknown values a modifier pinned to state already read as
// the state value here. A create (null prior state) and a destroy (null
// plan) are not replacements; the caller checks both raws first.
func machinePlansReplacement(cfg, plan, state machineModel) bool {
	// disk_id, max_cpus, max_memory_bytes: plain RequiresReplace.
	if !plan.DiskID.Equal(state.DiskID) || !plan.MaxCPUs.Equal(state.MaxCPUs) ||
		!plan.MaxMemory.Equal(state.MaxMemory) {
		return true
	}
	// point_id: adoptOriginWhenEmpty adopts a configured origin in place.
	stateAbsent := state.PointID.IsNull() || !state.PointID.IsUnknown() && state.PointID.ValueString() == ""
	if !stateAbsent && (plan.PointID.IsUnknown() || !plan.PointID.Equal(state.PointID)) {
		return true
	}
	// kind: machineKindRequiresReplace plans the replacement when an
	// explicitly configured unknown may resolve to the other kind.
	if !emptyString(cfg.PointID) && cfg.Kind.IsUnknown() {
		return true
	}
	if !plan.Kind.Equal(state.Kind) {
		return true
	}
	// network_id: requiresReplaceUnlessEmptyString.
	if !plan.NetworkID.Equal(state.NetworkID) &&
		(!state.NetworkID.IsNull() || !explicitlyEmptyString(cfg.NetworkID)) &&
		(!explicitlyEmptyString(state.NetworkID) || !cfg.NetworkID.IsNull() || !plan.NetworkID.IsNull()) {
		return true
	}
	// command, args, env_from: requiresReplaceUnlessEmpty on lists.
	for _, pair := range [][3]types.List{
		{cfg.Command, plan.Command, state.Command},
		{cfg.Args, plan.Args, state.Args},
		{cfg.EnvFrom, plan.EnvFrom, state.EnvFrom},
	} {
		if listReplacesUnlessEmpty(pair[0], pair[1], pair[2]) {
			return true
		}
	}
	// env, env_secret: requiresReplaceUnlessEmpty on maps.
	for _, pair := range [][3]types.Map{
		{cfg.Env, plan.Env, state.Env},
		{cfg.EnvSecret, plan.EnvSecret, state.EnvSecret},
	} {
		if mapReplacesUnlessEmpty(pair[0], pair[1], pair[2]) {
			return true
		}
	}
	// secret_files: requiresReplaceUnlessEmptyOrEmptyUser.
	return secretFilesReplaces(cfg.SecretFiles, plan.SecretFiles, state.SecretFiles)
}

// listReplacesUnlessEmpty is the decision requiresReplaceUnlessEmpty made for
// one list attribute during schema plan modification. It is repeated here
// because the framework hands the resource's ModifyPlan a fresh
// RequiresReplace: the attribute-level decisions are not visible in it.
func listReplacesUnlessEmpty(cfg, plan, state types.List) bool {
	if plan.IsUnknown() {
		return !cfg.IsNull()
	}
	if state.IsNull() && explicitlyEmptyList(cfg) {
		return false
	}
	if explicitlyEmptyList(state) && cfg.IsNull() && plan.IsNull() {
		return false
	}
	return !plan.Equal(state)
}

// mapReplacesUnlessEmpty is listReplacesUnlessEmpty for a map attribute.
func mapReplacesUnlessEmpty(cfg, plan, state types.Map) bool {
	if plan.IsUnknown() {
		return !cfg.IsNull()
	}
	if state.IsNull() && explicitlyEmptyMap(cfg) {
		return false
	}
	if explicitlyEmptyMap(state) && cfg.IsNull() && plan.IsNull() {
		return false
	}
	return !plan.Equal(state)
}

// secretFilesReplaces is the decision requiresReplaceUnlessEmptyOrEmptyUser
// made for secret_files, empty-user and default-mode convergence included.
func secretFilesReplaces(cfg, plan, state types.List) bool {
	if plan.IsUnknown() {
		return !cfg.IsNull()
	}
	if state.IsNull() && explicitlyEmptyList(cfg) {
		return false
	}
	if explicitlyEmptyList(state) && cfg.IsNull() && plan.IsNull() {
		return false
	}
	if secretFilesDifferOnlyByEmptyUser(plan, state) {
		return false
	}
	return !plan.Equal(state)
}

func (r *machineResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if resp.Diagnostics.HasError() || req.Plan.Raw.IsNull() {
		return
	}
	var cfg machineModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var plan machineModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	rulesConfigured := !cfg.EgressRules.IsNull() && !cfg.EgressRules.IsUnknown() && len(cfg.EgressRules.Elements()) > 0
	allConfigured := !cfg.EgressAll.IsNull() && !cfg.EgressAll.IsUnknown()
	switch {
	case cfg.EgressRules.IsUnknown() || cfg.EgressAll.IsUnknown():
		// Not resolved yet: keep the plan unknown for the attributes the
		// configuration has not answered, so Terraform refines them at apply.
		// egress_all configured on its own decides the policy whichever way it
		// resolves, so the rules go too: the plan Terraform re-makes at apply,
		// which knows the value, drops them. Keeping the prior rules here would
		// make that plan fail as inconsistent on a machine that holds rules.
		if cfg.EgressRules.IsUnknown() {
			plan.EgressRules = types.ListUnknown(egressRuleObjectType())
			// The resolved list decides egress_all: a non-empty list means
			// false and null means the default true. Leaving egress_all at the
			// prior value planned a known primitive the apply then changed.
			if cfg.EgressAll.IsNull() {
				plan.EgressAll = types.BoolUnknown()
			}
		}
		if cfg.EgressAll.IsUnknown() {
			plan.EgressAll = types.BoolUnknown()
			if cfg.EgressRules.IsNull() {
				plan.EgressRules = types.ListNull(egressRuleObjectType())
			}
		}
	case rulesConfigured:
		// Rules decide the policy; egress_all is not configured alongside them.
		plan.EgressAll = types.BoolValue(false)
		plan.EgressRules = cfg.EgressRules
	case allConfigured:
		plan.EgressRules = types.ListNull(egressRuleObjectType())
	default:
		// Neither attribute is configured, which is no rules: everything out,
		// on a new machine and on an existing one. On an existing machine that
		// holds rules, the removal is planned here and Update clears the
		// policy. Keeping the prior policy instead hid the difference the
		// configuration made, and every plan then reported an update that
		// never converged.
		plan.EgressAll = types.BoolValue(true)
		plan.EgressRules = types.ListNull(egressRuleObjectType())
	}
	// A fork inherits omitted size and kind from the point. Keep only omitted
	// values unknown; explicit values remain known so Create can reject a
	// mismatch before the mutation instead of hiding it in the plan.
	if (cfg.PointID.IsUnknown() || !emptyString(cfg.PointID)) && req.State.Raw.IsNull() {
		if cfg.CPUs.IsNull() || cfg.CPUs.IsUnknown() {
			plan.CPUs = types.Int64Unknown()
		}
		if cfg.MemoryBytes.IsNull() || cfg.MemoryBytes.IsUnknown() {
			plan.MemoryBytes = types.Int64Unknown()
		}
		if cfg.Kind.IsNull() || cfg.Kind.IsUnknown() {
			plan.Kind = types.StringUnknown()
		}
	}
	if req.State.Raw.IsNull() {
		// Optional+computed attributes start unknown when omitted. Resolve only
		// the direct-boot ceilings the create request can represent; the API
		// supplies omitted descriptions and fork ceilings. Explicitly configured
		// unknown expressions stay unknown for Create to reject.
		if cfg.Name.IsNull() {
			plan.Name = types.StringUnknown()
		}
		if cfg.Labels.IsNull() {
			plan.Labels = types.MapUnknown(types.StringType)
		}
		if cfg.Tags.IsNull() {
			plan.Tags = types.ListUnknown(types.StringType)
		}
		fork := cfg.PointID.IsUnknown() || !emptyString(cfg.PointID)
		if cfg.MaxCPUs.IsNull() {
			plan.MaxCPUs = plan.CPUs
			if fork {
				plan.MaxCPUs = types.Int64Unknown()
			}
		}
		if cfg.MaxMemory.IsNull() {
			plan.MaxMemory = plan.MemoryBytes
			if fork {
				plan.MaxMemory = types.Int64Unknown()
			}
		}
	}
	// A replacement (an update whose plan Terraform will destroy-and-recreate)
	// runs the machine's create-side validations here, before any destroy:
	// a create-only failure discovered at apply would have already removed
	// the replaced machine. This is the last chance to fail the plan while
	// the existing machine is still intact. The per-attribute replace
	// decisions are not visible to this method — the framework collects them
	// separately — so machinePlansReplacement repeats the replace-time
	// modifiers' decisions from the plan and state in hand. A create (null
	// prior state) and a destroy (null plan) are not replacements.
	if !req.State.Raw.IsNull() && !req.Plan.Raw.IsNull() {
		var state machineModel
		resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
		if !resp.Diagnostics.HasError() && machinePlansReplacement(cfg, plan, state) {
			// The replacement's create-like re-plan leaves values unknown
			// that the apply resolves before its create RPC: the derived
			// attributes (phase/on/ip_address always; egress_all and
			// egress_rules re-derived, or a configured expression Terraform
			// resolves then), and any attribute whose configuration is an
			// expression over a resource made in the same apply — a boot
			// disk being replaced (disk_id = virtax_disk.other.id, the
			// import→replace flow) or a command over a disk Terraform
			// creates first. The create-side value check runs against this
			// plan, so refusing the plan's unknowns here would fail
			// replacements Terraform makes at apply, with the replaced
			// machine still standing — every one of these values is known
			// on the apply's own plan, where Create re-runs the same check
			// (and refuses a value still unknown there, before any RPC).
			// The checks that read KNOWN values keep failing the plan
			// early: non-OCI shapes, ceilings, fork inheritance. The
			// environment collections and the inside lists are NOT
			// element-checked here: an unknown element rides in a
			// whole-attribute unknown the carve-out above already excuses
			// (the element resolves before Create's refusal runs), and a
			// known collection with a known element holding an
			// unresolved reference fails exactly like the whole-attribute
			// case it stands in for — the value resolves at apply.
			// validateReplacementPlanEnv does the create-time conversion
			// the early checks need without element-level refusals.
			//
			// The same trade-off on a whole-attribute unknown env*
			// collection: it reads empty here, so an EFI replacement
			// whose environment is configured only through a value that
			// depends on a resource made in the same apply is NOT
			// refused at plan — the unknown resolves on the apply's own
			// plan and Create refuses there, after the replace destroy
			// has already removed the old machine. Refusing the plan
			// instead would also refuse the replacements Terraform must
			// make (the whole attribute resolves the moment the
			// dependency does), and there is no way at plan to tell that
			// case from a typo'd env on a plain EFI replacement. The
			// trade-off is documented in docs/resources/machine.md
			// (env attribute): resolve the dependency before replacing,
			// or apply in two steps, when an apply-after-destroy failure
			// would be costly.
			env := validateReplacementPlanEnv(ctx, plan, &resp.Diagnostics)
			validateResolvedMachineValues(plan, cfg, true, &resp.Diagnostics, replacementPlanUnknowns...)
			validateNonOCICreate(plan, env, &resp.Diagnostics)
			validateMachineCeilings(plan, &resp.Diagnostics)
			if !resp.Diagnostics.HasError() && !emptyString(plan.PointID) {
				// The same fork-shape check Create makes before its mutation,
				// against the point as it stands now: a fork replacement that
				// cannot be created is stopped at plan.
				validateForkCreate(ctx, cfg, plan, env, r.client, &resp.Diagnostics)
			}
		}
	}
	resp.Diagnostics.Append(resp.Plan.Set(ctx, &plan)...)
}

func machineState(ctx context.Context, m *client.Machine, prior *machineModel, says *client.ImageSays) machineModel {
	out := machineModel{
		ID:          types.StringValue(m.ID),
		Kind:        types.StringValue(m.Kind),
		CPUs:        types.Int64Value(int64(m.CPUs)),
		MemoryBytes: types.Int64Value(int64(m.MemoryBytes)),
		MaxCPUs:     types.Int64Value(int64(m.MaxCPUs)),
		MaxMemory:   types.Int64Value(int64(m.MaxMemory)),
		Phase:       types.StringValue(m.Phase),
		On:          types.StringValue(m.On),
		IPAddress:   types.StringValue(m.NetAddress),
		describedModel: describedModel{
			Name:   types.StringValue(m.Name),
			Labels: labelsValue(ctx, m.Labels),
			Tags:   listValue(m.Tags),
		},
	}
	if prior != nil {
		out.describedModel = out.adoptEmpty(prior.describedModel)
	}
	// The cluster reports no ceiling as 0; keep the prior one in state.
	if m.MaxCPUs == 0 && prior != nil && !prior.MaxCPUs.IsNull() && !prior.MaxCPUs.IsUnknown() {
		out.MaxCPUs = prior.MaxCPUs
	}
	if m.MaxMemory == 0 && prior != nil && !prior.MaxMemory.IsNull() && !prior.MaxMemory.IsUnknown() {
		out.MaxMemory = prior.MaxMemory
	}
	if prior != nil {
		out.DiskID = prior.DiskID
		if emptyString(prior.DiskID) && m.BootDiskID != "" {
			out.DiskID = types.StringValue(m.BootDiskID)
		}
		out.PointID = prior.PointID
		if origin := originOf(m); emptyString(prior.PointID) && origin != "" {
			out.PointID = types.StringValue(origin)
		}
		out.Command, out.Args, out.Env = prior.Command, prior.Args, prior.Env
		out.EnvSecret, out.EnvFrom, out.SecretFiles = prior.EnvSecret, prior.EnvFrom, prior.SecretFiles
		out.NetworkID = adoptEmptyString(optionalString(m.NetworkID), prior.NetworkID)
		out.Running = types.BoolValue(m.Phase == "running")
		out.EgressAll, out.EgressRules = egressState(ctx, m.Egress, m.NetworkID != "", prior.EgressRules)
		out.Kind = prior.Kind
		if emptyString(prior.Kind) || !emptyString(prior.PointID) {
			out.Kind = types.StringValue(m.Kind)
		}
	} else {
		out.DiskID, out.PointID = optionalString(m.BootDiskID), optionalString(originOf(m))
		insideInto(ctx, &out, m.Inside, says, nil)
		out.NetworkID = optionalString(m.NetworkID)
		out.Running = types.BoolValue(m.Phase == "running")
		out.EgressAll, out.EgressRules = egressState(ctx, m.Egress, m.NetworkID != "", types.ListNull(egressRuleObjectType()))
	}
	return out
}

// insideInto fills the six inside attributes from what the cluster says the
// machine runs. The cluster folds the boot image's command, args and
// variables into inside, so a value that is only the image's is left out: an
// unset attribute stays unset, a configured value that happens to equal the
// image's is kept when the prior state shows it was configured, and an
// explicitly empty configured value is kept as well, so it is not read back
// as null and does not plan a replacement on every apply.
func insideInto(ctx context.Context, out *machineModel, in *client.Inside, says *client.ImageSays, prior *machineModel) {
	insideIntoFork(ctx, out, in, says, nil, prior)
}

func insideIntoFork(ctx context.Context, out *machineModel, in *client.Inside, says *client.ImageSays, inherited *client.Inside, prior *machineModel) {
	out.Command, out.Args = types.ListNull(types.StringType), types.ListNull(types.StringType)
	out.Env, out.EnvSecret = types.MapNull(types.StringType), types.MapNull(types.StringType)
	out.EnvFrom, out.SecretFiles = types.ListNull(types.StringType), types.ListNull(secretFileObjectType())
	var priorCommand, priorArgs types.List
	var priorEnv, priorEnvSecret types.Map
	var priorEnvFrom, priorSecretFiles types.List
	if prior != nil {
		priorCommand, priorArgs, priorEnv = prior.Command, prior.Args, prior.Env
		priorEnvSecret, priorEnvFrom, priorSecretFiles = prior.EnvSecret, prior.EnvFrom, prior.SecretFiles
	}
	if says == nil {
		says = &client.ImageSays{}
	}
	if in == nil {
		in = &client.Inside{}
	}
	out.Command = imageOrConfigured(in.Command, says.Command, priorCommand)
	out.Args = imageOrConfigured(in.Args, says.Args, priorArgs)
	out.Env, out.EnvSecret = insideEnv(ctx, in.Env, says.Env, priorEnv)
	out.EnvFrom = listValue(in.EnvFrom)
	if inherited != nil {
		// Only an exact whole-attribute match is provably inherited. Partial
		// subtraction could hide an out-of-band removal or change.
		if priorCommand.IsNull() && equalStrings(in.Command, inherited.Command) {
			out.Command = types.ListNull(types.StringType)
		}
		if priorArgs.IsNull() && equalStrings(in.Args, inherited.Args) {
			out.Args = types.ListNull(types.StringType)
		}
		if priorEnv.IsNull() && priorEnvSecret.IsNull() && equalEnv(in.Env, inherited.Env) {
			out.Env, out.EnvSecret = types.MapNull(types.StringType), types.MapNull(types.StringType)
		}
		if priorEnvFrom.IsNull() && equalStrings(in.EnvFrom, inherited.EnvFrom) {
			out.EnvFrom = types.ListNull(types.StringType)
		}
	}
	out.Env = adoptEmptyMap(out.Env, priorEnv)
	out.EnvSecret = adoptEmptyMap(out.EnvSecret, priorEnvSecret)
	out.EnvFrom = adoptEmptyList(out.EnvFrom, priorEnvFrom)
	out.SecretFiles = adoptEmptyList(out.SecretFiles, priorSecretFiles)
	if inherited != nil && priorSecretFiles.IsNull() && equalSecretFiles(in.Files, inherited.Files) {
		return
	}
	if len(in.Files) > 0 {
		priorUsers := map[string]types.String{}
		if !priorSecretFiles.IsNull() && !priorSecretFiles.IsUnknown() {
			var files []secretFileModel
			if !priorSecretFiles.ElementsAs(ctx, &files, false).HasError() {
				for _, f := range files {
					priorUsers[f.Path.ValueString()] = f.User
				}
			}
		}
		items := make([]secretFileModel, 0, len(in.Files))
		for _, f := range in.Files {
			user := optionalString(f.User)
			if prior, ok := priorUsers[f.Path]; ok {
				user = adoptEmptyString(user, prior)
			}
			items = append(items, secretFileModel{
				Path:   types.StringValue(f.Path),
				Secret: types.StringValue(f.Secret.Store + "/" + f.Secret.Name),
				Mode:   optionalString(f.Mode),
				User:   user,
			})
		}
		if files, diags := types.ListValueFrom(ctx, secretFileObjectType(), items); !diags.HasError() {
			out.SecretFiles = files
		}
	}
}

// imageOrConfigured keeps the API's value when it differs from what the boot
// image says, and otherwise only when the prior state shows it was configured.
func imageOrConfigured(api, image []string, prior types.List) types.List {
	if !equalStrings(api, image) {
		return listValue(api)
	}
	if prior.IsNull() || prior.IsUnknown() {
		return types.ListNull(types.StringType)
	}
	// An explicitly empty command/args is the image's own as far as the API
	// can tell; keep the configured empty list so it does not plan a replace.
	if equalStrings(api, stringList(prior)) || len(prior.Elements()) == 0 {
		return prior
	}
	return types.ListNull(types.StringType)
}

// insideEnv splits the API's variables into the configuration's own and the
// secret ones, leaving out a literal the image alone contributes.
func insideEnv(ctx context.Context, in map[string]client.EnvValue, image map[string]string, prior types.Map) (types.Map, types.Map) {
	values := map[string]string{}
	secrets := map[string]string{}
	for name, v := range in {
		if v.Secret != nil {
			secrets[name] = v.Secret.Store + "/" + v.Secret.Name
			continue
		}
		if image[name] == v.Value {
			continue
		}
		values[name] = v.Value
	}
	if !prior.IsNull() && !prior.IsUnknown() {
		var configured map[string]string
		if !prior.ElementsAs(ctx, &configured, false).HasError() {
			for name, value := range configured {
				if _, ok := values[name]; ok {
					continue
				}
				if got, ok := in[name]; ok && got.Secret == nil && got.Value == value {
					values[name] = value
				}
			}
		}
	}
	return labelsValue(ctx, values), labelsValue(ctx, secrets)
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func equalEnv(a, b map[string]client.EnvValue) bool {
	if len(a) != len(b) {
		return false
	}
	for name, av := range a {
		bv, ok := b[name]
		if !ok || av.Value != bv.Value || (av.Secret == nil) != (bv.Secret == nil) {
			return false
		}
		if av.Secret != nil && *av.Secret != *bv.Secret {
			return false
		}
	}
	return true
}

func equalSecretFiles(a, b []client.SecretFile) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func stringList(list types.List) []string {
	if list.IsNull() || list.IsUnknown() {
		return nil
	}
	out := make([]string, 0, len(list.Elements()))
	for _, elem := range list.Elements() {
		if s, ok := elem.(types.String); ok && !s.IsNull() && !s.IsUnknown() {
			out = append(out, s.ValueString())
		}
	}
	return out
}

type secretFileModel struct {
	Path   types.String `tfsdk:"path"`
	Secret types.String `tfsdk:"secret"`
	Mode   types.String `tfsdk:"mode"`
	User   types.String `tfsdk:"user"`
}

func secretFileObjectType() attr.Type {
	return types.ObjectType{AttrTypes: map[string]attr.Type{
		"path":   types.StringType,
		"secret": types.StringType,
		"mode":   types.StringType,
		"user":   types.StringType,
	}}
}

// validateReplacementPlanEnv is the replacement path's read of the plan's
// environment: the same whole-collection conversion machineEnvironmentFromPlan
// makes for the early checks that need it, without the element-level
// refusals — those belong to Create on the apply's own plan, where the
// unknown element of the carve-out has resolved. An unknown element rides
// through here as a configured placeholder, the same treatment an unknown
// env literal gets (an empty value): the collection keeps an entry, so the
// only consumers — the "is any environment configured" checks — see the
// environment as configured either way. A whole-attribute unknown still
// reads empty here, as before: nothing is configured. That is the accepted
// trade-off, not an oversight — an EFI replacement whose environment is
// configured only through a whole-attribute unknown (a value that depends
// on a resource made in the same apply) is NOT refused at plan; the
// unknown resolves on the apply's own plan and Create refuses there,
// after the replace destroy has already removed the old machine. Refusing
// the plan instead would also refuse the replacements Terraform must make
// (see the carve-out on replacementPlanUnknowns), and no plan-time check
// can tell that case from a plain typo'd environment on an EFI
// replacement. The trade-off is documented in docs/resources/machine.md
// (env attribute). Shape errors that
// hold at plan regardless of resolution — a null element, a KNOWN
// reference that already reads malformed — are still reported, so an
// impossible value fails before the replace destroy. No placeholder
// reaches an RPC: the env value is only ever len()-checked, and Create
// re-runs the full element-level conversion on the apply's own plan.
func validateReplacementPlanEnv(ctx context.Context, plan machineModel, diags *diag.Diagnostics) client.MachineEnvironment {
	env := client.MachineEnvironment{}
	if !plan.Env.IsNull() && !plan.Env.IsUnknown() {
		for name, value := range plan.Env.Elements() {
			v, ok := value.(types.String)
			if !ok || v.IsNull() {
				diags.AddAttributeError(path.Root("env").AtMapKey(name), "Invalid environment variable", "Every environment variable must be a known, non-null string.")
				continue
			}
			if env.Env == nil {
				env.Env = map[string]client.EnvValue{}
			}
			env.Env[name] = client.EnvValue{Value: v.ValueString()}
		}
	}
	if !plan.EnvSecret.IsNull() && !plan.EnvSecret.IsUnknown() {
		for name, value := range plan.EnvSecret.Elements() {
			ref, ok := value.(types.String)
			if !ok || ref.IsNull() || ref.IsUnknown() {
				if !ok || ref.IsNull() {
					diags.AddAttributeError(path.Root("env_secret").AtMapKey(name), "Invalid secret reference", "Every secret reference must be a known, non-null string.")
				}
				// Unknown: the carve-out's; resolved at apply. It still
				// counts as configured, like an unknown env literal does:
				// a placeholder keeps the collection non-empty so the
				// environment checks (a secret on an efi machine, a
				// fork-cleared env) refuse at plan instead of the
				// replace destroy running first.
				if env.Env == nil {
					env.Env = map[string]client.EnvValue{}
				}
				env.Env[name] = client.EnvValue{Secret: &client.SecretRef{}}
				continue
			}
			r, err := parseSecretRef(ref.ValueString())
			if err != nil {
				diags.AddAttributeError(path.Root("env_secret").AtMapKey(name), "Invalid secret reference", err.Error())
				continue
			}
			if env.Env == nil {
				env.Env = map[string]client.EnvValue{}
			}
			env.Env[name] = client.EnvValue{Secret: &r}
		}
	}
	if !plan.EnvFrom.IsNull() && !plan.EnvFrom.IsUnknown() {
		for i, value := range plan.EnvFrom.Elements() {
			store, ok := value.(types.String)
			if !ok || store.IsNull() {
				diags.AddAttributeError(path.Root("env_from").AtListIndex(i), "Invalid secret store", "Every secret store must be a known, non-null string.")
				continue
			}
			// Unknown: a placeholder keeps the collection configured, the
			// same treatment the env and env_secret unknowns get above.
			if store.IsUnknown() {
				env.EnvFrom = append(env.EnvFrom, "")
				continue
			}
			env.EnvFrom = append(env.EnvFrom, store.ValueString())
		}
	}
	if !plan.SecretFiles.IsNull() && !plan.SecretFiles.IsUnknown() {
		for i, value := range plan.SecretFiles.Elements() {
			file, ok := value.(types.Object)
			if !ok || file.IsNull() || file.IsUnknown() {
				if !ok || file.IsNull() {
					diags.AddAttributeError(path.Root("secret_files").AtListIndex(i), "Invalid secret file", "Every secret file must be a known, non-null object.")
				}
				// Unknown element: a placeholder keeps the collection
				// configured, like the env/env_secret unknowns above.
				env.Files = append(env.Files, client.SecretFile{})
				continue // unknown: resolved at apply
			}
			for name, value := range file.Attributes() {
				if value.IsNull() && (name == "path" || name == "secret") {
					diags.AddAttributeError(path.Root("secret_files").AtListIndex(i).AtName(name), "Invalid secret file", "Secret file path and secret must be non-null.")
				}
			}
			var model secretFileModel
			diags.Append(file.As(ctx, &model, basetypes.ObjectAsOptions{})...)
			if diags.HasError() {
				continue
			}
			if model.Secret.IsUnknown() {
				// A known element whose reference is still unknown: the
				// same placeholder, so the collection stays configured;
				// the reference resolves at apply.
				env.Files = append(env.Files, client.SecretFile{})
				continue
			}
			r, err := parseSecretRef(model.Secret.ValueString())
			if err != nil {
				diags.AddAttributeError(path.Root("secret_files").AtListIndex(i), "Invalid secret reference", err.Error())
				continue
			}
			env.Files = append(env.Files, client.SecretFile{
				Path: model.Path.ValueString(), Secret: r,
				Mode: model.Mode.ValueString(), User: model.User.ValueString(),
			})
		}
	}
	return env
}

// machineEnvironmentFromPlan builds the environment with literal and secret
// variables, store-wide variables and secret files. Direct OCI create sends the
// whole environment; an OCI fork applies it afterward. EFI creates and forks
// reject environment configuration before mutation.
func machineEnvironmentFromPlan(ctx context.Context, plan machineModel, diags *diag.Diagnostics) client.MachineEnvironment {
	env := client.MachineEnvironment{}
	if !plan.Env.IsNull() && !plan.Env.IsUnknown() {
		for name, value := range plan.Env.Elements() {
			v, ok := value.(types.String)
			if !ok || v.IsNull() || v.IsUnknown() {
				diags.AddAttributeError(path.Root("env").AtMapKey(name), "Unresolved environment variable", "Every environment variable must be known and non-null before a machine RPC.")
			}
		}
		var lit map[string]string
		diags.Append(plan.Env.ElementsAs(ctx, &lit, false)...)
		for k, v := range lit {
			if env.Env == nil {
				env.Env = map[string]client.EnvValue{}
			}
			env.Env[k] = client.EnvValue{Value: v}
		}
	}
	if !plan.EnvSecret.IsNull() && !plan.EnvSecret.IsUnknown() {
		for name, value := range plan.EnvSecret.Elements() {
			ref, ok := value.(types.String)
			if !ok || ref.IsNull() || ref.IsUnknown() {
				diags.AddAttributeError(path.Root("env_secret").AtMapKey(name), "Unresolved secret reference", "Every secret reference must be known and non-null before a machine RPC.")
			}
		}
		var secrets map[string]string
		diags.Append(plan.EnvSecret.ElementsAs(ctx, &secrets, false)...)
		for name, ref := range secrets {
			r, err := parseSecretRef(ref)
			if err != nil {
				diags.AddAttributeError(path.Root("env_secret"), "Invalid secret reference", err.Error())
				continue
			}
			if env.Env == nil {
				env.Env = map[string]client.EnvValue{}
			}
			env.Env[name] = client.EnvValue{Secret: &r}
		}
	}
	if !plan.EnvFrom.IsNull() && !plan.EnvFrom.IsUnknown() {
		for i, value := range plan.EnvFrom.Elements() {
			store, ok := value.(types.String)
			if !ok || store.IsNull() || store.IsUnknown() {
				diags.AddAttributeError(path.Root("env_from").AtListIndex(i), "Unresolved secret store", "Every secret store must be known and non-null before a machine RPC.")
			}
		}
		env.EnvFrom = listStrings(ctx, plan.EnvFrom, diags)
	}
	if !plan.SecretFiles.IsNull() && !plan.SecretFiles.IsUnknown() {
		for i, value := range plan.SecretFiles.Elements() {
			file, ok := value.(types.Object)
			if !ok || file.IsNull() || file.IsUnknown() {
				diags.AddAttributeError(path.Root("secret_files").AtListIndex(i), "Unresolved secret file", "Every secret file must be known and non-null before a machine RPC.")
				continue
			}
			for name, value := range file.Attributes() {
				if value.IsUnknown() || value.IsNull() && (name == "path" || name == "secret") {
					diags.AddAttributeError(path.Root("secret_files").AtListIndex(i).AtName(name), "Unresolved secret file", "Secret file path and secret must be known and non-null; optional values must be known before a machine RPC.")
				}
			}
		}
		var files []secretFileModel
		diags.Append(plan.SecretFiles.ElementsAs(ctx, &files, false)...)
		for _, f := range files {
			r, err := parseSecretRef(f.Secret.ValueString())
			if err != nil {
				diags.AddAttributeError(path.Root("secret_files"), "Invalid secret reference", err.Error())
				continue
			}
			// An omitted mode sends the provider's 0400 default rather than
			// the cluster's world-readable 0644: the file holds a secret, so
			// read-only to its owner is the safe spelling. A cluster that
			// reports the sent mode back converges through the mode leg of
			// secretFilesDifferOnlyByEmptyUser.
			mode := f.Mode.ValueString()
			if f.Mode.IsNull() {
				mode = secretFileDefaultMode
			}
			sf := client.SecretFile{
				Path: f.Path.ValueString(), Secret: r,
				Mode: mode, User: f.User.ValueString(),
			}
			env.Files = append(env.Files, sf)
		}
	}
	return env
}

// validateResolvedCreateRequest rejects values the request cannot represent.
// Omitted fork kind/size/ceilings inherit from the point, and omitted
// descriptions are computed by the server. Every other unknown would otherwise
// become a zero value or an allow-all policy.
func validateResolvedCreateRequest(plan, cfg machineModel, diags *diag.Diagnostics) {
	validateResolvedMachineValues(plan, cfg, true, diags)
}

// replacementPlanUnknowns names every attribute the create-side value check
// may leave unknown on the replacement's create-like re-plan: the value
// Terraform resolves before the apply's create RPC, where Create re-runs the
// check without any carve-out. The replacement path only fails the plan
// early on the checks that read known values (non-OCI shapes, ceilings,
// fork inheritance).
//
// The carve-out is per whole attribute, element and all: Terraform resolves
// the configuration's expressions when it builds the apply's plan, and the
// re-plan of a replacement inherits that resolution — an unknown element
// inside a known env/env_secret/env_from/secret_files collection, or inside
// a known command/args list, is the piece of an attribute-wide unknown the
// plan left behind (a store or disk made in the same apply), and it resolves
// at the same moment the whole attribute would. Create keeps the refusal:
// on the apply's own plan a still-unknown element fails there, before any
// RPC and after the destroy — which is exactly what failing the replacement
// plan early would have prevented.
var replacementPlanUnknowns = []string{
	"disk_id", "kind", "cpus", "memory_bytes", "max_cpus", "max_memory_bytes",
	"command", "args", "env", "env_secret", "env_from", "secret_files",
	"network_id", "running", "egress_all", "egress_rules", "name", "labels", "tags",
}

// validateResolvedMachineValues refuses values an RPC cannot represent: an
// unknown would convert to a zero value or an allow-all policy. An omitted
// description is exempt on update too: a create that omitted labels or tags
// leaves null in state, UseStateForUnknown keeps only a non-null value, so
// Terraform plans both unknown on every later update, and the update RPC then
// does not name them — the cluster keeps its own and the read-back fills
// state. An explicitly configured unknown is still refused, on both paths: it
// may resolve to something the request would misrepresent. allowUnknown
// names attributes whose plan-side unknown must not fail THIS call: the
// replacement's create-like re-plan leaves values unknown that the apply
// resolves before its create RPC, and the caller checks the rest of the
// plan itself (replacementPlanUnknowns is the full set; egress was the
// first carve-out).
func validateResolvedMachineValues(plan, cfg machineModel, create bool, diags *diag.Diagnostics, allowUnknown ...string) {
	fork := !emptyString(plan.PointID)
	allowed := map[string]bool{}
	for _, name := range allowUnknown {
		allowed[name] = true
	}
	values := []struct {
		name       string
		value      attr.Value
		config     attr.Value
		inherits   bool
		serverMade bool
	}{
		{name: "disk_id", value: plan.DiskID, config: cfg.DiskID},
		{name: "kind", value: plan.Kind, config: cfg.Kind, inherits: true},
		{name: "cpus", value: plan.CPUs, config: cfg.CPUs, inherits: true},
		{name: "memory_bytes", value: plan.MemoryBytes, config: cfg.MemoryBytes, inherits: true},
		{name: "max_cpus", value: plan.MaxCPUs, config: cfg.MaxCPUs, inherits: true},
		{name: "max_memory_bytes", value: plan.MaxMemory, config: cfg.MaxMemory, inherits: true},
		{name: "command", value: plan.Command, config: cfg.Command},
		{name: "args", value: plan.Args, config: cfg.Args},
		{name: "env", value: plan.Env, config: cfg.Env},
		{name: "env_secret", value: plan.EnvSecret, config: cfg.EnvSecret},
		{name: "env_from", value: plan.EnvFrom, config: cfg.EnvFrom},
		{name: "secret_files", value: plan.SecretFiles, config: cfg.SecretFiles},
		{name: "network_id", value: plan.NetworkID, config: cfg.NetworkID},
		{name: "running", value: plan.Running, config: cfg.Running},
		{name: "egress_all", value: plan.EgressAll, config: cfg.EgressAll},
		{name: "egress_rules", value: plan.EgressRules, config: cfg.EgressRules},
		{name: "name", value: plan.Name, config: cfg.Name, serverMade: true},
		{name: "labels", value: plan.Labels, config: cfg.Labels, serverMade: true},
		{name: "tags", value: plan.Tags, config: cfg.Tags, serverMade: true},
	}
	operation := "update"
	if create {
		operation = "create"
	}
	for _, value := range values {
		if (!create && value.name == "disk_id") || !value.value.IsUnknown() {
			continue
		}
		if allowed[value.name] {
			continue
		}
		omitted := create || value.name == "labels" || value.name == "tags"
		if omitted && value.config.IsNull() && (value.serverMade || fork && value.inherits) {
			continue
		}
		diags.AddAttributeError(path.Root(value.name), "Unresolved "+operation+" value",
			value.name+" must be known before "+operation+"; no machine RPC was sent.")
	}
}

func resolvedStringList(ctx context.Context, list types.List, where path.Path, diags *diag.Diagnostics) []string {
	if list.IsNull() || list.IsUnknown() {
		return nil
	}
	for i, value := range list.Elements() {
		item, ok := value.(types.String)
		if !ok || item.IsNull() || item.IsUnknown() {
			diags.AddAttributeError(where.AtListIndex(i), "Unresolved list value", "Every list element must be known and non-null before a machine RPC.")
		}
	}
	return listStrings(ctx, list, diags)
}

// environmentEmpty reports whether an environment carries nothing at all. An
// explicitly empty configuration (env = {}) also lands here — but on a fork
// that is a *decision* to send no variables, and the cluster cannot tell a
// clearing from an inheritance in a FromPoint start, which has no Inside
// field at all. The distinction lives in the plan: envConfigured reports
// that the configuration named the empty set, and the fork then runs the
// environment RPC with an empty set instead of silently inheriting.
func environmentEmpty(e client.MachineEnvironment) bool {
	return len(e.Env) == 0 && len(e.EnvFrom) == 0 && len(e.Files) == 0
}

// envConfigured reports whether the plan's environment attributes name their
// values explicitly (including an explicit empty set) rather than omitting
// them: an empty-but-configured env on a fork clears, an omitted one
// inherits.
func envConfigured(plan machineModel) bool {
	configured := func(v attr.Value) bool {
		return v != nil && !v.IsNull() && !v.IsUnknown()
	}
	return configured(plan.Env) || configured(plan.EnvSecret) ||
		configured(plan.EnvFrom) || configured(plan.SecretFiles)
}

// validateResolvedEnvironment catches an env/env_secret key collision that was
// unknown during validation and has resolved by apply, before any RPC.
func validateResolvedEnvironment(plan machineModel, diags *diag.Diagnostics) {
	if plan.Env.IsNull() || plan.Env.IsUnknown() || plan.EnvSecret.IsNull() || plan.EnvSecret.IsUnknown() {
		return
	}
	for name := range plan.Env.Elements() {
		if _, ok := plan.EnvSecret.Elements()[name]; ok {
			diags.AddAttributeError(path.Root("env_secret"), "Duplicate environment variable",
				fmt.Sprintf("%q is set in both env and env_secret; set it in one or the other.", name))
		}
	}
}

func parseSecretRef(ref string) (client.SecretRef, error) {
	i := strings.IndexByte(ref, '/')
	if i <= 0 || i == len(ref)-1 {
		return client.SecretRef{}, fmt.Errorf("%q is not STORE/SECRET", ref)
	}
	return client.SecretRef{Store: ref[:i], Name: ref[i+1:]}, nil
}

func (r *machineResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan machineModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var cfg machineModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	env := machineEnvironmentFromPlan(ctx, plan, &resp.Diagnostics)
	validateResolvedEnvironment(plan, &resp.Diagnostics)
	validateResolvedBootSource(plan, &resp.Diagnostics)
	validateResolvedCreateRequest(plan, cfg, &resp.Diagnostics)
	validateNonOCICreate(plan, env, &resp.Diagnostics)
	validateMachineCeilings(plan, &resp.Diagnostics)
	nonOCI := !emptyString(plan.PointID) || plan.Kind.ValueString() == "efi"
	spec := client.MachineSpec{
		Start: client.MachineStart{
			DiskID:  plan.DiskID.ValueString(),
			PointID: plan.PointID.ValueString(),
			EFI:     plan.Kind.ValueString() == "efi",
		},
		CPUs:        uint32(plan.CPUs.ValueInt64()),
		MemoryBytes: uint64(plan.MemoryBytes.ValueInt64()),
		MaxCPUs:     uint32(plan.MaxCPUs.ValueInt64()),
		MaxMemory:   uint64(plan.MaxMemory.ValueInt64()),
		Command:     resolvedStringList(ctx, plan.Command, path.Root("command"), &resp.Diagnostics),
		Args:        resolvedStringList(ctx, plan.Args, path.Root("args"), &resp.Diagnostics),
		NetworkID:   plan.NetworkID.ValueString(),
		Egress:      egressFromModel(ctx, plan.EgressAll, plan.EgressRules, &resp.Diagnostics),
		Described:   plan.toClient(ctx, &resp.Diagnostics),
	}
	// Only a direct OCI create carries Inside. An OCI point fork uses the
	// follow-up environment RPC because FromPoint has no Inside field.
	if !nonOCI && !environmentEmpty(env) {
		spec.Environment = &env
	}
	if resp.Diagnostics.HasError() {
		return
	}
	// Conversion and resolved validation must all finish before even the
	// fork's point lookup; invalid input causes no client RPC at all.
	validateForkCreate(ctx, cfg, plan, env, r.client, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	// FromEfi and FromPoint have no Inside field. OCI already received the
	// full environment above; other boot kinds retain the stop/set/start path.
	// A post-create stop must wait for the initial start to settle first.
	// An explicitly empty configuration on a fork (env = {} with no other
	// environment attribute) is a decision, not an omission: the fork runs
	// the environment RPC with the empty set, clearing what the point
	// captured, instead of silently inheriting it.
	fork := !emptyString(plan.PointID)
	forkClearsEnv := fork && environmentEmpty(env) && envConfigured(plan)
	postCreateEnv := fork && !environmentEmpty(env)
	runningCreate := !postCreateEnv && !forkClearsEnv && plan.Running.ValueBool()
	m, err := r.client.CreateMachine(ctx, spec, runningCreate)
	// A forkClearsEnv create is confirmed only once its environment RPC has
	// actually run: the clear is a SetMachineEnvironment call that has not
	// happened yet at this point. Treating it as confirmed here would record
	// the configured empty env on a failed create as if the point's captured
	// variables had been cleared — exactly the inheritance the configuration
	// refused — so the failure path falls through to the unconfirmed
	// treatment below (all six inside attributes null) until
	// applyCreateEnvironment sets confirmed on success.
	environmentConfirmed := !fork || environmentEmpty(env) && !forkClearsEnv
	if m != nil && err == nil && (postCreateEnv || forkClearsEnv || !plan.Running.ValueBool()) {
		var confirmed bool
		m, confirmed, err = r.applyCreateEnvironment(ctx, m, env, plan.Running.ValueBool(), postCreateEnv || forkClearsEnv)
		environmentConfirmed = confirmed
	}
	if m != nil {
		// Preserve desired state on success. On a failed fork create, retain
		// the immutable identity from the request even if the API has already
		// cleared FromPoint, but record only confirmed inside values.
		out := machineState(ctx, m, &plan, nil)
		if err != nil && fork && !environmentConfirmed {
			out.DiskID, out.PointID = plan.DiskID, plan.PointID
			// A fork inherits its point's captured Inside. Before the requested
			// environment is confirmed, neither inherited nor returned values are
			// evidence of user configuration; command/args would force replacement.
			out.Command = types.ListNull(types.StringType)
			out.Args = types.ListNull(types.StringType)
			out.Env = types.MapNull(types.StringType)
			out.EnvSecret = types.MapNull(types.StringType)
			out.EnvFrom = types.ListNull(types.StringType)
			out.SecretFiles = types.ListNull(secretFileObjectType())
		}
		resp.Diagnostics.Append(resp.State.Set(ctx, out)...)
	}
	if err != nil {
		resp.Diagnostics.AddError("Create machine failed", err.Error())
	}
}

// applyCreateEnvironment retains the created machine on every later failure so
// the provider can record its ID. A point fork has no Inside in its start
// message, so its environment uses stop/set/start. The initial start must settle
// before Stop; the cluster refuses a second phase move while one is in progress.
func (r *machineResource) applyCreateEnvironment(ctx context.Context, created *client.Machine, env client.MachineEnvironment, running, setEnvironment bool) (*client.Machine, bool, error) {
	m := created
	confirmed := !setEnvironment
	if !phaseSettled(m) && m.WantedPhase != "" {
		next, err := r.client.WaitMachinePhase(ctx, m.ID, m.WantedPhase)
		if next != nil {
			m = next
		}
		if err != nil {
			return m, confirmed, err
		}
	}
	next, err := r.client.StopMachine(ctx, m.ID, true)
	if next != nil {
		m = next
	}
	if err != nil {
		return m, confirmed, err
	}
	if setEnvironment {
		next, err = r.client.SetMachineEnvironment(ctx, m.ID, env)
		if err == nil {
			confirmed = true
		}
		if next != nil {
			m = next
		}
		if err != nil {
			return m, confirmed, err
		}
	}
	if !running {
		return m, confirmed, nil
	}
	next, err = r.client.StartMachine(ctx, m.ID)
	if next != nil {
		m = next
	}
	return m, confirmed, err
}

func (r *machineResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state machineModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	m, err := r.client.GetMachine(ctx, state.ID.ValueString())
	if gone(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Read machine failed", err.Error())
		return
	}
	// A machine without a boot disk can no longer boot: whatever removed the
	// disk out of band left a machine this resource cannot restart or
	// resize meaningfully. That is drift, not a vanished resource — the
	// machine itself is still there, so the read does not drop it and does
	// not fail: it reports, and the state keeps describing the machine as
	// it is.
	if m.BootDiskID == "" {
		resp.Diagnostics.AddWarning("Boot disk is gone",
			fmt.Sprintf("the machine's boot disk is no longer attached (the cluster reports no boot disk for %s): "+
				"it may have been removed out of band. The machine can no longer start. Remove the machine, or "+
				"re-point it at a new disk, outside this resource — neither is something an update can do.",
				m.ID))
	}
	// Devices besides the boot disk and the first net device are real
	// cluster state this provider cannot see, update or remove: a machine
	// that carries them warns loudly instead of letting a plan that says
	// "one disk, one net" stand in for a machine that holds more.
	if len(m.ExtraBlocks) > 0 || len(m.ExtraNets) > 0 {
		detail := "the cluster reports devices on this machine outside this resource's boot disk (disk_id) and " +
			"first net device (network_id):"
		if len(m.ExtraBlocks) > 0 {
			detail += "\n  block devices: " + strings.Join(m.ExtraBlocks, ", ")
		}
		if len(m.ExtraNets) > 0 {
			detail += "\n  net devices: " + strings.Join(m.ExtraNets, ", ")
		}
		detail += "\nThey are not managed by this resource: plans and applies neither read, change nor remove " +
			"them. Manage them with vx (or the API), or replace the machine without them."
		resp.Diagnostics.AddWarning("Machine holds unmanaged devices", detail)
	}
	says, err := r.imageSays(ctx, m)
	if err != nil {
		resp.Diagnostics.AddError("Read machine failed", err.Error())
		return
	}
	// On the first read after import, machineState has not run yet, so use the
	// API's origin directly. Later reads retain point_id even after the API
	// clears from. A hibernated machine's from names its memory snapshot, not
	// a fork origin, and reads as none.
	pointID := state.PointID.ValueString()
	if emptyString(state.PointID) {
		pointID = originOf(m)
	}
	out := machineState(ctx, m, &state, says)
	// A read reports what the cluster says the machine runs now, so an
	// out-of-band change to its environment shows as drift. A fork also
	// inherits the point's captured Inside; exact matches to that baseline are
	// omitted along with the image's, or inherited values look configured.
	var inherited *client.Inside
	if pointID != "" {
		point, pointErr := r.client.GetPoint(ctx, pointID)
		if pointErr != nil {
			resp.Diagnostics.AddWarning("Read fork point failed",
				"Keeping prior inside state because the captured point baseline could not be read: "+pointErr.Error())
			resp.Diagnostics.Append(resp.State.Set(ctx, out)...)
			return
		}
		if point != nil {
			inherited = point.Inside
		}
	}
	insideIntoFork(ctx, &out, m.Inside, says, inherited, &state)
	resp.Diagnostics.Append(resp.State.Set(ctx, out)...)
}

// imageSays reads what the machine's boot image says it runs and reads, which
// is how a configured command, args or variable is told from the image's own.
// An efi machine has nothing inside, so it asks nothing.
func (r *machineResource) imageSays(ctx context.Context, m *client.Machine) (*client.ImageSays, error) {
	if m.Inside == nil || m.BootDiskID == "" {
		return nil, nil
	}
	d, err := r.client.GetDisk(ctx, m.BootDiskID)
	if err != nil {
		return nil, err
	}
	return d.ImageSays, nil
}

// phaseSettled reports whether a machine has arrived at the phase it is
// wanted in. While one is still starting, stopping, resuming or hibernating,
// the cluster refuses another phase move and a resize, so Update waits for it
// to arrive before planning the move from the phase it actually reached.
func phaseSettled(m *client.Machine) bool {
	return m.WantedPhase == "" || m.WantedPhase == m.Phase
}

// phaseChange says how to bring a machine to the phase the plan wants. The
// cluster resizes a running machine only, so a size change on a stopped,
// paused or hibernated one is brought up first; Update stops it again after
// the resize when the plan wants it stopped.
func phaseChange(running bool, m *client.Machine, resize bool) string {
	if m.WantedPhase != "running" && (running || resize) {
		// A paused or hibernated machine is resumed/woken, not started: the
		// cluster refuses Start unless the machine is wanted stopped.
		switch m.Phase {
		case "paused":
			return "resume"
		case "hibernated":
			return "wake"
		default:
			return "start"
		}
	}
	if !running && !resize && (m.Phase == "paused" || m.Phase == "hibernated") && m.WantedPhase == m.Phase {
		// running=false means "not actively running", not "destroy suspend
		// state". An unrelated update must not stop a settled suspended machine.
		return ""
	}
	if !running && m.WantedPhase != "stopped" {
		return "stop"
	}
	return ""
}

// restorePhase puts back a settled non-running phase that Update temporarily
// left for a resize. A failed phase RPC may have been accepted before its
// response was lost, so never issue a competing transition without a fresh
// read. The caller retains the last-known object when the phase is uncertain.
func (r *machineResource) restorePhase(ctx context.Context, id, phase string, current *client.Machine) (*client.Machine, error) {
	rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	fresh, err := r.client.GetMachine(rollbackCtx, id)
	if err != nil {
		return current, fmt.Errorf("cannot confirm current phase before restoring %s: %w", phase, err)
	}
	if fresh == nil {
		return current, fmt.Errorf("cannot confirm current phase before restoring %s: empty response", phase)
	}
	if phaseSettled(fresh) && fresh.Phase == phase {
		return fresh, nil
	}
	if !phaseSettled(fresh) {
		return fresh, fmt.Errorf("phase is unconfirmed: machine is still moving to %s; no competing restoration RPC was sent", fresh.WantedPhase)
	}
	// The settled phase is not the one Update started from. Restoration is only
	// valid from running, where the cluster accepts these transitions.
	if fresh.Phase != "running" {
		return fresh, fmt.Errorf("phase is unconfirmed: machine settled at %s instead of running; no competing restoration RPC was sent", fresh.Phase)
	}
	var restored *client.Machine
	switch phase {
	case "stopped":
		restored, err = r.client.StopMachine(rollbackCtx, id, false)
	case "paused":
		restored, err = r.client.PauseMachine(rollbackCtx, id)
	case "hibernated":
		restored, err = r.client.HibernateMachine(rollbackCtx, id)
	default:
		return fresh, fmt.Errorf("cannot restore unsupported phase %q", phase)
	}
	if restored != nil {
		return restored, err
	}
	return fresh, err
}

// egressNarrows reports whether moving from the machine's current policy to
// the planned one takes access away: allow-all to anything else, or rules to
// rules that stop allowing some traffic they used to let out. A narrowing
// must land before the machine is started, resumed or woken, so it is never
// up with the door still open.
//
// The rules are a first-match list whose unmatched traffic is let out, so
// whether one rule set is narrower than another is a question about
// permitted TRAFFIC, not about which allow rules vanished: a deny rule on
// 10.0.0.0/8 makes every allow on other blocks narrower than a set without
// it, even though no allow was removed. The comparison is therefore made on
// each policy's permitted set per block: the blocks any rule names (either
// action), plus the implicit catch-all outside them, decided by whether an
// unmatched packet is allowed (no matching deny) or denied. A block the old
// policy permitted and the new one does not is a narrowing; the reverse is
// not. Blocks neither policy names are governed by their implicit defaults,
// which the before/after pair decides together.
func egressNarrows(before, after client.Egress) bool {
	beforeAll := before.Everything != nil && *before.Everything
	afterAll := after.Everything != nil && *after.Everything
	if afterAll {
		return false // anything to allow-all is a widening
	}
	if beforeAll {
		return true
	}
	// Everything=false with no rules is the deny-all policy, not the empty
	// one: nothing gets out under it. Read through the loop below it would
	// name no blocks and every packet would fall to the implicit let-out —
	// a rules-to-deny-all move would plan as no narrowing and the machine
	// could be started, resumed or woken with the old, wider policy still
	// on it. The other direction (deny-all to anything) is a widening:
	// nothing was getting out, so no policy permits less.
	beforeDenyAll := before.Everything != nil && !*before.Everything
	afterDenyAll := after.Everything != nil && !*after.Everything
	if afterDenyAll {
		return !beforeDenyAll
	}
	if beforeDenyAll {
		return false
	}
	// The traffic question per named block: does this policy let a packet
	// to the block out? First match wins; no match defers to the implicit
	// default (let out). Ports are folded into the protocol key: a port
	// restriction is narrower than its absence, which blockAllows reports
	// conservatively — it answers for the WHOLE block, so a block allowed
	// only on some ports reads as allowed (a port-tightening on an
	// otherwise-unchanged set then plans as no narrowing, and lands before
	// the start anyway when the rules RPC carries it).
	blocks := map[string]struct{}{}
	for _, set := range [][]client.EgressRule{before.Rules, after.Rules} {
		for _, r := range set {
			blocks[r.To] = struct{}{}
		}
	}
	for block := range blocks {
		if blockAllows(before.Rules, block) && !blockAllows(after.Rules, block) {
			return true
		}
	}
	// A block only the BEFORE set names: unmatched traffic is let out, so
	// the old policy permitted it and its removal is a narrowing.
	for _, r := range before.Rules {
		if _, named := blocks[r.To]; !named {
			blocks[r.To] = struct{}{}
			if !blockAllows(after.Rules, r.To) {
				return true
			}
		}
	}
	return false
}

// machineNetName is the name of the net device the machine's read modeled —
// the device its NetworkID, address and egress policy came from. Every
// machine this provider makes names its net device net0, and the read falls
// back to the first device when none does, so the empty string only means a
// machine with no net device at all (no egress to set on it either); "net0"
// is kept as the request's name for that shape, matching the provider's own
// create.
func machineNetName(m *client.Machine) string {
	if m.NetName != "" {
		return m.NetName
	}
	return "net0"
}

// secretFilesLegacyModes reports whether the plan's secret_files carry the
// legacy-0644 shape the mode leg of secretFilesDifferOnlyByEmptyUser keeps
// equal: a state file at the old cluster default 0644 where the plan omits
// the mode (or the reverse after a refresh). That pairing plans no
// replacement, and Update's re-send converges it to the provider's 0400.
// A genuinely configured 0644 (set on both sides, or set in the plan) is a
// real value, not this shape, and re-sends nothing.
func secretFilesLegacyModes(ctx context.Context, plan, state types.List) bool {
	if plan.IsNull() || plan.IsUnknown() || state.IsNull() || state.IsUnknown() {
		return false
	}
	var planned, stated []secretFileModel
	diags := plan.ElementsAs(ctx, &planned, false)
	diags.Append(state.ElementsAs(ctx, &stated, false)...)
	if diags.HasError() || len(planned) != len(stated) {
		return false
	}
	legacy := false
	for i, f := range planned {
		s := stated[i]
		if f.Path != s.Path || f.Secret != s.Secret || f.User != s.User {
			return false // a real change; replacement handled it elsewhere
		}
		switch {
		case f.Mode.IsNull() && !s.Mode.IsNull() && s.Mode.ValueString() == secretFileLegacyMode:
			legacy = true // the state's old default beside an omitted mode
		case !f.Mode.IsNull() && s.Mode.IsNull() && f.Mode.ValueString() == secretFileLegacyMode:
			// The reverse pairing (a configured 0644 over a state that has
			// none) is a real value: the plan names 0644 and Update sends it
			// whenever the machine is stopped. Nothing to converge.
		}
	}
	return legacy
}

// blockAllows reports whether a packet to the block gets out under the
// rules: the first rule matching the block decides, and no match lets it
// out. Protocol-blind by design — the question is whether the block is
// reachable at all, and a policy that answers per protocol is narrower in
// exactly the ways the rules RPC re-lands before any start.
func blockAllows(rules []client.EgressRule, block string) bool {
	for _, r := range rules {
		if r.To == block {
			return r.Action != "deny"
		}
	}
	return true
}

func (r *machineResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state machineModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var cfg machineModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if !resp.Diagnostics.HasError() {
		// The same resolution as Create: a rule list or egress_all that was
		// unknown at plan is the one the configuration resolved to.
		plan = egressAtApply(ctx, plan, cfg, &resp.Diagnostics)
	}
	if !resp.Diagnostics.HasError() {
		validateResolvedMachineValues(plan, cfg, false, &resp.Diagnostics)
		machineEnvironmentFromPlan(ctx, plan, &resp.Diagnostics)
		validateResolvedEnvironment(plan, &resp.Diagnostics)
		resolvedStringList(ctx, plan.Command, path.Root("command"), &resp.Diagnostics)
		resolvedStringList(ctx, plan.Args, path.Root("args"), &resp.Diagnostics)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	validateImmutableMachineSource(state, plan, &resp.Diagnostics)
	validateResizeCeilings(plan, state, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	id := plan.ID.ValueString()
	described := plan.toClient(ctx, &resp.Diagnostics)
	egress := egressFromModel(ctx, plan.EgressAll, plan.EgressRules, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	m, err := r.client.UpdateMachine(ctx, id, described)
	if err != nil {
		resp.Diagnostics.AddError("Update machine failed", err.Error())
		return
	}
	if m == nil {
		resp.Diagnostics.AddError("Update machine failed", "the cluster returned no machine")
		return
	}
	// Once the first mutation succeeds, every later error must leave the last
	// confirmed remote object in state. Prior state supplies unapplied desired
	// fields; m supplies only what the cluster actually confirmed.
	fail := func(summary string, err error) {
		resp.Diagnostics.Append(resp.State.Set(ctx, machineState(ctx, m, &state, nil))...)
		resp.Diagnostics.AddError(summary, err.Error())
	}
	// Capture the original phase before waiting for an in-flight transition.
	// If that transition settles at running, Update still temporarily left the
	// original non-running phase and must restore it after a resize.
	originalPhase := m.Phase
	// A machine still moving to its wanted phase (a start or stop that has not
	// finished) refuses a second move or a resize, so let it arrive first: the
	// plan is then applied from the phase it actually reached.
	if !phaseSettled(m) {
		next, waitErr := r.client.WaitMachinePhase(ctx, id, m.WantedPhase)
		if next != nil {
			m = next
		}
		if waitErr != nil {
			fail("Wait for machine phase failed", waitErr)
			return
		}
	}
	resize := plan.CPUs.ValueInt64() != state.CPUs.ValueInt64() ||
		plan.MemoryBytes.ValueInt64() != state.MemoryBytes.ValueInt64()
	// Restore the phase Update temporarily leaves for a resize. If an in-flight
	// transition settles at running, its original phase is still the one to
	// restore; if it settles anywhere else, that settled phase is the target.
	// A desired running machine never needs restoration.
	restoreTo := ""
	if resize && !plan.Running.ValueBool() {
		if m.Phase == "running" {
			restoreTo = originalPhase
		} else {
			restoreTo = m.Phase
		}
		if restoreTo == "running" {
			restoreTo = ""
		}
	}
	// The cluster resizes a running machine only. One that already runs is
	// resized before any stop, so a plan that stops it keeps that order; any
	// other phase is brought up first and stopped again after the resize.
	if resize && m.Phase == "running" {
		next, resizeErr := r.client.ResizeMachine(ctx, id,
			uint32(plan.CPUs.ValueInt64()), uint64(plan.MemoryBytes.ValueInt64()))
		if next != nil {
			m = next
		}
		if resizeErr != nil {
			if restoreTo != "" && !plan.Running.ValueBool() {
				restored, restoreErr := r.restorePhase(ctx, id, restoreTo, m)
				if restored != nil {
					m = restored
				}
				if restoreErr != nil {
					fail("Resize machine failed", fmt.Errorf("%w; restoring phase %s was not completed: %v", resizeErr, restoreTo, restoreErr))
					return
				}
			}
			fail("Resize machine failed", resizeErr)
			return
		}
		resize = false
		if restoreTo != "" {
			restored, restoreErr := r.restorePhase(ctx, id, restoreTo, m)
			if restored != nil {
				m = restored
			}
			if restoreErr != nil {
				fail("Restore machine phase failed", fmt.Errorf("restoring phase %s was not completed: %w", restoreTo, restoreErr))
				return
			}
		}
	}
	change := phaseChange(plan.Running.ValueBool(), m, resize)
	// A narrower egress policy must be confirmed before the machine is
	// brought up: started, resumed or woken. Widening keeps the cluster's
	// order so a failed phase move does not stand between the plan and the
	// policy it asked for.
	if change != "" && change != "stop" && m.Egress != nil {
		narrowing := egressNarrows(*m.Egress, *egress)
		if narrowing && egressChanged(plan, m) {
			next, egressErr := r.client.SetMachineEgress(ctx, id, machineNetName(m), egress)
			if next != nil {
				m = next
				egress = nil // already confirmed
			}
			if egressErr != nil {
				fail("Set machine egress failed", egressErr)
				return
			}
		}
	}
	// The legacy-0644 convergence the mode leg promises: a file the state
	// reports at the old cluster default 0644 where the plan omits the mode
	// plans no replacement (secretFilesDifferOnlyByEmptyUser), but the mounted
	// file stays group- and world-readable until the environment is re-sent
	// with the provider's 0400 default. An update that reaches a machine
	// settled at stopped re-sends it here, before any phase move — the
	// environment RPC refuses a running machine, so one that stays up
	// converges on the first update that finds it stopped, and a stop-update
	// converges on the one after. EFI machines reject environment updates
	// outright, so they are skipped. The trigger is exact: the state's 0644
	// beside an omitted mode is the old default's shape, not a configured
	// mode, and the re-sent set is otherwise identical to what the machine
	// holds (every real environment change forces replacement).
	if m.Phase == "stopped" && phaseSettled(m) && plan.Kind.ValueString() != "efi" &&
		secretFilesLegacyModes(ctx, plan.SecretFiles, state.SecretFiles) {
		next, envErr := r.client.SetMachineEnvironment(ctx, id, machineEnvironmentFromPlan(ctx, plan, &resp.Diagnostics))
		if next != nil {
			m = next
		}
		if envErr != nil {
			fail("Set machine environment failed", envErr)
			return
		}
	}
	var phaseErr error
	switch change {
	case "start":
		var next *client.Machine
		next, phaseErr = r.client.StartMachine(ctx, id)
		if next != nil {
			m = next
		}
	case "resume":
		var next *client.Machine
		next, phaseErr = r.client.ResumeMachine(ctx, id)
		if next != nil {
			m = next
		}
	case "wake":
		var next *client.Machine
		next, phaseErr = r.client.WakeMachine(ctx, id)
		if next != nil {
			m = next
		}
	case "stop":
		var next *client.Machine
		next, phaseErr = r.client.StopMachine(ctx, id, false)
		if next != nil {
			m = next
		}
	default:
		// A machine already wanted in its target phase is only waited for:
		// starting one that is starting, or stopping one that is stopping, is
		// refused as WrongPhase.
		waitFor := ""
		if plan.Running.ValueBool() && m.Phase != "running" {
			waitFor = "running"
		} else if !plan.Running.ValueBool() && m.Phase != "stopped" &&
			m.Phase != "paused" && m.Phase != "hibernated" {
			waitFor = "stopped"
		}
		if waitFor != "" {
			next, waitErr := r.client.WaitMachinePhase(ctx, id, waitFor)
			if next != nil {
				m = next
			}
			phaseErr = waitErr
		}
	}
	if phaseErr != nil {
		// The RPC may have been accepted before its response or wait failed.
		// A competing restoration could be refused or undo a newer transition;
		// retain the best-known object and leave reconciliation to a fresh read.
		fail("Change machine phase failed", fmt.Errorf("%w; current phase is unconfirmed and no restoration RPC was sent", phaseErr))
		return
	}
	if resize {
		next, resizeErr := r.client.ResizeMachine(ctx, id,
			uint32(plan.CPUs.ValueInt64()), uint64(plan.MemoryBytes.ValueInt64()))
		if next != nil {
			m = next
		}
		if resizeErr != nil {
			if restoreTo != "" && !plan.Running.ValueBool() {
				restored, restoreErr := r.restorePhase(ctx, id, restoreTo, m)
				if restored != nil {
					m = restored
				}
				if restoreErr != nil {
					fail("Resize machine failed", fmt.Errorf("%w; restoring phase %s was not completed: %v", resizeErr, restoreTo, restoreErr))
					return
				}
			}
			fail("Resize machine failed", resizeErr)
			return
		}
		if restoreTo != "" && !plan.Running.ValueBool() {
			restored, restoreErr := r.restorePhase(ctx, id, restoreTo, m)
			if restored != nil {
				m = restored
			}
			if restoreErr != nil {
				fail("Restore machine phase failed", fmt.Errorf("restoring phase %s was not completed: %w", restoreTo, restoreErr))
				return
			}
		}
	}
	if egress != nil && egressChanged(plan, m) {
		next, egressErr := r.client.SetMachineEgress(ctx, id, machineNetName(m), egress)
		if next != nil {
			m = next
		}
		if egressErr != nil {
			fail("Set machine egress failed", egressErr)
			return
		}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, machineState(ctx, m, &plan, nil))...)
}

func (r *machineResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state machineModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := strings.TrimSpace(state.ID.ValueString())
	if id == "" {
		// The same guard every trackedDelete caller holds: a removal keyed
		// by the empty id is answered not-found, which gone() would turn
		// into a successful delete that drops the state and silently
		// orphans the machine — after the Get above answered not-found too,
		// skipping the stop. Refuse instead, before any RPC.
		resp.Diagnostics.AddError("Delete machine failed",
			"state names no id to remove; the machine may still exist on the cluster. "+
				"Remove it by hand (vx machine remove) or import it and delete it again.")
		return
	}
	// Remove accepts a stopped or hibernated machine; a paused one has to be
	// stopped first, since its memory is still held.
	if m, err := r.client.GetMachine(ctx, id); err == nil && m.Phase != "stopped" && m.Phase != "hibernated" {
		if _, err := r.client.StopMachine(ctx, id, true); err != nil {
			resp.Diagnostics.AddError("Stop machine before delete failed", err.Error())
			return
		}
	}
	if err := r.client.RemoveMachine(ctx, id); err != nil && !gone(err) {
		resp.Diagnostics.AddError("Delete machine failed", err.Error())
	}
}

func (r *machineResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importByNameOrID(ctx, "machine", req.ID, r.client.ListMachines,
		func(v *client.Machine) string { return v.ID },
		func(v *client.Machine) string { return v.Name }, resp)
}
