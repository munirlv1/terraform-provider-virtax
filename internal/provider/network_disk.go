package provider

import (
	"context"
	"fmt"
	"strings"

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

type networkResource struct{ baseResource }

type networkModel struct {
	ID    types.String `tfsdk:"id"`
	Range types.String `tfsdk:"range"`
	describedModel
}

func NewNetworkResource() resource.Resource { return &networkResource{} }

func (r *networkResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_network"
}

func (r *networkResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "A virtax network machines attach net devices to.",
		Attributes: mergeAttrs(describedAttrs(), map[string]schema.Attribute{
			"id": idAttr(),
			"range": schema.StringAttribute{
				Optional:   true,
				Computed:   true,
				Validators: []validator.String{ipv4CIDR{}},
				PlanModifiers: []planmodifier.String{
					// The cluster answers the range it picked when the
					// configuration omitted one; keeping it for unknown stops
					// the picked value from diffing on later plans.
					stringplanmodifier.UseStateForUnknown(),
					stringplanmodifier.RequiresReplace(),
				},
				Description: "IPv4 block (address/prefix, e.g. 10.30.0.0/24) net devices on this " +
					"network are addressed from. When not given the cluster picks addresses itself. " +
					"Fixed at creation.",
			},
		}),
	}
}

func (r *networkResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientOf(req.ProviderData, &resp.Diagnostics)
}

func networkState(ctx context.Context, n *client.Network, prior *networkModel) networkModel {
	m := networkModel{
		ID: types.StringValue(n.ID),
		describedModel: describedModel{
			Name:   types.StringValue(n.Name),
			Labels: labelsValue(ctx, n.Labels),
			Tags:   listValue(n.Tags),
		},
	}
	if prior != nil {
		m.describedModel = m.adoptEmpty(prior.describedModel)
	}
	if n.Range != "" {
		m.Range = types.StringValue(n.Range)
	} else if prior != nil && !prior.Range.IsNull() && !prior.Range.IsUnknown() {
		// Carry only a KNOWN prior range (an update or read-back of a
		// network the state already holds one for). Create arrives here too
		// when the configuration omitted the range and the cluster answers
		// none — 0.1.29 picks addresses net by net, so its create reply no
		// longer names a range — and the create plan's range is the
		// Computed attribute's unknown: copying that wrote an unknown into
		// state and failed the apply ("provider still indicated an unknown
		// value"). When neither the cluster nor a known prior names a
		// range, state says null.
		m.Range = prior.Range
	} else {
		m.Range = types.StringNull()
	}
	return m
}

func (r *networkResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan networkModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	described := plan.toClient(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	n, err := r.client.CreateNetwork(ctx, plan.Range.ValueString(), described)
	if err != nil {
		resp.Diagnostics.AddError("Create network failed", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, networkState(ctx, n, &plan))...)
}

func (r *networkResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state networkModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	read(ctx, state.ID.ValueString(), r.client.GetNetwork, "Read network failed",
		readState{&resp.Diagnostics, resp.State.RemoveResource, func(v any) diag.Diagnostics {
			return resp.State.Set(ctx, v.(networkModel))
		}}, func(n *client.Network) any { return networkState(ctx, n, &state) })
}

func (r *networkResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan networkModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	described := plan.toClient(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	n, err := r.client.UpdateNetwork(ctx, plan.ID.ValueString(), described)
	if err != nil {
		resp.Diagnostics.AddError("Update network failed", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, networkState(ctx, n, &plan))...)
}

func (r *networkResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state networkModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := strings.TrimSpace(state.ID.ValueString())
	if id == "" {
		// The same guard every trackedDelete caller holds: a removal keyed
		// by the empty id is answered not-found, which gone() would turn
		// into a successful delete that drops the state and silently
		// orphans the network (and every machine still attached to it).
		// Refuse instead, before any RPC.
		resp.Diagnostics.AddError("Delete network failed",
			"state names no id to remove; the network may still exist on the cluster. "+
				"Remove it by hand (vx network remove) or import it and delete it again.")
		return
	}
	if err := r.client.RemoveNetwork(ctx, id); err != nil && !gone(err) {
		resp.Diagnostics.AddError("Delete network failed", err.Error())
	}
}

func (r *networkResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importByNameOrID(ctx, "network", req.ID, r.client.ListNetworks,
		func(v *client.Network) string { return v.ID },
		func(v *client.Network) string { return v.Name }, resp)
}

type diskResource struct{ baseResource }

type diskModel struct {
	ID           types.String `tfsdk:"id"`
	SizeBytes    types.Int64  `tfsdk:"size_bytes"`
	Image        types.String `tfsdk:"image"`
	URL          types.String `tfsdk:"url"`
	CopyOf       types.String `tfsdk:"copy_of"`
	Ready        types.Bool   `tfsdk:"ready"`
	Architecture types.String `tfsdk:"architecture"`
	Pinned       types.Bool   `tfsdk:"pinned"`
	Lost         types.Bool   `tfsdk:"lost"`
	LostWorker   types.String `tfsdk:"lost_worker"`
	Doubtful     types.String `tfsdk:"doubtful"`
	describedModel
}

func NewDiskResource() resource.Resource { return &diskResource{} }

func (r *diskResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_disk"
}

func (r *diskResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "A virtax disk: empty, made from an OCI image, from a raw image URL, or a copy of " +
			"another disk. Creation waits until the disk is ready. Exactly one of size_bytes, image, " +
			"url or copy_of.",
		Attributes: mergeAttrs(describedAttrs(), map[string]schema.Attribute{
			"id": idAttr(),
			"size_bytes": schema.Int64Attribute{
				Optional:      true,
				Computed:      true,
				PlanModifiers: []planmodifier.Int64{keepStateUnlessConfigured{}},
				Validators:    []validator.Int64{intBetween{1, 1<<63 - 1}},
				Description: "Size in bytes of an empty disk. On an existing disk it can only grow " +
					"(Disk/Grow); shrinking is an error. Computed for image/url/copy disks.",
			},
			"image": schema.StringAttribute{
				Optional:      true,
				PlanModifiers: []planmodifier.String{adoptWhenEmpty{}},
				Description: "OCI image to make the disk from, e.g. docker.io/library/nginx:1.29. A value that is " +
					"not known at plan time (one that depends on a resource made in the same apply) plans the " +
					"replacement too, so the apply does not fail with an inconsistent plan.",
			},
			"url": schema.StringAttribute{
				Optional:      true,
				Sensitive:     true,
				Validators:    []validator.String{httpsURL{}},
				PlanModifiers: []planmodifier.String{adoptWhenEmpty{}},
				Description: "Public URL serving a raw disk image, held byte for byte. A value that is not known " +
					"at plan time plans the replacement too, as for image. Treated as sensitive: a URL may " +
					"carry credentials in its userinfo.",
			},
			"copy_of": schema.StringAttribute{
				Optional:      true,
				PlanModifiers: []planmodifier.String{adoptWhenEmpty{}},
				Description: "ID of a disk to copy (shares its layers, writes to its own). A value that is not " +
					"known at plan time plans the replacement too, as for image.",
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
			"architecture": schema.StringAttribute{
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"pinned": schema.BoolAttribute{
				Optional: true,
				Computed: true,
				PlanModifiers: []planmodifier.Bool{
					keepStateUnlessConfigured{},
					defaultWhenNew{boolValue: false},
				},
				Description: "Whether the cluster keeps the disk on workers, so any worker can start a " +
					"machine from it without fetching it first (Disk/Pin). A pinned disk is kept on " +
					"every worker of its architecture. Defaults to false.",
			},
			"lost": schema.BoolAttribute{
				Computed: true,
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
				Description: "True when the worker that had the disk's newest writes lost its local store " +
					"(virtax rules 12). The disk can only be removed while it is lost; every other use " +
					"is refused by the cluster. When its worker's store serves the disk again it is " +
					"found and used as before.",
			},
			"lost_worker": schema.StringAttribute{
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
				Description: "Name of the worker whose local store lost the disk's newest writes, null " +
					"when the disk is not lost.",
			},
			"doubtful": schema.StringAttribute{
				Computed: true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
				Description: "Why what the disk holds cannot be vouched for (virtax rules 5), null while it can. " +
					"From rules 13 a doubtful disk is put to no new use: making a machine with it, plugging it in " +
					"and capturing a machine that has it are refused by the cluster.",
			},
		}),
	}
}

func (r *diskResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientOf(req.ProviderData, &resp.Diagnostics)
}

func (r *diskResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	var state diskModel
	if !req.State.Raw.IsNull() {
		resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	}
	if resp.Diagnostics.HasError() || req.Plan.Raw.IsNull() || req.State.Raw.IsNull() {
		return
	}
	var plan diskModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	sourceConfigured := func(value types.String) bool {
		return !value.IsNull() && !value.IsUnknown() && value.ValueString() != ""
	}
	if emptyString(state.Image) && emptyString(state.URL) && emptyString(state.CopyOf) &&
		(sourceConfigured(plan.Image) || sourceConfigured(plan.URL) || sourceConfigured(plan.CopyOf)) {
		// An existing source-less disk cannot gain a source through the update
		// RPCs. Each source modifier has already handled its own null transition.
		resp.RequiresReplace = path.Paths{path.Root("image"), path.Root("url"), path.Root("copy_of")}
	}
}

func diskSourceCount(cfg diskModel) (int, bool) {
	if cfg.Image.IsUnknown() || cfg.URL.IsUnknown() || cfg.CopyOf.IsUnknown() || cfg.SizeBytes.IsUnknown() {
		return 0, false
	}
	set := 0
	for _, source := range []types.String{cfg.Image, cfg.URL, cfg.CopyOf} {
		if !source.IsNull() && source.ValueString() != "" {
			set++
		}
	}
	if !cfg.SizeBytes.IsNull() && cfg.SizeBytes.ValueInt64() > 0 {
		set++
	}
	return set, true
}

func invalidDiskSource(diags *diag.Diagnostics) {
	diags.AddError("Invalid disk source", "Set exactly one of size_bytes, image, url or copy_of.")
}

// ValidateConfig enforces the one source the API takes: exactly one of
// size_bytes, image, url or copy_of. Unknown values are checked again at apply.
func (r *diskResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var cfg diskModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	set, known := diskSourceCount(cfg)
	if !known {
		return
	}
	if set != 1 {
		invalidDiskSource(&resp.Diagnostics)
	}
}

func validateResolvedDiskSource(cfg diskModel, diags *diag.Diagnostics) {
	set, known := diskSourceCount(cfg)
	if !known {
		diags.AddError("Invalid disk source", "Disk source values must be known before create.")
		return
	}
	if set != 1 {
		invalidDiskSource(diags)
	}
}

func diskState(ctx context.Context, d *client.Disk, prior *diskModel) diskModel {
	m := diskModel{
		ID:           types.StringValue(d.ID),
		SizeBytes:    types.Int64Value(int64(d.SizeBytes)),
		Ready:        types.BoolValue(d.Ready),
		Architecture: types.StringValue(d.Architecture),
		Pinned:       types.BoolValue(d.Pinned),
		Lost:         types.BoolValue(d.Lost != ""),
		LostWorker:   optionalString(d.Lost),
		Doubtful:     optionalString(d.Doubtful),
		describedModel: describedModel{
			Name:   types.StringValue(d.Name),
			Labels: labelsValue(ctx, d.Labels),
			Tags:   listValue(d.Tags),
		},
	}
	if prior != nil {
		m.describedModel = m.adoptEmpty(prior.describedModel)
	}
	if prior != nil {
		m.Image, m.URL, m.CopyOf = prior.Image, prior.URL, prior.CopyOf
	} else {
		m.Image, m.URL, m.CopyOf = types.StringNull(), types.StringNull(), types.StringNull()
	}
	return m
}

func (r *diskResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan, cfg diskModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// Source selection comes from configuration: size_bytes is computed and
	// may legitimately be unknown in an image/url/copy plan.
	validateResolvedDiskSource(cfg, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	src := client.DiskSource{
		Image:  plan.Image.ValueString(),
		URL:    plan.URL.ValueString(),
		CopyOf: plan.CopyOf.ValueString(),
	}
	if !plan.SizeBytes.IsNull() && !plan.SizeBytes.IsUnknown() {
		src.SizeBytes = uint64(plan.SizeBytes.ValueInt64())
	} else if cfg.SizeBytes.IsUnknown() {
		// An unresolved size must never create an empty disk of size 0.
		resp.Diagnostics.AddAttributeError(path.Root("size_bytes"), "Unresolved create value",
			"size_bytes must be known before the create RPC; no disk RPC was sent.")
		return
	}
	if unknownBool(plan.Pinned) {
		resp.Diagnostics.AddAttributeError(path.Root("pinned"), "Unresolved create value",
			"pinned must be known before the create RPC; no disk RPC was sent.")
		return
	}
	described := plan.toClient(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	d, err := r.client.CreateDisk(ctx, src, described)
	if d != nil && err == nil && plan.Pinned.ValueBool() {
		pinned, perr := r.client.PinDisk(ctx, d.ID, nil)
		if pinned != nil {
			d = pinned
		}
		err = perr
	}
	if d != nil {
		// Keep the disk in state even when it failed to become ready,
		// so destroy can clean it up instead of leaking it.
		resp.Diagnostics.Append(resp.State.Set(ctx, diskState(ctx, d, &plan))...)
	}
	if err != nil {
		resp.Diagnostics.AddError("Create disk failed", err.Error())
	}
}

func (r *diskResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state diskModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	read(ctx, state.ID.ValueString(), r.client.GetDisk, "Read disk failed",
		readState{&resp.Diagnostics, resp.State.RemoveResource, func(v any) diag.Diagnostics {
			return resp.State.Set(ctx, v.(diskModel))
		}}, func(d *client.Disk) any { return diskState(ctx, d, &state) })
}

func sameImmutableSource(state, plan types.String) bool {
	if state.IsUnknown() || plan.IsUnknown() {
		return false
	}
	if state.IsNull() || state.ValueString() == "" {
		return plan.IsNull() || plan.ValueString() == ""
	}
	return !plan.IsNull() && plan.ValueString() == state.ValueString()
}

// validateImmutableMachineSource refuses a change between two known origins
// before any RPC. An origin the state does not hold is adopted from the
// configuration instead (adoptOriginWhenEmpty): the cluster clears a fork's
// origin once it has run, so import records point_id null while the origin it
// names is the machine's real one, and the update RPC carries no source field.
func validateImmutableMachineSource(state, plan machineModel, diags *diag.Diagnostics) {
	if !sameImmutableSource(state.PointID, plan.PointID) &&
		!state.PointID.IsNull() && !state.PointID.IsUnknown() && state.PointID.ValueString() != "" {
		diags.AddAttributeError(path.Root("point_id"), "Immutable machine source changed",
			"point_id cannot change on an existing machine; replace the machine instead. No machine RPC was sent.")
	}
}

func validateImmutableDiskSources(state, plan diskModel, diags *diag.Diagnostics) {
	for _, source := range []struct {
		name        string
		state, plan types.String
	}{{"image", state.Image, plan.Image}, {"url", state.URL, plan.URL}, {"copy_of", state.CopyOf, plan.CopyOf}} {
		if !sameImmutableSource(source.state, source.plan) {
			diags.AddAttributeError(path.Root(source.name), "Immutable disk source changed",
				source.name+" cannot change on an existing disk; replace the disk instead. No disk RPC was sent.")
		}
	}
}

func (r *diskResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state diskModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	validateImmutableDiskSources(state, plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	// Reject a shrink before any RPC: metadata must not change on an
	// update that is going to fail anyway. The fresh size decides, not the
	// possibly stale prior state: the disk may have grown out of band since
	// the last refresh, and the cluster — not the state file — refuses.
	fresh, gerr := r.client.GetDisk(ctx, plan.ID.ValueString())
	if gerr != nil {
		resp.Diagnostics.AddError("Update disk failed", gerr.Error())
		return
	}
	if plan.SizeBytes.ValueInt64() < int64(fresh.SizeBytes) {
		resp.Diagnostics.AddError("Disk cannot shrink",
			"size_bytes is smaller than the disk (which now holds "+fmt.Sprintf("%d", fresh.SizeBytes)+
				" bytes out of band); virtax disks only grow.")
		return
	}
	// The config carries what the user wrote: size_bytes beside a source is
	// the size to grow to (only a configured size grows — plan-inherited
	// sizes would grow on every unrelated update), and its described fields
	// go on top of what the cluster holds, so an out-of-band rename or label
	// edit is not reverted (see host Update).
	var cfg diskModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	growTo := int64(0)
	if !cfg.SizeBytes.IsNull() && !cfg.SizeBytes.IsUnknown() && cfg.SizeBytes.ValueInt64() > 0 {
		growTo = cfg.SizeBytes.ValueInt64()
	}
	merged := applyDescribed(&client.Described{
		Name:   &fresh.Name,
		Labels: fresh.Labels,
		Tags:   fresh.Tags,
	}, cfg.toClient(ctx, &resp.Diagnostics))
	if resp.Diagnostics.HasError() {
		return
	}
	d, err := r.client.UpdateDisk(ctx, plan.ID.ValueString(), *merged)
	if err != nil {
		resp.Diagnostics.AddError("Update disk failed", err.Error())
		return
	}
	if growTo > int64(d.SizeBytes) {
		next, growErr := r.client.GrowDisk(ctx, plan.ID.ValueString(), uint64(growTo))
		if next != nil {
			d = next
		}
		if growErr != nil {
			// Metadata was updated, but the new size was not confirmed.
			resp.Diagnostics.Append(resp.State.Set(ctx, diskState(ctx, d, &state))...)
			resp.Diagnostics.AddError("Grow disk failed", growErr.Error())
			return
		}
	}
	if plan.Pinned.ValueBool() != d.Pinned {
		var next *client.Disk
		if plan.Pinned.ValueBool() {
			next, err = r.client.PinDisk(ctx, plan.ID.ValueString(), nil)
		} else {
			next, err = r.client.UnpinDisk(ctx, plan.ID.ValueString())
		}
		if next != nil {
			d = next
		}
		if err != nil {
			// Keep every confirmed change; prior state supplies only fields the
			// remote object cannot confirm, rather than desired plan values.
			resp.Diagnostics.Append(resp.State.Set(ctx, diskState(ctx, d, &state))...)
			resp.Diagnostics.AddError("Change disk pin failed", err.Error())
			return
		}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, diskState(ctx, d, &plan))...)
}

func (r *diskResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state diskModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	trackedDelete(ctx, state.ID.ValueString(), r.client.RemoveDisk, "Delete disk failed", &resp.Diagnostics)
}

func (r *diskResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importByNameOrID(ctx, "disk", req.ID, r.client.ListDisks,
		func(v *client.Disk) string { return v.ID },
		func(v *client.Disk) string { return v.Name }, resp)
}
