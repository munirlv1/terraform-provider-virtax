package provider

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// machineObject is the resource-level value a plan modifier sees around one
// attribute: whether the machine exists is not visible in the attribute, and
// the converging modifiers ask it before planning a replacement.
func machineObject(existing bool) tfsdk.State {
	object := tftypes.Object{AttributeTypes: map[string]tftypes.Type{"id": tftypes.String}}
	if !existing {
		return tfsdk.State{Raw: tftypes.NewValue(object, nil)}
	}
	return tfsdk.State{Raw: tftypes.NewValue(object, map[string]tftypes.Value{
		"id": tftypes.NewValue(tftypes.String, "mch_1"),
	})}
}

func TestAdoptWhenEmpty(t *testing.T) {
	tests := []struct {
		name            string
		state           types.String
		config          types.String
		plan            types.String
		wantPlan        types.String
		wantReplacement bool
		new             bool
	}{
		{"import adopts configured point", types.StringNull(), types.StringValue("pnt_1"), types.StringUnknown(), types.StringValue("pnt_1"), false, false},
		{"unchanged keeps value", types.StringValue("pnt_1"), types.StringValue("pnt_1"), types.StringValue("pnt_1"), types.StringValue("pnt_1"), false, false},
		{"real change replaces", types.StringValue("pnt_1"), types.StringValue("pnt_2"), types.StringValue("pnt_2"), types.StringValue("pnt_2"), true, false},
		{"removed value replaces", types.StringValue("pnt_1"), types.StringNull(), types.StringNull(), types.StringNull(), true, false},
		{"unknown configured value plans a replacement", types.StringValue("pnt_1"), types.StringUnknown(), types.StringUnknown(), types.StringUnknown(), true, false},
		{"unknown configured value on a new machine needs none", types.StringNull(), types.StringUnknown(), types.StringUnknown(), types.StringUnknown(), false, true},
		// Nothing in state to differ from: the value is adopted at apply, when
		// it is known, as the known one above is adopted at plan.
		{"unknown configured value with nothing to adopt plans none", types.StringNull(), types.StringUnknown(), types.StringUnknown(), types.StringUnknown(), false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := &planmodifier.StringResponse{PlanValue: tt.plan}
			adoptWhenEmpty{}.PlanModifyString(context.Background(), planmodifier.StringRequest{
				StateValue: tt.state, ConfigValue: tt.config, PlanValue: tt.plan, State: machineObject(!tt.new),
			}, resp)
			if !resp.PlanValue.Equal(tt.wantPlan) {
				t.Fatalf("plan = %v, want %v", resp.PlanValue, tt.wantPlan)
			}
			if resp.RequiresReplace != tt.wantReplacement {
				t.Fatalf("RequiresReplace = %v, want %v", resp.RequiresReplace, tt.wantReplacement)
			}
		})
	}
}

func TestKeepStateUnlessConfigured(t *testing.T) {
	resp := &planmodifier.Int64Response{PlanValue: types.Int64Unknown()}
	keepStateUnlessConfigured{}.PlanModifyInt64(context.Background(), planmodifier.Int64Request{
		ConfigValue: types.Int64Null(),
		StateValue:  types.Int64Value(10737418240),
		PlanValue:   types.Int64Unknown(),
	}, resp)
	if resp.PlanValue.ValueInt64() != 10737418240 {
		t.Fatalf("plan = %v, want 10737418240", resp.PlanValue)
	}
}

// G4: the API reports a mode as "0" plus its shortest octal form, so only
// that spelling can round-trip through state without planning a replacement.
// Section 2.4: an import has no state for an explicitly empty collection, so
// it must not plan a replacement for it; a real change still replaces.
func TestRequiresReplaceUnlessEmpty(t *testing.T) {
	empty := types.ListValueMust(types.StringType, nil)
	set := types.ListValueMust(types.StringType, []attr.Value{types.StringValue("a")})
	tests := []struct {
		name    string
		state   types.List
		config  types.List
		plan    types.List
		wantRep bool
		new     bool
	}{
		{"imported empty is only written to state", types.ListNull(types.StringType), empty, empty, false, false},
		{"imported empty planned as empty stays", types.ListNull(types.StringType), empty, empty, false, false},
		{"removed empty converges to null", empty, types.ListNull(types.StringType), types.ListNull(types.StringType), false, false},
		{"imported set value replaces", types.ListNull(types.StringType), set, set, true, false},
		{"cleared value replaces", set, empty, empty, true, false},
		{"unchanged value stays", empty, empty, empty, false, false},
		{"real change from empty replaces", empty, set, set, true, false},
		{"unknown configured value plans a replacement", set, types.ListUnknown(types.StringType), types.ListUnknown(types.StringType), true, false},
		{"unknown configured value on a new machine needs none", types.ListNull(types.StringType), types.ListUnknown(types.StringType), types.ListUnknown(types.StringType), false, true},
	}
	for _, tt := range tests {
		resp := &planmodifier.ListResponse{PlanValue: tt.plan}
		requiresReplaceUnlessEmpty{}.PlanModifyList(context.Background(), planmodifier.ListRequest{
			StateValue: tt.state, ConfigValue: tt.config, PlanValue: tt.plan, State: machineObject(!tt.new),
		}, resp)
		if resp.RequiresReplace != tt.wantRep {
			t.Errorf("%s: RequiresReplace = %v, want %v", tt.name, resp.RequiresReplace, tt.wantRep)
		}
	}
	emptyMap := types.MapValueMust(types.StringType, map[string]attr.Value{})
	resp := &planmodifier.MapResponse{PlanValue: emptyMap}
	requiresReplaceUnlessEmpty{}.PlanModifyMap(context.Background(), planmodifier.MapRequest{
		StateValue: types.MapNull(types.StringType), ConfigValue: emptyMap, PlanValue: emptyMap,
	}, resp)
	if resp.RequiresReplace {
		t.Error("an imported empty map plans a replacement")
	}
	// Removing an explicit empty map converges to null the same way.
	resp = &planmodifier.MapResponse{PlanValue: types.MapNull(types.StringType)}
	requiresReplaceUnlessEmpty{}.PlanModifyMap(context.Background(), planmodifier.MapRequest{
		StateValue: emptyMap, ConfigValue: types.MapNull(types.StringType), PlanValue: types.MapNull(types.StringType),
	}, resp)
	if resp.RequiresReplace {
		t.Error("removing an explicit empty map plans a replacement")
	}
	// Section 2.3: a configured map that is unknown at plan may resolve to a
	// different value, so it plans the replacement instead of an update that
	// would fail at apply.
	resp = &planmodifier.MapResponse{PlanValue: types.MapUnknown(types.StringType)}
	requiresReplaceUnlessEmpty{}.PlanModifyMap(context.Background(), planmodifier.MapRequest{
		StateValue: emptyMap, ConfigValue: types.MapUnknown(types.StringType), PlanValue: types.MapUnknown(types.StringType),
		State: machineObject(true),
	}, resp)
	if !resp.RequiresReplace {
		t.Error("an unknown configured map did not plan a replacement")
	}
}

// Section 2.2: a string the API reports as absent when it is configured empty
// converges instead of replacing: an import's empty value is written to state
// by the update, and removing an explicit empty drops it again.
func TestRequiresReplaceUnlessEmptyString(t *testing.T) {
	tests := []struct {
		name    string
		state   types.String
		config  types.String
		plan    types.String
		wantRep bool
		new     bool
	}{
		{"imported empty is only written to state", types.StringNull(), types.StringValue(""), types.StringValue(""), false, false},
		{"removed empty converges to null", types.StringValue(""), types.StringNull(), types.StringNull(), false, false},
		{"unchanged empty stays", types.StringValue(""), types.StringValue(""), types.StringValue(""), false, false},
		{"set value replaces", types.StringNull(), types.StringValue("net_1"), types.StringValue("net_1"), true, false},
		{"changing a value replaces", types.StringValue("net_1"), types.StringValue(""), types.StringValue(""), true, false},
		{"removing a value replaces", types.StringValue("net_1"), types.StringNull(), types.StringNull(), true, false},
		{"unknown configured value plans a replacement", types.StringValue("net_1"), types.StringUnknown(), types.StringUnknown(), true, false},
		{"unknown configured value on a new machine needs none", types.StringNull(), types.StringUnknown(), types.StringUnknown(), false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := &planmodifier.StringResponse{PlanValue: tt.plan}
			requiresReplaceUnlessEmptyString{}.PlanModifyString(context.Background(), planmodifier.StringRequest{
				StateValue: tt.state, ConfigValue: tt.config, PlanValue: tt.plan, State: machineObject(!tt.new),
			}, resp)
			if resp.RequiresReplace != tt.wantRep {
				t.Fatalf("RequiresReplace = %v, want %v", resp.RequiresReplace, tt.wantRep)
			}
		})
	}
}

// Section 2.2: a secret file configured with user = "" reads back as no user,
// so that difference is the in-place update that writes the empty user to
// state, not a replacement. Any other difference still replaces.
func TestSecretFilesEmptyUserConvergence(t *testing.T) {
	fileType := secretFileObjectType().(types.ObjectType).AttrTypes
	file := func(user types.String) types.Object {
		return types.ObjectValueMust(fileType, map[string]attr.Value{
			"path": types.StringValue("/run/secrets/k"), "secret": types.StringValue("sto_1/K"),
			"mode": types.StringNull(), "user": user,
		})
	}
	fileAt := func(path string, user types.String) types.Object {
		return types.ObjectValueMust(fileType, map[string]attr.Value{
			"path": types.StringValue(path), "secret": types.StringValue("sto_1/K"),
			"mode": types.StringNull(), "user": user,
		})
	}
	files := func(users ...types.String) types.List {
		values := make([]attr.Value, 0, len(users))
		for _, u := range users {
			values = append(values, file(u))
		}
		return types.ListValueMust(secretFileObjectType(), values)
	}
	tests := []struct {
		name    string
		state   types.List
		config  types.List
		plan    types.List
		wantRep bool
		new     bool
	}{
		{"imported empty user converges", files(types.StringNull()), files(types.StringValue("")), files(types.StringValue("")), false, false},
		{"removed empty user converges", files(types.StringValue("")), files(types.StringNull()), files(types.StringNull()), false, false},
		{"unchanged files stay", files(types.StringValue("")), files(types.StringValue("")), files(types.StringValue("")), false, false},
		{"a real user still replaces", files(types.StringNull()), files(types.StringValue("nginx")), files(types.StringValue("nginx")), true, false},
		{"another field changed replaces", files(types.StringValue("")), files(types.StringValue("")),
			types.ListValueMust(secretFileObjectType(), []attr.Value{fileAt("/run/secrets/other", types.StringValue(""))}), true, false},
		{"a real user on one side replaces", files(types.StringValue("nginx")), files(types.StringValue("")), files(types.StringValue("")), true, false},
		{"unknown configured files plan a replacement", files(types.StringValue("")),
			types.ListUnknown(secretFileObjectType()), types.ListUnknown(secretFileObjectType()), true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := &planmodifier.ListResponse{PlanValue: tt.plan}
			requiresReplaceUnlessEmptyOrEmptyUser{}.PlanModifyList(context.Background(), planmodifier.ListRequest{
				StateValue: tt.state, ConfigValue: tt.config, PlanValue: tt.plan, State: machineObject(!tt.new),
			}, resp)
			if resp.RequiresReplace != tt.wantRep {
				t.Fatalf("RequiresReplace = %v, want %v", resp.RequiresReplace, tt.wantRep)
			}
		})
	}
	// The whole list still follows the collection rule: an import's empty list
	// and a removed one converge.
	resp := &planmodifier.ListResponse{PlanValue: files()}
	requiresReplaceUnlessEmptyOrEmptyUser{}.PlanModifyList(context.Background(), planmodifier.ListRequest{
		StateValue: types.ListNull(secretFileObjectType()), ConfigValue: files(), PlanValue: files(),
	}, resp)
	if resp.RequiresReplace {
		t.Error("an imported empty secret_files list plans a replacement")
	}
}

func TestOctalModeCanonical(t *testing.T) {
	for _, value := range []string{"0400", "0644", "07777", "00", "01"} {
		resp := &validator.StringResponse{}
		octalMode{}.ValidateString(context.Background(), validator.StringRequest{
			ConfigValue: types.StringValue(value),
		}, resp)
		if resp.Diagnostics.HasError() {
			t.Errorf("mode %q rejected: %v", value, resp.Diagnostics)
		}
	}
	for _, value := range []string{"400", "7777", "00400", "0001", "0000", "0", "0400 ", ""} {
		resp := &validator.StringResponse{}
		octalMode{}.ValidateString(context.Background(), validator.StringRequest{
			ConfigValue: types.StringValue(value),
		}, resp)
		if !resp.Diagnostics.HasError() {
			t.Errorf("mode %q accepted, want a canonical-octal error", value)
		}
	}
}

func TestImportTargetOf(t *testing.T) {
	tests := []struct {
		kind, in string
		want     importTarget
	}{
		{"network", "net_abc123", importAsID},
		{"network", "web", importAsName},
		{"disk", "dsk_1", importAsID},
		{"disk", "web boot", importAsName},
		{"machine", "mch_233de4389720294a2ec8", importAsID},
		{"machine", "web", importAsName},
		{"point", "pnt_1", importAsID},
		{"point", "base-point", importAsName},
		{"point", "ptp_1", importAsUnknown},
		{"public port", "prt_5f6502cd90e29fcbcf1a", importAsID},
		{"public port", "http", importAsName},
		// Another kind's id given here is neither a name nor this kind's id.
		{"network", "dsk_1", importAsUnknown},
		{"disk", "mch_233de4389720294a2ec8", importAsUnknown},
	}
	for _, tt := range tests {
		if got := importTargetOf(tt.kind, tt.in); got != tt.want {
			t.Errorf("importTargetOf(%q, %q) = %v, want %v", tt.kind, tt.in, got, tt.want)
		}
	}
}

// A live point id is pnt_<hex> (REPORT). If the prefix table drifted, an
// import by id would read the id as a name and fail "No point is named".
func TestImportPointByClusterID(t *testing.T) {
	if got := importTargetOf("point", "pnt_9952a6e14996c5c72eca"); got != importAsID {
		t.Fatalf("a point id (pnt_) imported as %v, want importAsID", got)
	}
	if got := importTargetOf("point", "dsk_1"); got != importAsUnknown {
		t.Fatalf("another kind's id imported as %v, want importAsUnknown", got)
	}
}

// M2: a cleared collection is empty in the plan but absent from the API, so
// state adopts the empty value instead of nulling it (which would plan a diff
// forever and trip the inconsistent-result check).
func TestAdoptEmptyCollections(t *testing.T) {
	prior := describedModel{
		Name:   types.StringValue("n"),
		Labels: types.MapNull(types.StringType),
		Tags:   types.ListNull(types.StringType),
	}
	// labels = {} configured, API reports none.
	configuredEmpty := describedModel{Labels: types.MapValueMust(types.StringType, map[string]attr.Value{})}
	got := describedModel{Name: types.StringValue("n")}.adoptEmpty(configuredEmpty)
	if got.Labels.IsNull() || len(got.Labels.Elements()) != 0 {
		t.Fatalf("labels = %v, want empty map", got.Labels)
	}
	// No configured empty: stays null.
	got = describedModel{}.adoptEmpty(prior)
	if !got.Labels.IsNull() {
		t.Fatalf("labels = %v, want null", got.Labels)
	}
	// G3: a non-empty prior the API no longer reports is a clear out of band;
	// adopting it would mask the drift, so it stays null.
	prior.Labels = types.MapValueMust(types.StringType, map[string]attr.Value{"a": types.StringValue("b")})
	prior.Tags = types.ListValueMust(types.StringType, []attr.Value{types.StringValue("x")})
	got = describedModel{}.adoptEmpty(prior)
	if !got.Labels.IsNull() || !got.Tags.IsNull() {
		t.Fatalf("out-of-band clear = %v/%v, want null/null", got.Labels, got.Tags)
	}
}
