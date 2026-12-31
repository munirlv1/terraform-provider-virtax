package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

type pointResource struct{ baseResource }

type pointModel struct {
	ID        types.String `tfsdk:"id"`
	MachineID types.String `tfsdk:"machine_id"`
	BootDisk  types.String `tfsdk:"boot_disk"`
	Ready     types.Bool   `tfsdk:"ready"`
	Doubtful  types.String `tfsdk:"doubtful"`
	Pinned    types.Bool   `tfsdk:"pinned"`
	describedModel
}

func NewPointResource() resource.Resource { return &pointResource{} }

func (r *pointResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_point"
}

func (r *pointResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "A point captured from a machine: memory and disks marked together, ready to fork " +
			"new machines from (virtax_machine with point_id). Creation waits until the point is ready.",
		Attributes: mergeAttrs(describedAttrs(), map[string]schema.Attribute{
			"id": idAttr(),
			"machine_id": schema.StringAttribute{
				Required:   true,
				Validators: []validator.String{nonEmptyString{hint: "ID of the machine to capture"}},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Description: "Machine to capture. It must be running, paused or hibernated.",
			},
			"ready": schema.BoolAttribute{
				Computed: true,
				PlanModifiers: []planmodifier.Bool{
					// Computed-only: between plan and apply nothing changes it,
					// so an unknown reads as the last known value instead of
					// showing a spurious ready/doubtful/boot_disk diff on every
					// plan that touches another attribute.
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"doubtful": schema.StringAttribute{
				Computed: true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
				Description: "Why what the point holds cannot be vouched for (virtax rules 5), null while it can. " +
					"From rules 13 a doubtful point is put to no new use: forking a machine from it is refused " +
					"by the cluster.",
			},
			"boot_disk": schema.StringAttribute{
				Computed: true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
				Description: "The point's own (frozen) boot disk, the disk the machine was captured " +
					"from at the instant of the capture. A fork's boot disk is a copy of this disk " +
					"(virtax_disk with copy_of), not of the machine's live disk: from 0.1.22 a fork " +
					"only takes a block that descends from the point's disk of the same name, and a " +
					"copy of the live disk carries writes the capture does not hold.",
			},
			"pinned": schema.BoolAttribute{
				Optional: true,
				Computed: true,
				PlanModifiers: []planmodifier.Bool{
					keepStateUnlessConfigured{},
					defaultWhenNew{boolValue: false},
				},
				Description: "Whether the cluster keeps the point on workers, so any worker can fork a " +
					"machine from it without moving anything first (Point/Pin). A pinned point is kept " +
					"on every worker of its architecture. Defaults to false.",
			},
		}),
	}
}

func (r *pointResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientOf(req.ProviderData, &resp.Diagnostics)
}

func pointState(ctx context.Context, p *client.Point, prior *pointModel) pointModel {
	m := pointModel{
		ID:       types.StringValue(p.ID),
		Ready:    types.BoolValue(p.Ready),
		Doubtful: optionalString(p.Doubtful),
		Pinned:   types.BoolValue(p.Pinned),
		BootDisk: optionalString(p.Disks["boot"]),
		describedModel: describedModel{
			Name:   types.StringValue(p.Name),
			Labels: labelsValue(ctx, p.Labels),
			Tags:   listValue(p.Tags),
		},
	}
	if prior != nil {
		m.describedModel = m.adoptEmpty(prior.describedModel)
	}
	if prior != nil {
		m.MachineID = prior.MachineID
		if emptyString(prior.MachineID) && p.Of != "" {
			m.MachineID = types.StringValue(p.Of)
		}
	} else {
		m.MachineID = optionalString(p.Of)
	}
	return m
}

func (r *pointResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan pointModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	described := plan.toClient(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if unknownString(plan.MachineID) || unknownBool(plan.Pinned) {
		resp.Diagnostics.AddAttributeError(path.Root("pinned"), "Unresolved create value",
			"machine_id and pinned must be known before the capture RPC; no point RPC was sent.")
		return
	}
	p, err := r.client.CapturePoint(ctx, plan.MachineID.ValueString(), described)
	if p != nil && err == nil && plan.Pinned.ValueBool() {
		pinned, perr := r.client.PinPoint(ctx, p.ID, nil)
		if pinned != nil {
			p = pinned
		}
		err = perr
	}
	if p != nil {
		resp.Diagnostics.Append(resp.State.Set(ctx, pointState(ctx, p, &plan))...)
	}
	if err != nil {
		resp.Diagnostics.AddError("Capture point failed", err.Error())
	}
}

func (r *pointResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state pointModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	read(ctx, state.ID.ValueString(), r.client.GetPoint, "Read point failed",
		readState{&resp.Diagnostics, resp.State.RemoveResource, func(v any) diag.Diagnostics {
			return resp.State.Set(ctx, v.(pointModel))
		}}, func(p *client.Point) any { return pointState(ctx, p, &state) })
}

func (r *pointResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state pointModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	described := plan.toClient(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	p, err := r.client.UpdatePoint(ctx, plan.ID.ValueString(), described)
	if err != nil {
		resp.Diagnostics.AddError("Update point failed", err.Error())
		return
	}
	if plan.Pinned.ValueBool() != p.Pinned {
		var next *client.Point
		if plan.Pinned.ValueBool() {
			next, err = r.client.PinPoint(ctx, plan.ID.ValueString(), nil)
		} else {
			next, err = r.client.UnpinPoint(ctx, plan.ID.ValueString())
		}
		if next != nil {
			p = next
		}
		if err != nil {
			// Metadata was updated, but the pin was not confirmed.
			resp.Diagnostics.Append(resp.State.Set(ctx, pointState(ctx, p, &state))...)
			resp.Diagnostics.AddError("Change point pin failed", err.Error())
			return
		}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, pointState(ctx, p, &plan))...)
}

func (r *pointResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state pointModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	trackedDelete(ctx, state.ID.ValueString(), r.client.RemovePoint, "Delete point failed", &resp.Diagnostics)
}

func (r *pointResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importByNameOrID(ctx, "point", req.ID, r.client.ListPoints,
		func(v *client.Point) string { return v.ID },
		func(v *client.Point) string { return v.Name }, resp)
}
