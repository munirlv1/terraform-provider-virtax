package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

type publicPortResource struct{ baseResource }

type publicPortModel struct {
	ID         types.String `tfsdk:"id"`
	Range      types.String `tfsdk:"range"`
	Protocol   types.String `tfsdk:"protocol"`
	Address    types.String `tfsdk:"address"`
	Port       types.Int64  `tfsdk:"port"`
	MachineID  types.String `tfsdk:"machine_id"`
	Net        types.String `tfsdk:"net"`
	TargetPort types.Int64  `tfsdk:"target_port"`
	From       types.List   `tfsdk:"from"`
	describedModel
}

func NewPublicPortResource() resource.Resource { return &publicPortResource{} }

func (r *publicPortResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_public_port"
}

func (r *publicPortResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	resp.Schema = schema.Schema{
		Description: "A public port (port forward) allocated from a cluster port range and routed to a " +
			"machine's net port. Release on destroy returns it to its range.",
		Attributes: mergeAttrs(describedAttrs(), map[string]schema.Attribute{
			"id": idAttr(),
			"range": schema.StringAttribute{
				Required:      true,
				PlanModifiers: replace,
				Description:   "Name of the cluster's port range, e.g. from `vx range list`.",
			},
			"protocol": schema.StringAttribute{
				Optional: true,
				Computed: true,
				PlanModifiers: []planmodifier.String{
					keepStateUnlessConfigured{},
					defaultWhenNew{stringValue: "tcp"},
					stringplanmodifier.RequiresReplace(),
				},
				Validators:  []validator.String{oneOfString{"tcp", "udp"}},
				Description: "\"tcp\" or \"udp\". Defaults to tcp.",
			},
			"address": schema.StringAttribute{
				Optional:      true,
				Computed:      true,
				PlanModifiers: []planmodifier.String{keepStateUnlessConfigured{}, stringplanmodifier.RequiresReplace()},
				Validators:    []validator.String{nonEmptyString{hint: "omit address to have the cluster pick one"}},
				Description:   "Outside address in the range. Omit to have the cluster pick one; an empty string is rejected.",
			},
			"port": schema.Int64Attribute{
				Optional:      true,
				Computed:      true,
				PlanModifiers: []planmodifier.Int64{keepStateUnlessConfigured{}, int64planmodifier.RequiresReplace()},
				Validators:    []validator.Int64{intBetween{1, 65535}},
				Description:   "Outside port. Omit to have the cluster allocate a free port from the range.",
			},
			"machine_id": schema.StringAttribute{
				Optional:    true,
				Description: "Machine the port routes to. Changing it re-points in place.",
			},
			"net": schema.StringAttribute{
				Optional: true,
				Computed: true,
				PlanModifiers: []planmodifier.String{
					keepStateUnlessConfigured{},
					defaultWhenNew{stringValue: "net0"},
				},
				Description: "Net device name on the machine. Defaults to net0.",
			},
			"target_port": schema.Int64Attribute{
				Optional:   true,
				Computed:   true,
				Validators: []validator.Int64{intBetween{1, 65535}},
				PlanModifiers: []planmodifier.Int64{
					keepStateUnlessConfigured{},
					defaultWhenNew{int64Value: 80},
				},
				Description: "Port inside the machine. Defaults to 80.",
			},
			"from": schema.ListAttribute{
				Optional:    true,
				ElementType: types.StringType,
				Validators:  []validator.List{nonNullStringElements{}, eachString{cidrOrIP{}}},
				Description: "Address blocks allowed to reach the port; empty means everyone, as does omitting from. The unset shape is the empty list: a configuration that omits from over a narrowed state clears the list back to everyone on the next apply.",
			},
		}),
	}
}

func (r *publicPortResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientOf(req.ProviderData, &resp.Diagnostics)
}

func publicPortState(ctx context.Context, p *client.PublicPort, prior *publicPortModel) publicPortModel {
	out := publicPortModel{
		ID:       types.StringValue(p.ID),
		Range:    types.StringValue(p.Range),
		Protocol: types.StringValue(p.Protocol),
		Address:  optionalString(p.Address),
		Port:     types.Int64Value(int64(p.Port)),
		describedModel: describedModel{
			Name:   types.StringValue(p.Name),
			Labels: labelsValue(ctx, p.Labels),
			Tags:   listValue(p.Tags),
		},
	}
	if prior != nil {
		out.describedModel = out.adoptEmpty(prior.describedModel)
		out.From = adoptEmptyList(listValue(p.From), prior.From)
	} else {
		out.From = listValue(p.From)
	}
	if p.Target != nil {
		out.MachineID = optionalString(p.Target.MachineID)
		out.Net = optionalString(p.Target.Net)
		out.TargetPort = types.Int64Value(int64(p.Target.Port))
	} else {
		// No target from the API means the port is detached: null only
		// machine_id, so the detach still shows. net and target_port stay as
		// the plan has them (the schema defaults them), or state could never
		// match a targetless port.
		out.MachineID = types.StringNull()
		if prior != nil {
			out.Net, out.TargetPort = prior.Net, prior.TargetPort
			out.MachineID = adoptEmptyString(out.MachineID, prior.MachineID)
		}
		if out.Net.IsNull() {
			// An import has only the ID in state, so seed the schema defaults:
			// the plan carries them, and the port is not replaced for them.
			out.Net, out.TargetPort = types.StringValue("net0"), types.Int64Value(80)
		}
	}
	return out
}

func portTargetFromModel(plan publicPortModel) *client.PortTarget {
	if emptyString(plan.MachineID) {
		return nil
	}
	return &client.PortTarget{
		MachineID: plan.MachineID.ValueString(),
		Net:       plan.Net.ValueString(),
		Port:      uint32(plan.TargetPort.ValueInt64()),
	}
}

func (r *publicPortResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan, cfg publicPortModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	protocol := plan.Protocol.ValueString()
	if protocol != "tcp" && protocol != "udp" {
		resp.Diagnostics.AddError("Invalid protocol", fmt.Sprintf("protocol %q is not tcp or udp", protocol))
		return
	}
	// A value the CONFIGURATION names but Terraform has not resolved must
	// never reach the allocate RPC: an unknown configured address or port
	// would ask the cluster to pick one while the configuration names one,
	// and an unknown configured net or target_port would route to net "" on
	// port 0. An unknown an OMITTED optional+computed attribute plans is the
	// cluster's choice, and is fine: the create omits it and the read-back
	// fills it.
	if unknownString(cfg.Address) || unknownInt64(cfg.Port) ||
		unknownString(cfg.Net) || unknownInt64(cfg.TargetPort) || unknownString(cfg.MachineID) {
		resp.Diagnostics.AddError("Unresolved create value",
			"configured address, port, machine_id, net and target_port must be known before the allocate RPC; no port RPC was sent.")
		return
	}
	spec := client.PublicPortSpec{
		Range:     plan.Range.ValueString(),
		Protocol:  protocol,
		Address:   plan.Address.ValueString(),
		Target:    portTargetFromModel(plan),
		From:      listStrings(ctx, plan.From, &resp.Diagnostics),
		Described: plan.toClient(ctx, &resp.Diagnostics),
	}
	if resp.Diagnostics.HasError() {
		return
	}
	if spec.Target != nil {
		// An omitted net or target_port plans unknown (Optional+Computed);
		// the schema defaults are what an omitted configuration means.
		if plan.Net.IsUnknown() {
			spec.Target.Net = "net0"
		}
		if plan.TargetPort.IsUnknown() {
			spec.Target.Port = 80
		}
	}
	if !plan.Port.IsNull() && !plan.Port.IsUnknown() {
		spec.Port = uint32(plan.Port.ValueInt64())
	}
	p, err := r.client.AllocatePort(ctx, spec)
	if p != nil {
		resp.Diagnostics.Append(resp.State.Set(ctx, publicPortState(ctx, p, &plan))...)
	}
	if err != nil {
		resp.Diagnostics.AddError("Allocate public port failed", err.Error())
	}
}

func (r *publicPortResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state publicPortModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	read(ctx, state.ID.ValueString(), r.client.GetPort, "Read public port failed",
		readState{&resp.Diagnostics, resp.State.RemoveResource, func(v any) diag.Diagnostics {
			return resp.State.Set(ctx, v.(publicPortModel))
		}}, func(p *client.PublicPort) any { return publicPortState(ctx, p, &state) })
}

func (r *publicPortResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state publicPortModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := plan.ID.ValueString()
	// The CONFIG carries what the user set; the plan also carries values
	// inherited from prior state through Optional+Computed, and resending
	// those would revert an out-of-band rename or resurrect labels someone
	// removed between plan and apply. Merge the config's fields onto the
	// object as the cluster holds it now (see host Update).
	var cfg publicPortModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	described := cfg.toClient(ctx, &resp.Diagnostics)
	from := listStrings(ctx, plan.From, &resp.Diagnostics)
	stateFrom := listStrings(ctx, state.From, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	fresh, gerr := r.client.GetPort(ctx, id)
	if gerr != nil {
		resp.Diagnostics.AddError("Update public port failed", gerr.Error())
		return
	}
	merged := applyDescribed(&client.Described{
		Name:   &fresh.Name,
		Labels: fresh.Labels,
		Tags:   fresh.Tags,
	}, described)
	p, err := r.client.UpdatePort(ctx, id, *merged)
	if err != nil {
		resp.Diagnostics.AddError("Update public port failed", err.Error())
		return
	}
	// Order the allow-list change against the re-point. The list fronts
	// whichever target the port routes to at the moment, so the direction of
	// the change decides the sequence:
	//
	//   - A NARROWING (the plan permits less: a list over an empty or unset
	//     state list, or a plan list that drops blocks the state kept) must
	//     land BEFORE the re-point, while the port still routes to the old
	//     machine. Applied after, the old (wider) list would front the new
	//     target for the window between the RPCs: the traffic the plan
	//     takes away reaches the machine the port is being moved to.
	//   - A WIDENING (the plan permits more: the clear back to everyone —
	//     a null or empty plan list is the unset shape, and the unset shape
	//     is everyone — or a plan list that keeps every block the state
	//     holds and adds some) must land AFTER the re-point. Applied
	//     before, the widened list would front the OLD target for the
	//     window: new blocks granted on the machine the plan is moving
	//     away from. The pre-REVIEW100 order applied every from change
	//     first, so the REVIEW99 clear (null over a set list) widened the
	//     OLD machine's reach for that window despite the comment of the
	//     day claiming a widening "cannot open the old target".
	//   - A change that both drops and adds blocks is mixed, and one allow
	//     call cannot make it safe both ways: the API reads an EMPTY list
	//     as everyone, so an intermediate intersection list cannot be sent
	//     when the blocks do not overlap. It follows the narrowing rule —
	//     allow first, narrow before you connect — trading a window where
	//     the plan's new blocks reach the old machine for one where its
	//     removed blocks reach the new one.
	//
	// A detach is a target change whose post-state routes nowhere: the same
	// rule puts a widening's detach first (the old list governing until the
	// route drops is the state quo) and a narrowing's allow first (the list
	// tightens while the route still stands).
	//
	// The trigger still compares the PLAN with prior state. `from` is
	// Optional without Computed and without UseStateForUnknown, so a
	// configuration that omits from plans a NULL list while the state holds
	// the old one — and that null IS the decision: on the cluster (verified
	// against build d1c2a2fb, rules 16) an omitted wrapper, an explicit
	// empty wrapper and an empty list all read as "everyone may reach this
	// port", with AllowPort always sending the wrapper, so the clear
	// travels as the empty list. Skipping the null instead — treating an
	// omitted configuration as "no decision" — left a port whose state held
	// a narrowed list with a permanent plan diff no apply could clear. A
	// null over an already-empty state compares equal and fires nothing.
	fromChanged := !plan.From.Equal(state.From)
	targetChanged := !plan.MachineID.Equal(state.MachineID) ||
		plan.Net.ValueString() != state.Net.ValueString() ||
		plan.TargetPort.ValueInt64() != state.TargetPort.ValueInt64()
	widening := allowListWidens(plan.From, state.From, from, stateFrom)
	// allowFirst: a from change alone, or one riding a target change that is
	// not a pure widening. Otherwise the allow runs after the re-point.
	allowFirst := fromChanged && (!targetChanged || !widening)
	allow := func() bool {
		next, allowErr := r.client.AllowPort(ctx, id, from)
		if next != nil {
			p = next
		}
		if allowErr != nil {
			// Keep the last confirmed remote object in state; prior state
			// supplies values the API omits. The retry re-plans the allow:
			// its trigger compares the plan with what the state still holds.
			resp.Diagnostics.Append(resp.State.Set(ctx, publicPortState(ctx, p, &state))...)
			resp.Diagnostics.AddError("Allow public port failed", allowErr.Error())
			return false
		}
		return true
	}
	point := func() bool {
		next, routeErr := r.client.PointPort(ctx, id, portTargetFromModel(plan))
		if next != nil {
			p = next
		}
		if routeErr != nil {
			// The allow that ran before this (a narrowing) is confirmed and
			// stays; the state keeps the last confirmed object either way.
			resp.Diagnostics.Append(resp.State.Set(ctx, publicPortState(ctx, p, &state))...)
			resp.Diagnostics.AddError("Route public port failed", routeErr.Error())
			return false
		}
		return true
	}
	if allowFirst && !allow() {
		return
	}
	if targetChanged && !point() {
		return
	}
	if fromChanged && !allowFirst && !allow() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, publicPortState(ctx, p, &plan))...)
}

// allowListWidens reports whether the planned from list permits MORE than the
// state's: the clear back to everyone (a null or empty plan list over a set
// state — the unset shape is everyone) or a plan list that keeps every block
// the state holds. Everything else a from change can be — a list over an
// unset state (everyone to a list), dropped blocks, or a mixed set — orders
// like a narrowing.
func allowListWidens(planFrom, stateFrom types.List, plan, state []string) bool {
	planSet := !planFrom.IsNull() && !planFrom.IsUnknown() && len(planFrom.Elements()) > 0
	stateSet := !stateFrom.IsNull() && !stateFrom.IsUnknown() && len(stateFrom.Elements()) > 0
	switch {
	case !planSet && !stateSet:
		return false
	case !planSet:
		return true // the clear: everyone again
	case !stateSet:
		return false // everyone to a list: a narrowing
	}
	kept := make(map[string]struct{}, len(state))
	for _, s := range state {
		kept[s] = struct{}{}
	}
	for _, p := range plan {
		delete(kept, p)
	}
	return len(kept) == 0 // every state block kept (and maybe more): a widening
}

func (r *publicPortResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state publicPortModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	trackedDelete(ctx, state.ID.ValueString(), r.client.ReleasePort, "Release public port failed", &resp.Diagnostics)
}

func (r *publicPortResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importByNameOrID(ctx, "public port", req.ID, r.client.ListPorts,
		func(v *client.PublicPort) string { return v.ID },
		func(v *client.PublicPort) string { return v.Name }, resp)
}
