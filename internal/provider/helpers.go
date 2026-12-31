package provider

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"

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

// describedAttrs are the name/labels/tags every virtax resource carries
// (the API's Described message, updatable in place on all of them).
func describedAttrs() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"name": schema.StringAttribute{
			Optional: true,
			Computed: true,
			PlanModifiers: []planmodifier.String{
				stringplanmodifier.UseStateForUnknown(),
			},
			Description: "Name of the resource. The cluster assigns one when not given.",
		},
		"labels": schema.MapAttribute{
			Optional:    true,
			Computed:    true,
			ElementType: types.StringType,
			Validators:  []validator.Map{nonNullStringElements{}},
			PlanModifiers: []planmodifier.Map{
				mapplanmodifier.UseStateForUnknown(),
			},
			Description: "Labels as key/value pairs. With none configured, the cluster's are kept " +
				"(a machine, point or fork can inherit them), so this is computed when omitted.",
		},
		"tags": schema.ListAttribute{
			Optional:    true,
			Computed:    true,
			ElementType: types.StringType,
			Validators:  []validator.List{nonNullStringElements{}},
			PlanModifiers: []planmodifier.List{
				listplanmodifier.UseStateForUnknown(),
			},
			Description: "Tags. Computed when omitted, so inherited tags are kept.",
		},
	}
}

func idAttr() schema.Attribute {
	return schema.StringAttribute{
		Computed: true,
		PlanModifiers: []planmodifier.String{
			stringplanmodifier.UseStateForUnknown(),
		},
	}
}

func emptyString(v types.String) bool {
	return v.IsNull() || v.IsUnknown() || v.ValueString() == ""
}

// unknownString, unknownInt64 and unknownBool report a value Terraform has
// not resolved at apply time. Sending one as its zero value would
// misrepresent the configuration — an unknown users list would authorize a
// key for any user, an unknown port would point the host at port 0 — so
// every apply-side conversion refuses them instead.
func unknownString(v types.String) bool { return v.IsUnknown() }

func unknownInt64(v types.Int64) bool { return v.IsUnknown() }

func unknownList(v types.List) bool { return v.IsUnknown() }

func unknownBool(v types.Bool) bool { return v.IsUnknown() }

func optionalString(v string) types.String {
	if v == "" {
		return types.StringNull()
	}
	return types.StringValue(v)
}

// optionalInt64 reads 0 as null, for API counts that mean "not there"
// (a detached host's port) rather than a real zero.
func optionalInt64(v uint32) types.Int64 {
	if v == 0 {
		return types.Int64Null()
	}
	return types.Int64Value(int64(v))
}

// adoptWhenEmpty preserves immutable-source values on reads and requires
// replacement when an existing object gains or changes one. Import refresh has
// non-null prior state too, so configuration cannot be adopted there without
// risking an update for which no source-changing RPC exists.
type adoptWhenEmpty struct{}

func (adoptWhenEmpty) Description(context.Context) string {
	return "Keep an immutable source on reads and require replacement when an existing object gains or changes one."
}

func (adoptWhenEmpty) MarkdownDescription(ctx context.Context) string {
	return adoptWhenEmpty{}.Description(ctx)
}

func (adoptWhenEmpty) PlanModifyString(_ context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	newResource := req.State.Raw.IsNull()
	stateAbsent := req.StateValue.IsNull() || !req.StateValue.IsUnknown() && req.StateValue.ValueString() == ""
	configAbsent := req.ConfigValue.IsNull() || !req.ConfigValue.IsUnknown() && req.ConfigValue.ValueString() == ""
	if stateAbsent && !configAbsent && !req.ConfigValue.IsUnknown() {
		if !newResource {
			resp.RequiresReplace = true
			return
		}
		resp.PlanValue = req.ConfigValue
		resp.RequiresReplace = false
		return
	}
	if req.PlanValue.IsUnknown() {
		// An unknown source on an existing object may resolve differently from
		// state, so plan replacement now rather than fail with an inconsistent
		// final plan at apply. A new object has no prior source to disagree with.
		if !newResource {
			resp.RequiresReplace = true
		}
		return
	}
	// Null and "" both mean no immutable source. Keep the configured
	// representation in state without replacing an otherwise unchanged object.
	if stateAbsent && (req.PlanValue.IsNull() || !req.PlanValue.IsUnknown() && req.PlanValue.ValueString() == "") {
		resp.PlanValue = req.ConfigValue
		return
	}
	if !stateAbsent && !req.PlanValue.Equal(req.StateValue) {
		resp.RequiresReplace = true
	}
}

// adoptOriginWhenEmpty is the machine point_id's adoptWhenEmpty: an origin the
// state does not hold is adopted from the configuration in place, on a new
// machine and after an import. The cluster clears a fork's origin once the
// fork has run, so importing one leaves point_id null, and the origin it
// names is the machine's real one. The update RPC carries no source field, so
// adoption misrepresents nothing; a replacement would keep the fork's copied
// boot disk (its own resource), which a fork of the point can no longer start
// once written. A change between two known origins still replaces, as does
// any disk source (image, url, copy_of), which adoptWhenEmpty guards.
type adoptOriginWhenEmpty struct{}

func (adoptOriginWhenEmpty) Description(context.Context) string {
	return "Adopt a configured fork origin when the state holds none; require replacement when a known origin changes."
}

func (a adoptOriginWhenEmpty) MarkdownDescription(ctx context.Context) string {
	return a.Description(ctx)
}

func (adoptOriginWhenEmpty) PlanModifyString(_ context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	stateAbsent := req.StateValue.IsNull() || !req.StateValue.IsUnknown() && req.StateValue.ValueString() == ""
	configAbsent := req.ConfigValue.IsNull() || !req.ConfigValue.IsUnknown() && req.ConfigValue.ValueString() == ""
	if stateAbsent && !configAbsent {
		// Adopt the configured origin in place. A configured unknown stays
		// unknown here and is adopted at apply, once it resolves: there is no
		// prior origin to disagree with, so the plan cannot become
		// inconsistent.
		resp.PlanValue = req.ConfigValue
		resp.RequiresReplace = false
		return
	}
	if req.PlanValue.IsUnknown() {
		// An unknown expression over a known origin may resolve to another
		// one: plan the replacement now rather than fail at apply.
		if !req.State.Raw.IsNull() && !stateAbsent {
			resp.RequiresReplace = true
		}
		return
	}
	// Null and "" both mean no origin. Keep the configured representation in
	// state without replacing an otherwise unchanged machine.
	if stateAbsent && (req.PlanValue.IsNull() || !req.PlanValue.IsUnknown() && req.PlanValue.ValueString() == "") {
		resp.PlanValue = req.ConfigValue
		return
	}
	if !stateAbsent && !req.PlanValue.Equal(req.StateValue) {
		resp.RequiresReplace = true
	}
}

// keepStateUnlessConfigured keeps a computed value in state when the
// configuration leaves it unset, so imports and reads of computed attributes
// do not produce a perpetual diff. A configured value passes through so the
// resource's update handler can grow/resize it. On a replacement the prior
// object's value must NOT carry over: the create request would pin the old
// kind/size/ceiling/pin instead of inheriting or defaulting, so the raw null
// state (a create, whatever the prior object was) leaves the plan alone.
// An attribute the cluster has no value for (a detached host's port) imports
// as null into a non-null raw state: keeping that null is what makes the
// post-import plan converge.
type keepStateUnlessConfigured struct{}

func (keepStateUnlessConfigured) Description(context.Context) string {
	return "Keep the prior state value unless the configuration sets one; never on a replacement."
}

// defaultWhenNew gives an optional+computed attribute its default only when
// the resource is being created: on a brand-new resource and on a
// replacement, whose create request runs with a null raw state. A static
// default also applies on update, where a value the cluster chose (a fork's
// size or kind, an imported pinned or running flag) must survive. An import
// refresh plans against a raw state that only holds the id: giving the
// default there would contradict the read-back that fills the attribute
// from the cluster, and a detached host's null port would plan an update
// to 80.
type defaultWhenNew struct {
	stringValue string
	int64Value  int64
	boolValue   bool
}

func (d defaultWhenNew) Description(context.Context) string {
	return "Give the default when the resource is created; keep the prior or read value otherwise."
}

func (d defaultWhenNew) MarkdownDescription(ctx context.Context) string {
	return d.Description(ctx)
}

func (d defaultWhenNew) PlanModifyString(_ context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	if req.ConfigValue.IsNull() && req.StateValue.IsNull() && req.State.Raw.IsNull() {
		resp.PlanValue = types.StringValue(d.stringValue)
	}
}

func (d defaultWhenNew) PlanModifyInt64(_ context.Context, req planmodifier.Int64Request, resp *planmodifier.Int64Response) {
	if req.ConfigValue.IsNull() && req.StateValue.IsNull() && req.State.Raw.IsNull() {
		resp.PlanValue = types.Int64Value(d.int64Value)
	}
}

func (d defaultWhenNew) PlanModifyBool(_ context.Context, req planmodifier.BoolRequest, resp *planmodifier.BoolResponse) {
	if req.ConfigValue.IsNull() && req.StateValue.IsNull() && req.State.Raw.IsNull() {
		resp.PlanValue = types.BoolValue(d.boolValue)
	}
}

func (keepStateUnlessConfigured) MarkdownDescription(ctx context.Context) string {
	return keepStateUnlessConfigured{}.Description(ctx)
}

func (keepStateUnlessConfigured) PlanModifyInt64(_ context.Context, req planmodifier.Int64Request, resp *planmodifier.Int64Response) {
	if !req.ConfigValue.IsNull() {
		return
	}
	if !req.StateValue.IsNull() && !req.State.Raw.IsNull() {
		resp.PlanValue = req.StateValue
		return
	}
	// Unknown planned over null state on an existing object: the cluster has
	// no value for this attribute (a detached host's port is null). Keeping
	// the null is what makes the plan converge instead of re-asking.
	if req.PlanValue.IsUnknown() && !req.State.Raw.IsNull() {
		resp.PlanValue = req.StateValue
	}
}

func (keepStateUnlessConfigured) PlanModifyBool(_ context.Context, req planmodifier.BoolRequest, resp *planmodifier.BoolResponse) {
	if !req.ConfigValue.IsNull() {
		return
	}
	if !req.StateValue.IsNull() && !req.State.Raw.IsNull() {
		resp.PlanValue = req.StateValue
		return
	}
	if req.PlanValue.IsUnknown() && !req.State.Raw.IsNull() {
		resp.PlanValue = req.StateValue
	}
}

func (keepStateUnlessConfigured) PlanModifyString(_ context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	if !req.ConfigValue.IsNull() {
		return
	}
	if !req.StateValue.IsNull() && !req.State.Raw.IsNull() {
		resp.PlanValue = req.StateValue
		return
	}
	if req.PlanValue.IsUnknown() && !req.State.Raw.IsNull() {
		resp.PlanValue = req.StateValue
	}
}

func mergeAttrs(base map[string]schema.Attribute, extra map[string]schema.Attribute) map[string]schema.Attribute {
	for k, v := range extra {
		base[k] = v
	}
	return base
}

type describedModel struct {
	Name   types.String `tfsdk:"name"`
	Labels types.Map    `tfsdk:"labels"`
	Tags   types.List   `tfsdk:"tags"`
}

// adoptEmpty keeps an explicitly empty labels or tags from the prior value
// when the API reports none: the cluster cannot tell a cleared collection
// from one that was never set, and state has to match a configuration that
// clears it. Only an explicitly empty prior is adopted, so a collection
// cleared out of band still reads as absent and shows as drift.
func (d describedModel) adoptEmpty(prior describedModel) describedModel {
	if d.Labels.IsNull() && explicitlyEmptyMap(prior.Labels) {
		d.Labels = prior.Labels
	}
	if d.Tags.IsNull() && explicitlyEmptyList(prior.Tags) {
		d.Tags = prior.Tags
	}
	return d
}

// explicitlyEmptyList reports whether a list is a configured empty list, as
// opposed to null (not configured) or a list with elements.
func explicitlyEmptyList(list types.List) bool {
	return !list.IsNull() && !list.IsUnknown() && len(list.Elements()) == 0
}

func explicitlyEmptyMap(m types.Map) bool {
	return !m.IsNull() && !m.IsUnknown() && len(m.Elements()) == 0
}

// adoptEmptyList keeps an explicitly empty list from the prior state when the
// API reports none, so a configured empty collection is not read back as null.
func adoptEmptyList(value, prior types.List) types.List {
	if value.IsNull() && explicitlyEmptyList(prior) {
		return prior
	}
	return value
}

// adoptEmptyMap is adoptEmptyList for maps.
func adoptEmptyMap(value, prior types.Map) types.Map {
	if value.IsNull() && explicitlyEmptyMap(prior) {
		return prior
	}
	return value
}

// adoptEmptyString keeps an explicitly empty string ("") from the prior state
// when the API reports none, so a configured empty value is not read back as
// null. A non-empty prior is left alone: an empty API value then means the
// value was cleared out of band and must show as drift.
func adoptEmptyString(value types.String, prior types.String) types.String {
	if value.IsNull() && !prior.IsNull() && !prior.IsUnknown() && prior.ValueString() == "" {
		return prior
	}
	return value
}

// requiresReplaceUnlessEmpty is RequiresReplace for a collection the API
// cannot tell empty from omitted. An import holds no value for it, so an
// explicitly empty configuration only needs the update that writes the empty
// value to state; replacing the machine for it would destroy it for nothing.
// Removing an explicit empty converges the same way, since empty and omitted
// mean the same to the API: the update that drops it from state is not a
// replacement.
//
// An omitted value whose plan became unknown is restored from prior state,
// including typed null. Any other unknown on an existing machine is a
// replacement: it may resolve differently, and an update would fail at apply
// with "inconsistent final plan" when it does.
type requiresReplaceUnlessEmpty struct{}

func (requiresReplaceUnlessEmpty) Description(context.Context) string {
	return "Require replacement when the collection changes, except an explicitly empty one."
}

func (r requiresReplaceUnlessEmpty) MarkdownDescription(ctx context.Context) string {
	return r.Description(ctx)
}

func (requiresReplaceUnlessEmpty) PlanModifyList(_ context.Context, req planmodifier.ListRequest, resp *planmodifier.ListResponse) {
	if req.PlanValue.IsUnknown() {
		if !req.State.Raw.IsNull() {
			if req.ConfigValue.IsNull() {
				resp.PlanValue = req.StateValue
				return
			}
			resp.RequiresReplace = true
		}
		return
	}
	if req.StateValue.IsNull() && explicitlyEmptyList(req.ConfigValue) {
		return
	}
	if explicitlyEmptyList(req.StateValue) && req.ConfigValue.IsNull() && req.PlanValue.IsNull() {
		return
	}
	if !req.PlanValue.Equal(req.StateValue) {
		resp.RequiresReplace = true
	}
}

func (requiresReplaceUnlessEmpty) PlanModifyMap(_ context.Context, req planmodifier.MapRequest, resp *planmodifier.MapResponse) {
	if req.PlanValue.IsUnknown() {
		if !req.State.Raw.IsNull() {
			if req.ConfigValue.IsNull() {
				resp.PlanValue = req.StateValue
				return
			}
			resp.RequiresReplace = true
		}
		return
	}
	if req.StateValue.IsNull() && explicitlyEmptyMap(req.ConfigValue) {
		return
	}
	if explicitlyEmptyMap(req.StateValue) && req.ConfigValue.IsNull() && req.PlanValue.IsNull() {
		return
	}
	if !req.PlanValue.Equal(req.StateValue) {
		resp.RequiresReplace = true
	}
}

// requiresReplaceUnlessEmptyString is requiresReplaceUnlessEmpty for a string
// the API reports as absent when it is configured empty. An import holds null
// where the configuration says "", so that difference is the in-place update
// that writes the empty value to state; removing an explicit empty is the
// update that drops it again. Any other change still replaces.
type requiresReplaceUnlessEmptyString struct{}

func (requiresReplaceUnlessEmptyString) Description(context.Context) string {
	return "Require replacement when the value changes, except an explicitly empty one."
}

func (r requiresReplaceUnlessEmptyString) MarkdownDescription(ctx context.Context) string {
	return r.Description(ctx)
}

func (requiresReplaceUnlessEmptyString) PlanModifyString(_ context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	if req.PlanValue.IsUnknown() {
		if !req.State.Raw.IsNull() {
			if req.ConfigValue.IsNull() {
				resp.PlanValue = req.StateValue
				return
			}
			resp.RequiresReplace = true
		}
		return
	}
	if req.StateValue.IsNull() && explicitlyEmptyString(req.ConfigValue) {
		return
	}
	if explicitlyEmptyString(req.StateValue) && req.ConfigValue.IsNull() && req.PlanValue.IsNull() {
		return
	}
	if !req.PlanValue.Equal(req.StateValue) {
		resp.RequiresReplace = true
	}
}

// explicitlyEmptyString reports whether a string is a configured empty
// string, as opposed to null (not configured) or a value.
func explicitlyEmptyString(s types.String) bool {
	return !s.IsNull() && !s.IsUnknown() && s.ValueString() == ""
}

// requiresReplaceUnlessEmptyOrEmptyUser is requiresReplaceUnlessEmpty for the
// secret files. The cluster reports no user for one configured empty, so an
// import holds null where the configuration says "": that difference is the
// in-place update that writes the empty user to state, not a replacement.
type requiresReplaceUnlessEmptyOrEmptyUser struct{ requiresReplaceUnlessEmpty }

func (requiresReplaceUnlessEmptyOrEmptyUser) Description(context.Context) string {
	return "Require replacement when the files change, except an empty user on import or removal."
}

func (r requiresReplaceUnlessEmptyOrEmptyUser) MarkdownDescription(ctx context.Context) string {
	return r.Description(ctx)
}

func (requiresReplaceUnlessEmptyOrEmptyUser) PlanModifyList(_ context.Context, req planmodifier.ListRequest, resp *planmodifier.ListResponse) {
	if req.PlanValue.IsUnknown() {
		if !req.State.Raw.IsNull() {
			if req.ConfigValue.IsNull() {
				resp.PlanValue = req.StateValue
				return
			}
			resp.RequiresReplace = true
		}
		return
	}
	if req.StateValue.IsNull() && explicitlyEmptyList(req.ConfigValue) {
		return
	}
	if explicitlyEmptyList(req.StateValue) && req.ConfigValue.IsNull() && req.PlanValue.IsNull() {
		return
	}
	if secretFilesDifferOnlyByEmptyUser(req.PlanValue, req.StateValue) {
		return
	}
	if !req.PlanValue.Equal(req.StateValue) {
		resp.RequiresReplace = true
	}
}

// secretFilesDifferOnlyByEmptyUser reports whether two lists of secret files
// differ only where one side has user = "" and the other reports no user. The
// API cannot tell the two apart, so those are the same file.
func secretFilesDifferOnlyByEmptyUser(plan, state types.List) bool {
	if plan.IsNull() || plan.IsUnknown() || state.IsNull() || state.IsUnknown() {
		return false
	}
	planned, held := plan.Elements(), state.Elements()
	if len(planned) != len(held) {
		return false
	}
	for i := range planned {
		p, okP := planned[i].(types.Object)
		s, okS := held[i].(types.Object)
		if !okP || !okS || p.IsNull() || s.IsNull() || p.IsUnknown() || s.IsUnknown() {
			return false
		}
		pAttrs, sAttrs := p.Attributes(), s.Attributes()
		for name, pVal := range pAttrs {
			sVal := sAttrs[name]
			// Unknown attributes compare equal to other unknowns of the same
			// type, but cannot be shown to differ only by an empty user.
			if pVal.IsUnknown() || sVal.IsUnknown() {
				return false
			}
			if pVal.Equal(sVal) {
				continue
			}
			pStr, pOK := pVal.(types.String)
			sStr, sOK := sVal.(types.String)
			switch name {
			case "user":
				// user = "" and no user are the cluster's same no-user.
				if pOK && sOK && emptyUserValue(pStr) && emptyUserValue(sStr) {
					continue
				}
			case "mode":
				// An omitted mode sends the provider's 0400 default; a cluster
				// that reports the sent mode back must not read as a change.
				// A cluster that predates the provider's default reports the
				// old cluster default 0644 for the file the provider sent
				// without a mode: that pairing is the old default's shape,
				// not a configured mode, and must not replace the machine —
				// the next in-place update re-sends 0400. An explicitly
				// configured 0644 never pairs with a null mode on the other
				// side unless it IS this shape, because a configured mode is
				// kept verbatim in state by the read-back.
				if pOK && sOK && (pStr.IsNull() || sStr.IsNull()) &&
					(!pStr.IsNull() && (pStr.ValueString() == secretFileDefaultMode || pStr.ValueString() == secretFileLegacyMode) ||
						!sStr.IsNull() && (sStr.ValueString() == secretFileDefaultMode || sStr.ValueString() == secretFileLegacyMode)) {
					continue
				}
			}
			return false
		}
	}
	return true
}

// secretFileDefaultMode is the mode the provider sends for a secret file
// whose configuration omits one: 0400, owner read-only. The cluster's own
// default (0644) lets every user on the machine read the secret, so the
// provider names the mode explicitly instead. A cluster that reports this
// mode back is kept equal to an omitted mode and plans no replacement.
const secretFileDefaultMode = "0400"

// secretFileLegacyMode is the cluster default the provider's 0400 default
// replaced: a machine whose secret files were applied by an older provider
// version reports it for files the configuration omits a mode for. That
// pairing is the old default's shape, kept equal to an omitted mode so an
// upgrade does not replace the machine (the next in-place update re-sends
// 0400).
const secretFileLegacyMode = "0644"

// emptyUserValue reports whether a secret file's user is no user at all:
// absent, or configured empty. An unknown value is not one.
func emptyUserValue(s types.String) bool {
	return s.IsNull() || (!s.IsUnknown() && s.ValueString() == "")
}

func (m describedModel) toClient(ctx context.Context, diags *diag.Diagnostics) client.Described {
	d := client.Described{Name: namePtr(m.Name)}
	if !m.Labels.IsNull() && !m.Labels.IsUnknown() {
		labels := map[string]string{}
		diags.Append(m.Labels.ElementsAs(ctx, &labels, false)...)
		d.Labels = labels
	}
	if !m.Tags.IsNull() && !m.Tags.IsUnknown() {
		tags := []string{}
		diags.Append(m.Tags.ElementsAs(ctx, &tags, false)...)
		d.Tags = tags
	}
	return d
}

// namePtr keeps an explicitly empty name ("") apart from one not configured,
// so the server can be told to clear it.
func namePtr(v types.String) *string {
	if v.IsNull() || v.IsUnknown() {
		return nil
	}
	name := v.ValueString()
	return &name
}

// applyDescribed merges the plan's described fields onto a fresh remote
// object: the plan's name (when configured) and its label/tag map win, the
// cluster's current values fill everything the plan left unset. An update
// built only from the plan would resend labels someone removed out of band
// and revert a rename made after the plan; merged, the update carries what
// the object actually holds plus what the configuration changed.
func applyDescribed(fresh *client.Described, from client.Described) *client.Described {
	if from.Name != nil {
		fresh.Name = from.Name
	}
	if from.Labels != nil {
		fresh.Labels = from.Labels
	} else if fresh.Labels == nil {
		fresh.Labels = map[string]string{}
	}
	if from.Tags != nil {
		fresh.Tags = from.Tags
	} else if fresh.Tags == nil {
		fresh.Tags = []string{}
	}
	return fresh
}

func labelsValue(ctx context.Context, labels map[string]string) types.Map {
	if len(labels) == 0 {
		return types.MapNull(types.StringType)
	}
	v, _ := types.MapValueFrom(ctx, types.StringType, labels)
	return v
}

func listValue(values []string) types.List {
	if len(values) == 0 {
		return types.ListNull(types.StringType)
	}
	v, _ := types.ListValueFrom(context.Background(), types.StringType, values)
	return v
}

func listStrings(ctx context.Context, list types.List, diags *diag.Diagnostics) []string {
	if list.IsNull() {
		return nil
	}
	if list.IsUnknown() {
		// An unknown list must never read as empty: for ssh_key users an
		// empty list means "any user", a meaning the configuration did not
		// ask for.
		diags.AddAttributeError(path.Empty(), "Unresolved list value",
			"The list must be known before this RPC; it was not sent.")
		return nil
	}
	var out []string
	diags.Append(list.ElementsAs(ctx, &out, false)...)
	return out
}

// baseResource holds the configured client for every resource.
type baseResource struct {
	client client.Client
}

// clientOf takes the provider's configured client out of the per-resource
// provider data, shared by resources and data sources.
func clientOf(data any, diags *diag.Diagnostics) client.Client {
	if data == nil {
		return nil
	}
	c, ok := data.(client.Client)
	if !ok {
		diags.AddError("Unexpected provider data",
			fmt.Sprintf("Expected client.Client, got %T.", data))
		return nil
	}
	return c
}

// idPrefixes are the prefixes the cluster puts on each object kind's IDs
// (vx: net_, dsk_, mch_, pnt_, hst_, prt_). Only the resource's own complete
// ID shape selects direct ID lookup; everything else is an exact object name.
var idPrefixes = map[string]string{
	"network":             "net_",
	"disk":                "dsk_",
	"machine":             "mch_",
	"point":               "pnt_",
	"public port":         "prt_",
	"registry credential": "rgc_",
}

// importTarget says whether to read an import argument as an id or a name.
type importTarget int

const (
	importAsID importTarget = iota
	importAsName
)

// Virtax ids are "<prefix>_<20 lowercase hex>". Only this kind's full id
// shape is an id; anything else is a descriptive name, including one that
// resembles another kind's id or has a short hexadecimal suffix.
func importTargetOf(kind, s string) importTarget {
	prefix := idPrefixes[kind]
	suffix := strings.TrimPrefix(s, prefix)
	if suffix != s && len(suffix) == 20 && isHexString(suffix) {
		return importAsID
	}
	return importAsName
}

func isHexString(s string) bool {
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// originOf reports the fork origin an API machine value carries. The cluster
// also sets machine.from to "<machine-id>.<snapshot>" while a machine is
// hibernated — provenance of its memory snapshot, not a fork origin — so only
// a value shaped like a point ID (pnt_<20 lowercase hex>) counts. A fork that
// has run reports no origin at all, which reads the same as an unrelated one.
func originOf(m *client.Machine) string {
	if m == nil || importTargetOf("point", m.FromPoint) != importAsID {
		return ""
	}
	return m.FromPoint
}

// importByNameOrID implements import by ID or, when the ID does not look like
// one for this kind, by name: it lists the kind filtered by that name and
// adopts the one object it finds. It fails, naming the candidates, when more
// than one object shares the name, so the import stays unambiguous.
func importByNameOrID[T any](ctx context.Context, kind, idOrName string,
	list func(context.Context, *client.Matching) ([]T, error),
	idOf, nameOf func(T) string,
	resp *resource.ImportStateResponse) {
	id := idOrName
	switch importTargetOf(kind, idOrName) {
	case importAsName:
		items, err := list(ctx, &client.Matching{Name: idOrName})
		if err != nil {
			resp.Diagnostics.AddError("Import "+kind+" failed",
				fmt.Sprintf("Looking up %s named %q: %s.", kind, idOrName, err))
			return
		}
		var matches []T
		for _, it := range items {
			if nameOf(it) == idOrName {
				matches = append(matches, it)
			}
		}
		switch len(matches) {
		case 0:
			resp.Diagnostics.AddError("Import "+kind+" failed",
				fmt.Sprintf("No %s is named %q.", kind, idOrName))
			return
		case 1:
			id = idOf(matches[0])
		default:
			ids := make([]string, 0, len(matches))
			for _, m := range matches {
				ids = append(ids, idOf(m))
			}
			resp.Diagnostics.AddError("Import "+kind+" is ambiguous",
				fmt.Sprintf("%d %ss are named %q (%s); import by id instead.",
					len(matches), kind, idOrName, strings.Join(ids, ", ")))
			return
		}
	}
	resource.ImportStatePassthroughID(ctx, path.Root("id"), resource.ImportStateRequest{ID: id}, resp)
}

// gone reports whether err means the resource is gone: the
// caller then removes it from state so Terraform plans a recreate.
func gone(err error) bool {
	return errors.Is(err, client.ErrNotFound)
} // readState is what every resource Read fills in: the framework's two
// diagnostics handles and the type-aware state store.
type readState struct {
	diags  *diag.Diagnostics
	remove func(context.Context)
	set    func(any) diag.Diagnostics
}

// read is one resource Read: fetch by id, drop the resource from state when it
// is gone, else report "readFailed" or pass what the mapper builds to set.
func read[T any](ctx context.Context, id string, get func(context.Context, string) (T, error),
	readFailed string, st readState, mapState func(T) any) {
	obj, err := get(ctx, id)
	if gone(err) {
		st.remove(ctx)
		return
	}
	if err != nil {
		st.diags.AddError(readFailed, err.Error())
		return
	}
	st.diags.Append(st.set(mapState(obj))...)
}

// trackedDelete is a resource Delete that removes the object and reports a
// failure, except when the object was already gone.
func trackedDelete(ctx context.Context, id string, remove func(context.Context, string) error,
	deleteFailed string, diags *diag.Diagnostics) {
	id = strings.TrimSpace(id)
	if id == "" {
		// A removal keyed by the empty id is answered not-found, which gone()
		// would turn into a successful delete that drops the state and
		// silently orphans the real object. Refuse instead: the error says
		// the object may still exist and how to remove it by hand.
		diags.AddError(deleteFailed,
			"state names no id to remove; the object may still exist on the cluster. "+
				"Remove it by hand (vx … remove) or import it and delete it again.")
		return
	}
	if err := remove(ctx, id); err != nil && !gone(err) {
		diags.AddError(deleteFailed, err.Error())
	}
}

// nonNullStringElements rejects null strings in a known list or map. Unknown
// elements and collections are left for apply, where conversion still guards
// every RPC.
type nonNullStringElements struct{}

func (nonNullStringElements) Description(context.Context) string {
	return "must not contain null string elements"
}

func (v nonNullStringElements) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (nonNullStringElements) ValidateList(_ context.Context, req validator.ListRequest, resp *validator.ListResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	for i, element := range req.ConfigValue.Elements() {
		if element.IsNull() {
			resp.Diagnostics.AddAttributeError(req.Path.AtListIndex(i), "Invalid value", "must not be null.")
		}
	}
}

func (nonNullStringElements) ValidateMap(_ context.Context, req validator.MapRequest, resp *validator.MapResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	for key, element := range req.ConfigValue.Elements() {
		if element.IsNull() {
			resp.Diagnostics.AddAttributeError(req.Path.AtMapKey(key), "Invalid value", "must not be null.")
		}
	}
}

// eachMapValue runs a string validator on every known value of a map. Null
// elements are nonNullStringElements' report, unknown ones are apply's.
type eachMapValue struct{ inner validator.String }

func (v eachMapValue) Description(_ context.Context) string {
	return v.inner.Description(context.Background())
}

func (v eachMapValue) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }

func (v eachMapValue) ValidateMap(_ context.Context, req validator.MapRequest, resp *validator.MapResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	for key, element := range req.ConfigValue.Elements() {
		s, ok := element.(types.String)
		if !ok || s.IsNull() || s.IsUnknown() {
			continue
		}
		innerResp := &validator.StringResponse{}
		v.inner.ValidateString(context.Background(),
			validator.StringRequest{ConfigValue: s, Path: req.Path.AtMapKey(key)}, innerResp)
		resp.Diagnostics.Append(innerResp.Diagnostics...)
	}
}

// secretRefFormat requires the STORE/SECRET shape the environment builder
// parses at apply, so a malformed reference fails at plan instead.
type secretRefFormat struct{}

func (secretRefFormat) Description(_ context.Context) string {
	return "must be STORE/SECRET"
}

func (v secretRefFormat) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }

func (secretRefFormat) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if _, err := parseSecretRef(req.ConfigValue.ValueString()); err != nil {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid secret reference", err.Error())
	}
}

// absolutePath rejects a relative secret-file path. The cluster mounts files
// by absolute path; a relative one fails at apply, after a replacement has
// already destroyed the replaced machine.
type absolutePath struct{}

func (absolutePath) Description(_ context.Context) string {
	return "must be an absolute path"
}

func (v absolutePath) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }

func (absolutePath) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	value := req.ConfigValue.ValueString()
	if !strings.HasPrefix(value, "/") {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid secret file path",
			fmt.Sprintf("%q is not an absolute path: it must start with \"/\", e.g. /run/secrets/db.", value))
	}
}

// secretFileUser rejects a user carrying stray whitespace: an empty value is
// the cluster's no-user and stays legal, but " app" or "app " names nobody.
type secretFileUser struct{}

func (secretFileUser) Description(_ context.Context) string {
	return "must not have leading or trailing spaces"
}

func (v secretFileUser) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }

func (secretFileUser) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	value := req.ConfigValue.ValueString()
	if value != "" && value != strings.TrimSpace(value) {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid secret file user",
			fmt.Sprintf("%q has leading or trailing spaces and names no user; write the user plainly, or omit user (or write \"\") for the cluster's no-user.", value))
	}
}

// secretFilesList rejects two files mounted at one path: the cluster would
// mount both and only one wins, silently.
type secretFilesList struct{}

func (secretFilesList) Description(_ context.Context) string {
	return "must not mount two secrets at one path"
}

func (v secretFilesList) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }

func (secretFilesList) ValidateList(_ context.Context, req validator.ListRequest, resp *validator.ListResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	seen := map[string]int{}
	for i, element := range req.ConfigValue.Elements() {
		obj, ok := element.(types.Object)
		if !ok || obj.IsNull() || obj.IsUnknown() {
			continue
		}
		p, ok := obj.Attributes()["path"].(types.String)
		if !ok || p.IsNull() || p.IsUnknown() {
			continue
		}
		if first, dup := seen[p.ValueString()]; dup {
			resp.Diagnostics.AddAttributeError(req.Path.AtListIndex(i).AtName("path"),
				"Duplicate secret file path",
				fmt.Sprintf("two secret files are mounted at %s (elements %d and %d); the cluster keeps one. Give each file its own path.", p.ValueString(), first, i))
			continue
		}
		seen[p.ValueString()] = i
	}
}

// oneOfString validates that a string attribute is one of the allowed values.
type oneOfString []string

func (v oneOfString) Description(_ context.Context) string {
	return fmt.Sprintf("must be one of: %s", strings.Join(v, ", "))
}

func (v oneOfString) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v oneOfString) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	value := req.ConfigValue.ValueString()
	for _, allowed := range v {
		if value == allowed {
			return
		}
	}
	resp.Diagnostics.AddAttributeError(
		req.Path,
		"Invalid value",
		fmt.Sprintf("%q is not one of: %s.", value, strings.Join(v, ", ")),
	)
}

// nonEmptyString rejects a blank string on an attribute that must be omitted
// rather than set to "": the API treats an empty value as a missing field.
type nonEmptyString struct{ hint string }

func (nonEmptyString) Description(context.Context) string {
	return "must not be empty or whitespace-only"
}

func (nonEmptyString) MarkdownDescription(ctx context.Context) string {
	return nonEmptyString{}.Description(ctx)
}

func (v nonEmptyString) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if strings.TrimSpace(req.ConfigValue.ValueString()) == "" {
		msg := "must not be empty or whitespace-only"
		if v.hint != "" {
			msg += ": " + v.hint
		}
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid value", msg+".")
	}
}

// intBetween validates that an integer attribute is within [low, high].
type intBetween struct{ low, high int64 }

// intAtLeast validates that an integer attribute is at least low. Used for
// the provider's timeouts: a negative value is a typo, not the default.
type intAtLeast struct{ low int64 }

func (a intAtLeast) Description(_ context.Context) string {
	return fmt.Sprintf("must be at least %d", a.low)
}

func (a intAtLeast) MarkdownDescription(ctx context.Context) string { return a.Description(ctx) }

func (a intAtLeast) ValidateInt64(_ context.Context, req validator.Int64Request, resp *validator.Int64Response) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if v := req.ConfigValue.ValueInt64(); v < a.low {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid value",
			fmt.Sprintf("must be at least %d, got %d.", a.low, v))
	}
}

func (b intBetween) Description(_ context.Context) string {
	return fmt.Sprintf("must be between %d and %d", b.low, b.high)
}

func (b intBetween) MarkdownDescription(ctx context.Context) string { return b.Description(ctx) }

func (b intBetween) ValidateInt64(_ context.Context, req validator.Int64Request, resp *validator.Int64Response) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if v := req.ConfigValue.ValueInt64(); v < b.low || v > b.high {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid value", b.Description(context.Background())+".")
	}
}

// octalMode validates a file mode written in octal, such as "0400".
type octalMode struct{}

func (octalMode) Description(_ context.Context) string {
	return "must be an octal file mode such as 0400 or 0644"
}

func (octalMode) MarkdownDescription(ctx context.Context) string { return octalMode{}.Description(ctx) }

func (octalMode) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	value := req.ConfigValue.ValueString()
	mode, err := strconv.ParseUint(value, 8, 32)
	// The API reports a mode as "0" plus its shortest octal form, so any
	// other spelling ("00400", "0001") would read back different and plan a
	// replacement on every run.
	if err != nil || mode > 0o7777 || value != "0"+strconv.FormatUint(mode, 8) {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid file mode",
			"mode must be a canonical octal file mode with one leading 0, such as 0400 or 0644 (at most 07777).")
	}
}

// ipv4CIDR validates an IPv4 CIDR block, the form the API's network range
// and egress destinations take. The cluster rejects anything else, and an
// IPv6 range fails much later and less clearly.
type ipv4CIDR struct{}

func (ipv4CIDR) Description(_ context.Context) string {
	return "must be an IPv4 CIDR block such as 10.64.0.0/10"
}

func (ipv4CIDR) MarkdownDescription(ctx context.Context) string { return ipv4CIDR{}.Description(ctx) }

func (ipv4CIDR) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	value := req.ConfigValue.ValueString()
	ip, _, err := net.ParseCIDR(value)
	if err != nil || ip.To4() == nil {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid CIDR block",
			fmt.Sprintf("%q is not an IPv4 CIDR block: it must look like 10.64.0.0/10.", value))
	}
}

// cidrOrIP validates one "from" entry of a public port: the cluster takes an
// IPv4 or IPv6 CIDR block, and also a bare IP for a single address.
type cidrOrIP struct{}

func (cidrOrIP) Description(_ context.Context) string {
	return "must be an IP address or CIDR block, such as 203.0.113.7 or 203.0.113.0/24"
}

func (cidrOrIP) MarkdownDescription(ctx context.Context) string { return cidrOrIP{}.Description(ctx) }

func (cidrOrIP) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	value := req.ConfigValue.ValueString()
	if strings.Contains(value, "/") {
		if _, _, err := net.ParseCIDR(value); err != nil {
			resp.Diagnostics.AddAttributeError(req.Path, "Invalid source",
				fmt.Sprintf("%q is not an IP address or CIDR block: a block must look like 203.0.113.0/24.", value))
		}
		return
	}
	if net.ParseIP(value) == nil {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid source",
			fmt.Sprintf("%q is not an IP address or CIDR block: an address must look like 203.0.113.7.", value))
	}
}

// hostname validates a DNS name, allowing one wildcard label (*.example.com)
// the way the cluster's host help describes. The cluster itself accepts any
// non-empty string, but a typo only surfaces as a host that never resolves.
type hostname struct{}

func (hostname) Description(_ context.Context) string {
	return "must be a DNS name such as app.example.com or *.preview.example.com"
}

func (hostname) MarkdownDescription(ctx context.Context) string { return hostname{}.Description(ctx) }

func (hostname) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	value := req.ConfigValue.ValueString()
	if value == "" || len(value) > 253 {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid hostname", hostname{}.Description(context.Background())+".")
		return
	}
	labels := strings.Split(value, ".")
	for i, label := range labels {
		// One leading wildcard, only in the leftmost label (*.example.com).
		if i == 0 && label == "*" {
			continue
		}
		if i == 0 && strings.HasPrefix(label, "*") {
			resp.Diagnostics.AddAttributeError(req.Path, "Invalid hostname",
				fmt.Sprintf("%q is not a DNS name: a wildcard may only be a whole leftmost label, as in *.example.com.", value))
			return
		}
		if label == "" || len(label) > 63 ||
			!hostLabelRe.MatchString(strings.TrimSuffix(label, ".")) {
			resp.Diagnostics.AddAttributeError(req.Path, "Invalid hostname",
				fmt.Sprintf("%q is not a DNS name: every label must be letters, digits or hyphens, not starting or ending with a hyphen.", value))
			return
		}
	}
}

// hostLabelRe is one DNS label: letters, digits and inner hyphens.
var hostLabelRe = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?$`)

// httpsURL validates a URL with the https scheme, the only one the disk
// image source really serves: the cluster accepts other schemes but every
// fetch of one fails later, without a clear reason.
type httpsURL struct{}

func (httpsURL) Description(_ context.Context) string {
	return "must be an https:// URL"
}

func (httpsURL) MarkdownDescription(ctx context.Context) string { return httpsURL{}.Description(ctx) }

func (httpsURL) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	value := req.ConfigValue.ValueString()
	u, err := url.Parse(value)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid image URL",
			fmt.Sprintf("%s is not an https:// URL: the raw image source must be fetched over HTTPS, as in https://example.com/boot.qcow2.", redactUserInfo(value)))
	}
}

// redactUserInfo hides any user:password@ userinfo in a URL so an error that
// quotes it back does not leak the credentials into a log.
func redactUserInfo(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.User == nil {
		return raw
	}
	u.User = url.User("***")
	return u.String()
}

// noPrivateKey rejects key material that looks like a private key. A public
// key attribute that receives one never works — the cluster refuses it — and
// the mistake usually means a .pem or id_ed25519 was pointed at instead of
// the .pub file.
type noPrivateKey struct{}

func (noPrivateKey) Description(_ context.Context) string {
	return "must be a public key, not a private key"
}

func (noPrivateKey) MarkdownDescription(ctx context.Context) string {
	return noPrivateKey{}.Description(ctx)
}

func (noPrivateKey) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	value := req.ConfigValue.ValueString()
	if strings.Contains(value, "PRIVATE KEY") {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid public key",
			"the file holds a private key; nothing of it is sent. Point public_key at a .pub file instead, as in id_ed25519.pub.")
	}
}

// envVarName validates an environment variable's name: the cluster stores
// anything, but only a POSIX name ([A-Za-z_][A-Za-z0-9_]*) is usable as
// $NAME inside the machine.
type envVarName struct{}

func (envVarName) Description(_ context.Context) string {
	return "must be a valid environment variable name"
}

func (envVarName) MarkdownDescription(ctx context.Context) string {
	return envVarName{}.Description(ctx)
}

func (envVarName) ValidateMap(_ context.Context, req validator.MapRequest, resp *validator.MapResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	for key := range req.ConfigValue.Elements() {
		if !envNameRe.MatchString(key) {
			resp.Diagnostics.AddAttributeError(req.Path.AtMapKey(key), "Invalid environment variable name",
				fmt.Sprintf("%q is not a usable environment variable name: start with a letter or _, then only letters, digits and _.", key))
		}
	}
}

// envNameRe is a POSIX shell variable name.
var envNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// eachString applies a string validator to every element of a string list.
// Element values Terraform has not resolved yet are skipped, as attribute
// validators skip an unknown value.
type eachString struct{ inner validator.String }

func (v eachString) Description(_ context.Context) string {
	return v.inner.Description(context.Background())
}

func (v eachString) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }

func (v eachString) ValidateList(_ context.Context, req validator.ListRequest, resp *validator.ListResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	for i, elem := range req.ConfigValue.Elements() {
		s, ok := elem.(types.String)
		if !ok || s.IsNull() || s.IsUnknown() {
			continue
		}
		innerResp := &validator.StringResponse{}
		v.inner.ValidateString(context.Background(),
			validator.StringRequest{ConfigValue: s, Path: req.Path.AtListIndex(i)}, innerResp)
		resp.Diagnostics.Append(innerResp.Diagnostics...)
	}
}
