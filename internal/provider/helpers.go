package provider

import (
	"context"
	"errors"
	"fmt"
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

func optionalString(v string) types.String {
	if v == "" {
		return types.StringNull()
	}
	return types.StringValue(v)
}

// adoptWhenEmpty lets an imported object adopt an immutable attribute from
// configuration when the API cannot report it back (for example, a fork's
// point_id after the machine has started), while still replacing on any real
// change between two known values.
type adoptWhenEmpty struct{}

func (adoptWhenEmpty) Description(context.Context) string {
	return "Adopt a configured value when the state has none, otherwise require replacement on change."
}

func (adoptWhenEmpty) MarkdownDescription(ctx context.Context) string {
	return adoptWhenEmpty{}.Description(ctx)
}

func (adoptWhenEmpty) PlanModifyString(_ context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	if req.StateValue.IsNull() && !req.ConfigValue.IsNull() && !req.ConfigValue.IsUnknown() {
		resp.PlanValue = req.ConfigValue
		resp.RequiresReplace = false
		return
	}
	if req.PlanValue.IsUnknown() {
		// The value may resolve to one the state does not hold, and a plan that
		// says update fails at apply with "inconsistent final plan" when it
		// does: the replacement is planned from a null prior, so its computed
		// attributes come back unknown where the plan had them known. Planning
		// the replacement now is what the framework's own RequiresReplace does
		// with an unknown value. With nothing in state to differ from (an
		// import, or an empty disk gaining a source), there is no such plan to
		// disagree with: the value is adopted at apply, once it is known, the
		// same way a known one is adopted at plan.
		if !req.StateValue.IsNull() {
			resp.RequiresReplace = true
		}
		return
	}
	if !req.StateValue.IsNull() && !req.PlanValue.Equal(req.StateValue) {
		resp.RequiresReplace = true
	}
}

// keepStateUnlessConfigured keeps a computed value in state when the
// configuration leaves it unset, so imports and reads of computed attributes
// do not produce a perpetual diff. A configured value passes through so the
// resource's update handler can grow/resize it.
type keepStateUnlessConfigured struct{}

// defaultWhenNew gives an optional+computed attribute its default only when
// the resource is new. A static default also applies on update, where a value
// the cluster chose (a fork's size or kind) must survive.
type defaultWhenNew struct {
	stringValue string
	int64Value  int64
}

func (d defaultWhenNew) Description(context.Context) string {
	return "Give the default when the resource is new; keep the prior value on update."
}

func (d defaultWhenNew) MarkdownDescription(ctx context.Context) string {
	return d.Description(ctx)
}

func (d defaultWhenNew) PlanModifyString(_ context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	if req.ConfigValue.IsNull() && req.StateValue.IsNull() {
		resp.PlanValue = types.StringValue(d.stringValue)
	}
}

func (d defaultWhenNew) PlanModifyInt64(_ context.Context, req planmodifier.Int64Request, resp *planmodifier.Int64Response) {
	if req.ConfigValue.IsNull() && req.StateValue.IsNull() {
		resp.PlanValue = types.Int64Value(d.int64Value)
	}
}

func (keepStateUnlessConfigured) Description(context.Context) string {
	return "Keep the prior state value unless the configuration sets one."
}

func (keepStateUnlessConfigured) MarkdownDescription(ctx context.Context) string {
	return keepStateUnlessConfigured{}.Description(ctx)
}

func (keepStateUnlessConfigured) PlanModifyInt64(_ context.Context, req planmodifier.Int64Request, resp *planmodifier.Int64Response) {
	if req.ConfigValue.IsNull() && !req.StateValue.IsNull() {
		resp.PlanValue = req.StateValue
	}
}

func (keepStateUnlessConfigured) PlanModifyBool(_ context.Context, req planmodifier.BoolRequest, resp *planmodifier.BoolResponse) {
	if req.ConfigValue.IsNull() && !req.StateValue.IsNull() {
		resp.PlanValue = req.StateValue
	}
}

func (keepStateUnlessConfigured) PlanModifyString(_ context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	if req.ConfigValue.IsNull() && !req.StateValue.IsNull() {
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

// explicitlyEmptyMap is explicitlyEmptyList for maps.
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
// A plan value that is unknown on an existing machine is a replacement: the
// configured value may resolve to a different one, and a plan that says update
// fails at apply with "inconsistent final plan" when it does. Planning the
// replacement now is what the framework's own RequiresReplace does with an
// unknown value.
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
		if !okP || !okS || p.IsNull() || s.IsNull() {
			return false
		}
		pAttrs, sAttrs := p.Attributes(), s.Attributes()
		for name, pVal := range pAttrs {
			sVal := sAttrs[name]
			if pVal.Equal(sVal) {
				continue
			}
			pStr, pOK := pVal.(types.String)
			sStr, sOK := sVal.(types.String)
			if name != "user" || !pOK || !sOK || !emptyUserValue(pStr) || !emptyUserValue(sStr) {
				return false
			}
		}
	}
	return true
}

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
	if list.IsNull() || list.IsUnknown() {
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
// (vx: net_, dsk_, mch_, pnt_, hst_, prt_). An import ID that begins with its
// kind's prefix, or has no "_" at all, is the id; anything else is taken to be
// the object's name.
var idPrefixes = map[string]string{
	"network":             "net_",
	"disk":                "dsk_",
	"machine":             "mch_",
	"point":               "pnt_",
	"public port":         "prt_",
	"registry credential": "rgc_",
}

// importTarget says how to read an import argument: as an id, as a name, or
// as neither (a typo, such as another kind's id).
type importTarget int

const (
	importAsID importTarget = iota
	importAsName
	importAsUnknown
)

// virtax ids are "<prefix>_<hex>". A value carrying this kind's prefix is the
// id. Otherwise it is a name when it holds no "_" (names like "web" or
// "base-point"), and neither when it does (e.g. a disk id given to a network).
func importTargetOf(kind, s string) importTarget {
	if strings.HasPrefix(s, idPrefixes[kind]) {
		return importAsID
	}
	if !strings.ContainsRune(s, '_') {
		return importAsName
	}
	return importAsUnknown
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
	case importAsUnknown:
		resp.Diagnostics.AddError("Import "+kind+" failed",
			fmt.Sprintf("%q is neither a %s id nor a name (names have no \"_\"): ids look like %s….", idOrName, kind, idPrefixes[kind]))
		return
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

// readOrDrop reports whether err means the resource is gone: the
// caller then removes it from state so Terraform plans a recreate.
func gone(err error) bool {
	return errors.Is(err, client.ErrNotFound)
}

// readState is what every resource Read fills in: the framework's two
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
	if err := remove(ctx, id); err != nil && !gone(err) {
		diags.AddError(deleteFailed, err.Error())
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

// nonEmptyString rejects an empty string on an attribute that must be omitted
// rather than set to "": the API treats an empty value as a missing field.
type nonEmptyString struct{ hint string }

func (nonEmptyString) Description(context.Context) string { return "must not be empty" }

func (nonEmptyString) MarkdownDescription(ctx context.Context) string {
	return nonEmptyString{}.Description(ctx)
}

func (v nonEmptyString) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if req.ConfigValue.ValueString() == "" {
		msg := "must not be empty"
		if v.hint != "" {
			msg += ": " + v.hint
		}
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid value", msg+".")
	}
}

// intBetween validates that an integer attribute is within [low, high].
type intBetween struct{ low, high int64 }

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
