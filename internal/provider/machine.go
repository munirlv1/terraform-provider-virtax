package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

type machineResource struct{ baseResource }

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
				Description:   "Boot disk ID, e.g. from virtax_disk. Required unless forking needs only point_id plus a copied disk.",
			},
			"point_id": schema.StringAttribute{
				Optional:      true,
				PlanModifiers: []planmodifier.String{adoptWhenEmpty{}},
				Description: "Point to fork from: the new machine carries on where the captured one left off, memory included. " +
					"A value that is not known at plan time (one that depends on a resource made in the same apply) " +
					"plans the replacement too, so the apply does not fail with an inconsistent plan.",
			},
			"kind": schema.StringAttribute{
				Optional:      true,
				Computed:      true,
				PlanModifiers: []planmodifier.String{keepStateUnlessConfigured{}, defaultWhenNew{stringValue: "oci"}, stringplanmodifier.RequiresReplace()},
				Validators:    []validator.String{oneOfString{"oci", "efi"}},
				Description:   "\"oci\" (container image disk) or \"efi\" (firmware boot). Ignored for a point fork, which keeps the point's kind.",
			},
			"cpus": schema.Int64Attribute{
				Optional: true,
				Computed: true,
				PlanModifiers: []planmodifier.Int64{
					keepStateUnlessConfigured{},
					defaultWhenNew{int64Value: 1},
				},
				Validators: []validator.Int64{intBetween{1, 1<<32 - 1}},
				Description: "Processors. Defaults to 1 (a fork ignores it: the fork keeps the point's size). " +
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
				Description: "Memory in bytes. Defaults to 1 GiB (a fork ignores it: the fork keeps the point's size). " +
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
				ElementType: types.StringType,
				PlanModifiers: []planmodifier.List{
					requiresReplaceUnlessEmpty{},
				},
				Description: "Command to run inside an oci machine, over what its image says.",
			},
			"args": schema.ListAttribute{
				Optional:    true,
				ElementType: types.StringType,
				PlanModifiers: []planmodifier.List{
					requiresReplaceUnlessEmpty{},
				},
			},
			"env": schema.MapAttribute{
				Optional:    true,
				ElementType: types.StringType,
				PlanModifiers: []planmodifier.Map{
					requiresReplaceUnlessEmpty{},
				},
				Description: "Environment variables for an oci machine.",
			},
			"env_secret": schema.MapAttribute{
				Optional:    true,
				ElementType: types.StringType,
				PlanModifiers: []planmodifier.Map{
					requiresReplaceUnlessEmpty{},
				},
				Description: "Environment variables whose value is a secret, as name to STORE/SECRET " +
					"(from a virtax_secret_store). The name is an attribute key, so the value itself " +
					"is not sensitive here; the secret's value never enters state.",
			},
			"env_from": schema.ListAttribute{
				Optional:    true,
				ElementType: types.StringType,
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
					"in state.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"path":   schema.StringAttribute{Required: true, Description: "Path of the file, e.g. /run/secrets/db."},
						"secret": schema.StringAttribute{Required: true, Description: "The secret, STORE/SECRET."},
						"mode": schema.StringAttribute{
							Optional:    true,
							Validators:  []validator.String{octalMode{}},
							Description: "Octal mode such as \"0400\". Defaults to 0644.",
						},
						"user": schema.StringAttribute{
							Optional:    true,
							Description: "User that may read it.",
						},
					},
				},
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
				Optional:    true,
				Computed:    true,
				Default:     booldefault.StaticBool(true),
				Description: "Whether the machine should be running. Apply starts/stops it and waits for the phase.",
			},
			"phase": schema.StringAttribute{
				Computed:    true,
				Description: "stopped, running, paused or hibernated, as last read.",
			},
			"on": schema.StringAttribute{
				Computed:    true,
				Description: "Worker node the machine is placed on.",
			},
			"ip_address": schema.StringAttribute{
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
				Description:   "Address of the first net device, when assigned.",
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
func (r *machineResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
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
	// A fork's size is the point's, not the schema default: an unset
	// cpus/memory stays unknown, so the create answer can report what the
	// point gave the machine without an inconsistent plan.
	if !cfg.PointID.IsNull() && req.State.Raw.IsNull() {
		if cfg.CPUs.IsNull() {
			plan.CPUs = types.Int64Unknown()
		}
		if cfg.MemoryBytes.IsNull() {
			plan.MemoryBytes = types.Int64Unknown()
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
		out.DiskID, out.PointID = optionalString(m.BootDiskID), optionalString(m.FromPoint)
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
	out.Env = adoptEmptyMap(out.Env, priorEnv)
	out.EnvSecret = adoptEmptyMap(out.EnvSecret, priorEnvSecret)
	out.EnvFrom = adoptEmptyList(listValue(in.EnvFrom), priorEnvFrom)
	out.SecretFiles = adoptEmptyList(out.SecretFiles, priorSecretFiles)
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

// machineEnvironmentFromPlan builds the environment with any secret variables,
// store-wide variables and secret files. Literal env is sent at create; the
// secret parts are applied with Inside/Environment so their values never pass
// through state.
func machineEnvironmentFromPlan(ctx context.Context, plan machineModel, diags *diag.Diagnostics) client.MachineEnvironment {
	env := client.MachineEnvironment{}
	if !plan.Env.IsNull() && !plan.Env.IsUnknown() {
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
		env.EnvFrom = listStrings(ctx, plan.EnvFrom, diags)
	}
	if !plan.SecretFiles.IsNull() && !plan.SecretFiles.IsUnknown() {
		var files []secretFileModel
		diags.Append(plan.SecretFiles.ElementsAs(ctx, &files, false)...)
		for _, f := range files {
			r, err := parseSecretRef(f.Secret.ValueString())
			if err != nil {
				diags.AddAttributeError(path.Root("secret_files"), "Invalid secret reference", err.Error())
				continue
			}
			sf := client.SecretFile{
				Path: f.Path.ValueString(), Secret: r,
				Mode: f.Mode.ValueString(), User: f.User.ValueString(),
			}
			env.Files = append(env.Files, sf)
		}
	}
	return env
}

// createSize reads a create plan's size, falling back to the default when the
// plan leaves it unknown (a fork takes the point's size, not the default).
func createSize(v types.Int64, fallback int64) int64 {
	if v.IsUnknown() || v.IsNull() {
		return fallback
	}
	return v.ValueInt64()
}

func environmentEmpty(e client.MachineEnvironment) bool {
	return len(e.Env) == 0 && len(e.EnvFrom) == 0 && len(e.Files) == 0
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
	if !resp.Diagnostics.HasError() {
		plan = egressAtApply(ctx, plan, cfg, &resp.Diagnostics)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	spec := client.MachineSpec{
		Start: client.MachineStart{
			DiskID:  plan.DiskID.ValueString(),
			PointID: plan.PointID.ValueString(),
			EFI:     plan.Kind.ValueString() == "efi",
		},
		CPUs:        uint32(createSize(plan.CPUs, 1)),
		MemoryBytes: uint64(createSize(plan.MemoryBytes, 1<<30)),
		MaxCPUs:     uint32(plan.MaxCPUs.ValueInt64()),
		MaxMemory:   uint64(plan.MaxMemory.ValueInt64()),
		Command:     listStrings(ctx, plan.Command, &resp.Diagnostics),
		Args:        listStrings(ctx, plan.Args, &resp.Diagnostics),
		NetworkID:   plan.NetworkID.ValueString(),
		Egress:      egressFromModel(ctx, plan.EgressAll, plan.EgressRules, &resp.Diagnostics),
		Described:   plan.toClient(ctx, &resp.Diagnostics),
	}
	if resp.Diagnostics.HasError() {
		return
	}
	env := machineEnvironmentFromPlan(ctx, plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	// A machine reads its environment when it starts. When there is an
	// environment to set (secret variables, store-wide variables, secret
	// files), create it stopped, set the environment, then start it, so the
	// first boot already sees it.
	haveEnv := !environmentEmpty(env)
	startRunning := plan.Running.ValueBool() && !haveEnv
	m, err := r.client.CreateMachine(ctx, spec, startRunning)
	if m != nil && err == nil && haveEnv {
		m, err = r.applyCreateEnvironment(ctx, m.ID, env, plan.Running.ValueBool())
	} else if m != nil && err == nil && !plan.Running.ValueBool() {
		// The cluster creates every machine wanted running; a plan that wants
		// it stopped has to stop it once it exists.
		m, err = r.client.StopMachine(ctx, m.ID, true)
	}
	if m != nil {
		resp.Diagnostics.Append(resp.State.Set(ctx, machineState(ctx, m, &plan, nil))...)
	}
	if err != nil {
		resp.Diagnostics.AddError("Create machine failed", err.Error())
	}
}

// applyCreateEnvironment gives a just-created machine its environment so its
// first start already sees it. The cluster makes a machine create start it,
// and a machine reads its environment only when it starts, so: stop the
// machine, set the environment while it is stopped, and start it again if it
// should be running. A machine left not-running keeps the environment and
// reads it the next time it starts.
func (r *machineResource) applyCreateEnvironment(ctx context.Context, id string, env client.MachineEnvironment, running bool) (*client.Machine, error) {
	if _, err := r.client.StopMachine(ctx, id, true); err != nil {
		return nil, err
	}
	m, err := r.client.SetMachineEnvironment(ctx, id, env)
	if err != nil {
		return nil, err
	}
	if !running {
		return m, nil
	}
	return r.client.StartMachine(ctx, id)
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
	says, err := r.imageSays(ctx, m)
	if err != nil {
		resp.Diagnostics.AddError("Read machine failed", err.Error())
		return
	}
	out := machineState(ctx, m, &state, says)
	// A read reports what the cluster says the machine runs now, so an
	// out-of-band change to its environment shows as drift.
	insideInto(ctx, &out, m.Inside, says, &state)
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
	if !running && m.WantedPhase != "stopped" {
		return "stop"
	}
	return ""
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
	if resp.Diagnostics.HasError() {
		return
	}
	id := plan.ID.ValueString()
	m, err := r.client.UpdateMachine(ctx, id, plan.toClient(ctx, &resp.Diagnostics))
	if err != nil {
		resp.Diagnostics.AddError("Update machine failed", err.Error())
		return
	}
	// Whether the machine already ran when this update found it. One that did
	// not and runs after the settle below was brought up by this update, so a
	// resize that then fails has to put it back when the plan wants it stopped.
	runningBefore := m.Phase == "running"
	// A machine still moving to its wanted phase (a start or stop that has not
	// finished) refuses a second move or a resize, so let it arrive first: the
	// plan is then applied from the phase it actually reached.
	if !phaseSettled(m) {
		if m, err = r.client.WaitMachinePhase(ctx, id, m.WantedPhase); err != nil {
			resp.Diagnostics.AddError("Wait for machine phase failed", err.Error())
			return
		}
	}
	resize := plan.CPUs.ValueInt64() != state.CPUs.ValueInt64() ||
		plan.MemoryBytes.ValueInt64() != state.MemoryBytes.ValueInt64()
	// The cluster resizes a running machine only. One that already runs is
	// resized before any stop, so a plan that stops it keeps that order; any
	// other phase is brought up first and stopped again after the resize.
	if resize && m.Phase == "running" {
		if m, err = r.client.ResizeMachine(ctx, id,
			uint32(plan.CPUs.ValueInt64()), uint64(plan.MemoryBytes.ValueInt64())); err != nil {
			if !runningBefore && !plan.Running.ValueBool() {
				// The settle brought it up for the resize: put it back, or a
				// failed apply would leave it running with state saying stopped.
				if _, stopErr := r.client.StopMachine(ctx, id, false); stopErr != nil {
					resp.Diagnostics.AddError("Resize machine failed",
						err.Error()+"; putting the machine back to stopped failed: "+stopErr.Error())
					return
				}
			}
			resp.Diagnostics.AddError("Resize machine failed", err.Error())
			return
		}
		resize = false
	}
	change := phaseChange(plan.Running.ValueBool(), m, resize)
	switch change {
	case "start":
		if m, err = r.client.StartMachine(ctx, id); err != nil {
			resp.Diagnostics.AddError("Change machine phase failed", err.Error())
			return
		}
	case "resume":
		if m, err = r.client.ResumeMachine(ctx, id); err != nil {
			resp.Diagnostics.AddError("Change machine phase failed", err.Error())
			return
		}
	case "wake":
		if m, err = r.client.WakeMachine(ctx, id); err != nil {
			resp.Diagnostics.AddError("Change machine phase failed", err.Error())
			return
		}
	case "stop":
		if m, err = r.client.StopMachine(ctx, id, false); err != nil {
			resp.Diagnostics.AddError("Change machine phase failed", err.Error())
			return
		}
	default:
		// A machine already wanted in its target phase is only waited for:
		// starting one that is starting, or stopping one that is stopping, is
		// refused as WrongPhase.
		if plan.Running.ValueBool() && m.Phase != "running" {
			if m, err = r.client.WaitMachinePhase(ctx, id, "running"); err != nil {
				resp.Diagnostics.AddError("Change machine phase failed", err.Error())
				return
			}
		} else if !plan.Running.ValueBool() && m.Phase != "stopped" {
			if m, err = r.client.WaitMachinePhase(ctx, id, "stopped"); err != nil {
				resp.Diagnostics.AddError("Change machine phase failed", err.Error())
				return
			}
		}
	}
	if resize {
		if m, err = r.client.ResizeMachine(ctx, id,
			uint32(plan.CPUs.ValueInt64()), uint64(plan.MemoryBytes.ValueInt64())); err != nil {
			if !plan.Running.ValueBool() {
				// It was brought up only for the resize: put it back, or a
				// failed apply would leave it running with state saying stopped.
				// A rollback that fails is reported too, because that is
				// exactly the state the machine is then left in.
				if _, stopErr := r.client.StopMachine(ctx, id, false); stopErr != nil {
					resp.Diagnostics.AddError("Resize machine failed",
						err.Error()+"; putting the machine back to stopped failed: "+stopErr.Error())
					return
				}
			}
			resp.Diagnostics.AddError("Resize machine failed", err.Error())
			return
		}
		if !plan.Running.ValueBool() {
			if m, err = r.client.StopMachine(ctx, id, false); err != nil {
				resp.Diagnostics.AddError("Change machine phase failed", err.Error())
				return
			}
		}
	}
	if egressChanged(plan, m) {
		m, err = r.client.SetMachineEgress(ctx, id, "net0", egressFromModel(ctx, plan.EgressAll, plan.EgressRules, &resp.Diagnostics))
		if err != nil {
			resp.Diagnostics.AddError("Set machine egress failed", err.Error())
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
	id := state.ID.ValueString()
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
