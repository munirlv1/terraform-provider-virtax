package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

type hostResource struct{ baseResource }

type hostModel struct {
	ID            types.String `tfsdk:"id"`
	Hostname      types.String `tfsdk:"hostname"`
	Mode          types.String `tfsdk:"mode"`
	MachineID     types.String `tfsdk:"machine_id"`
	Port          types.Int64  `tfsdk:"port"`
	Wakes         types.Bool   `tfsdk:"wakes"`
	ProxyProtocol types.Bool   `tfsdk:"proxy_protocol"`
	Ready         types.Bool   `tfsdk:"ready"`
	Resolves      types.Bool   `tfsdk:"resolves"`
	describedModel
}

func NewHostResource() resource.Resource { return &hostResource{} }

func (r *hostResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_host"
}

func (r *hostResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "A virtax host: a DNS name the cluster serves, routed to a port of a machine. " +
			"Creation waits until the name resolves and, for mode tls, a certificate is issued.",
		Attributes: mergeAttrs(describedAttrs(), map[string]schema.Attribute{
			"id": idAttr(),
			"hostname": schema.StringAttribute{
				Required:   true,
				Validators: []validator.String{hostname{}},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Description: "DNS name to serve, such as app.example.com or *.preview.example.com. Forces replacement when changed.",
			},
			"mode": schema.StringAttribute{
				Optional: true,
				Computed: true,
				PlanModifiers: []planmodifier.String{
					keepStateUnlessConfigured{},
					defaultWhenNew{stringValue: "http"},
					stringplanmodifier.RequiresReplace(),
				},
				Validators:  []validator.String{oneOfString{"http", "tls", "pass"}},
				Description: "http, tls or pass. Defaults to http.",
			},
			"machine_id": schema.StringAttribute{
				Optional: true,
				Description: "Machine connections go to; changing it re-points the host in place. " +
					"Clearing it detaches the host (connections are refused) until a machine_id is set again.",
			},
			"port": schema.Int64Attribute{
				Optional:   true,
				Computed:   true,
				Validators: []validator.Int64{intBetween{1, 65535}},
				PlanModifiers: []planmodifier.Int64{
					keepStateUnlessConfigured{},
					defaultWhenNew{int64Value: 80},
				},
				Description: "Port on the machine. Defaults to 80.",
			},
			"wakes": schema.BoolAttribute{
				Optional: true,
				Computed: true,
				Default:  booldefault.StaticBool(false),
				PlanModifiers: []planmodifier.Bool{
					keepStateUnlessConfigured{},
					boolplanmodifier.RequiresReplace(),
				},
			},
			"proxy_protocol": schema.BoolAttribute{
				Optional: true,
				Computed: true,
				Default:  booldefault.StaticBool(false),
				PlanModifiers: []planmodifier.Bool{
					keepStateUnlessConfigured{},
				},
				Description: "Serve PROXY protocol v1/v2 to the machine on this host's connections, so it " +
					"sees the client address. Changed in place (Host/ProxyProtocol), without replacement.",
			},
			"ready": schema.BoolAttribute{
				Computed: true,
				PlanModifiers: []planmodifier.Bool{
					// Computed-only: between plan and apply nothing changes it,
					// so an unknown reads as the last known value instead of a
					// spurious diff on every unrelated plan.
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"resolves": schema.BoolAttribute{
				Computed: true,
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
		}),
	}
}

func (r *hostResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientOf(req.ProviderData, &resp.Diagnostics)
}

func hostState(ctx context.Context, h *client.Host, prior *hostModel) hostModel {
	m := hostModel{
		ID:            types.StringValue(h.ID),
		Hostname:      types.StringValue(h.Hostname),
		Mode:          types.StringValue(h.Mode),
		Port:          types.Int64Value(int64(h.Port)),
		Wakes:         types.BoolValue(h.Wakes),
		ProxyProtocol: types.BoolValue(h.ProxyProtocol),
		Ready:         types.BoolValue(h.Ready),
		Resolves:      types.BoolValue(h.Resolves),
		describedModel: describedModel{
			Name:   types.StringValue(h.Name),
			Labels: labelsValue(ctx, h.Labels),
			Tags:   listValue(h.Tags),
		},
	}
	if prior != nil {
		m.describedModel = m.adoptEmpty(prior.describedModel)
	}
	// No machine from the API means the host is detached; keeping the prior
	// one would hide the detach from the next plan. An explicitly empty
	// configured machine_id is kept, since "" and null are different to the
	// framework.
	m.MachineID = optionalString(h.MachineID)
	if prior != nil {
		m.MachineID = adoptEmptyString(m.MachineID, prior.MachineID)
	}
	if prior != nil && h.Port == 0 {
		m.Port = prior.Port
	}
	return m
}

func (r *hostResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan hostModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// An unknown would convert to a zero value — port 0, mode "" — and the
	// cluster would build a host out of it. Refuse before any RPC.
	validateResolvedHost(plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	described := plan.toClient(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	h, err := r.client.CreateHost(ctx, client.HostSpec{
		Hostname:      plan.Hostname.ValueString(),
		Mode:          plan.Mode.ValueString(),
		MachineID:     plan.MachineID.ValueString(),
		Port:          uint32(plan.Port.ValueInt64()),
		Wakes:         plan.Wakes.ValueBool(),
		ProxyProtocol: plan.ProxyProtocol.ValueBool(),
		Described:     described,
	})
	if h != nil {
		// Keep the host in state even when it failed to become ready,
		// so destroy can clean it up instead of leaking it.
		resp.Diagnostics.Append(resp.State.Set(ctx, hostState(ctx, h, &plan))...)
	}
	if err != nil {
		resp.Diagnostics.AddError("Create host failed", err.Error())
	}
}

func (r *hostResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state hostModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	read(ctx, state.ID.ValueString(), r.client.GetHost, "Read host failed",
		readState{&resp.Diagnostics, resp.State.RemoveResource, func(v any) diag.Diagnostics {
			return resp.State.Set(ctx, v.(hostModel))
		}}, func(h *client.Host) any { return hostState(ctx, h, &state) })
}

// validateResolvedHost refuses host values an RPC cannot represent: an
// unknown mode would send "", an unknown port 0, an unknown wakes or
// proxy_protocol the bool false.
func validateResolvedHost(plan hostModel, diags *diag.Diagnostics) {
	for name, bad := range map[string]func() bool{
		"mode":           func() bool { return unknownString(plan.Mode) },
		"port":           func() bool { return unknownInt64(plan.Port) },
		"wakes":          func() bool { return unknownBool(plan.Wakes) },
		"proxy_protocol": func() bool { return unknownBool(plan.ProxyProtocol) },
		"machine_id":     func() bool { return unknownString(plan.MachineID) },
	} {
		if bad() {
			diags.AddAttributeError(path.Root(name), "Unresolved create value",
				name+" must be known before the host RPC; no host RPC was sent.")
		}
	}
}

func (r *hostResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state hostModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := plan.ID.ValueString()
	validateResolvedHost(plan, &resp.Diagnostics)
	// The CONFIG carries what the user set; the plan also carries values
	// inherited from prior state through Optional+Computed, and resending
	// those would revert an out-of-band rename or resurrect labels someone
	// removed between plan and apply. Merge the config's fields onto the
	// object as the cluster holds it now.
	var cfg hostModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	described := cfg.toClient(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	// Read the object fresh: the update carries what it actually holds plus
	// what the configuration changed.
	fresh, gerr := r.client.GetHost(ctx, id)
	if gerr != nil {
		resp.Diagnostics.AddError("Update host failed", gerr.Error())
		return
	}
	merged := applyDescribed(&client.Described{
		Name:   &fresh.Name,
		Labels: fresh.Labels,
		Tags:   fresh.Tags,
	}, described)
	h, err := r.client.UpdateHost(ctx, id, *merged)
	if err != nil {
		resp.Diagnostics.AddError("Update host failed", err.Error())
		return
	}
	// Clearing machine_id detaches the host (to=nil), whatever port says; a
	// port change re-points it, and a proxy_protocol change is set in place.
	// The detach runs before any re-point so a plan that both narrows the
	// route and clears it never re-points on the way down.
	var next *client.Host
	if emptyString(plan.MachineID) && !emptyString(state.MachineID) {
		next, err = r.client.DetachHost(ctx, id)
	} else if plan.MachineID.ValueString() != state.MachineID.ValueString() ||
		plan.Port.ValueInt64() != state.Port.ValueInt64() {
		next, err = r.client.PointHost(ctx, id, plan.MachineID.ValueString(), uint32(plan.Port.ValueInt64()))
	}
	if next != nil {
		h = next
	}
	if err == nil && plan.ProxyProtocol.ValueBool() != state.ProxyProtocol.ValueBool() {
		next, err = r.client.SetHostProxyProtocol(ctx, id, plan.ProxyProtocol.ValueBool())
		if next != nil {
			h = next
		}
	}
	if err != nil {
		// Metadata was updated, but the route was not confirmed. Keep the last
		// remote object and map unapplied fields from prior state, not the plan.
		resp.Diagnostics.Append(resp.State.Set(ctx, hostState(ctx, h, &state))...)
		resp.Diagnostics.AddError("Point host failed", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, hostState(ctx, h, &plan))...)
}

func (r *hostResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state hostModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	trackedDelete(ctx, state.ID.ValueString(), r.client.RemoveHost, "Delete host failed", &resp.Diagnostics)
}

func (r *hostResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}
