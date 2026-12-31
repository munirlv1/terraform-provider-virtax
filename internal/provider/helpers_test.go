package provider

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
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
		// Create (null raw state): a null attribute adopts the configured value.
		{"create adopts configured point", types.StringNull(), types.StringValue("pnt_10000000000000000001"), types.StringUnknown(), types.StringValue("pnt_10000000000000000001"), false, true},
		{"unchanged keeps value", types.StringValue("pnt_10000000000000000001"), types.StringValue("pnt_10000000000000000001"), types.StringValue("pnt_10000000000000000001"), types.StringValue("pnt_10000000000000000001"), false, false},
		{"real change replaces", types.StringValue("pnt_10000000000000000001"), types.StringValue("pnt_20000000000000000002"), types.StringValue("pnt_20000000000000000002"), types.StringValue("pnt_20000000000000000002"), true, false},
		{"removed value replaces", types.StringValue("pnt_10000000000000000001"), types.StringNull(), types.StringNull(), types.StringNull(), true, false},
		{"unknown configured value plans a replacement", types.StringValue("pnt_10000000000000000001"), types.StringUnknown(), types.StringUnknown(), types.StringUnknown(), true, false},
		{"unknown configured value on a new machine needs none", types.StringNull(), types.StringUnknown(), types.StringUnknown(), types.StringUnknown(), false, true},
		// On an existing object (non-null raw state), null→non-null on an
		// immutable source is a change no update RPC can apply: it replaces.
		{"existing object null to set replaces", types.StringNull(), types.StringValue("pnt_10000000000000000001"), types.StringValue("pnt_10000000000000000001"), types.StringValue("pnt_10000000000000000001"), true, false},
		{"existing object unknown from null replaces", types.StringNull(), types.StringUnknown(), types.StringUnknown(), types.StringUnknown(), true, false},
		{"existing empty to null converges without changing proposed null", types.StringValue(""), types.StringNull(), types.StringNull(), types.StringNull(), false, false},
		{"existing null to empty converges without changing proposed empty", types.StringNull(), types.StringValue(""), types.StringValue(""), types.StringValue(""), false, false},
		{"new null to empty preserves configured empty", types.StringNull(), types.StringValue(""), types.StringValue(""), types.StringValue(""), false, true},
		{"existing empty to known replaces", types.StringValue(""), types.StringValue("pnt_10000000000000000001"), types.StringValue("pnt_10000000000000000001"), types.StringValue("pnt_10000000000000000001"), true, false},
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

// adoptOriginWhenEmpty is the machine point_id's modifier: unlike the disk
// sources, an origin the state does not hold is adopted from the
// configuration in place (the cluster clears a fork's origin once it has
// run), while a change between two known origins still replaces.
func TestAdoptOriginWhenEmpty(t *testing.T) {
	tests := []struct {
		name            string
		state           types.String
		config          types.String
		plan            types.String
		wantPlan        types.String
		wantReplacement bool
		new             bool
	}{
		{"create adopts configured point", types.StringNull(), types.StringValue("pnt_10000000000000000001"), types.StringUnknown(), types.StringValue("pnt_10000000000000000001"), false, true},
		{"import adopts configured point in place", types.StringNull(), types.StringValue("pnt_10000000000000000001"), types.StringValue("pnt_10000000000000000001"), types.StringValue("pnt_10000000000000000001"), false, false},
		{"unknown configured origin is adopted at apply", types.StringNull(), types.StringUnknown(), types.StringUnknown(), types.StringUnknown(), false, false},
		{"unchanged keeps value", types.StringValue("pnt_10000000000000000001"), types.StringValue("pnt_10000000000000000001"), types.StringValue("pnt_10000000000000000001"), types.StringValue("pnt_10000000000000000001"), false, false},
		{"real change replaces", types.StringValue("pnt_10000000000000000001"), types.StringValue("pnt_20000000000000000002"), types.StringValue("pnt_20000000000000000002"), types.StringValue("pnt_20000000000000000002"), true, false},
		{"removed value replaces", types.StringValue("pnt_10000000000000000001"), types.StringNull(), types.StringNull(), types.StringNull(), true, false},
		{"unknown over a known origin replaces", types.StringValue("pnt_10000000000000000001"), types.StringUnknown(), types.StringUnknown(), types.StringUnknown(), true, false},
		{"existing empty to null converges", types.StringValue(""), types.StringNull(), types.StringNull(), types.StringNull(), false, false},
		{"existing null to empty converges", types.StringNull(), types.StringValue(""), types.StringValue(""), types.StringValue(""), false, false},
		{"new null to empty preserves configured empty", types.StringNull(), types.StringValue(""), types.StringValue(""), types.StringValue(""), false, true},
		{"existing empty to known adopts", types.StringValue(""), types.StringValue("pnt_10000000000000000001"), types.StringValue("pnt_10000000000000000001"), types.StringValue("pnt_10000000000000000001"), false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := &planmodifier.StringResponse{PlanValue: tt.plan}
			adoptOriginWhenEmpty{}.PlanModifyString(context.Background(), planmodifier.StringRequest{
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
	// An update: the raw state is non-null, so the cluster's value stays.
	resp := &planmodifier.Int64Response{PlanValue: types.Int64Unknown()}
	keepStateUnlessConfigured{}.PlanModifyInt64(context.Background(), planmodifier.Int64Request{
		ConfigValue: types.Int64Null(),
		StateValue:  types.Int64Value(10737418240),
		PlanValue:   types.Int64Unknown(),
		State:       machineObject(true),
	}, resp)
	if resp.PlanValue.ValueInt64() != 10737418240 {
		t.Fatalf("plan = %v, want 10737418240", resp.PlanValue)
	}
	// On a create — a new resource or the create phase of a replacement —
	// the raw state is null, so the old object's value must not pin the
	// create request.
	resp = &planmodifier.Int64Response{PlanValue: types.Int64Unknown()}
	keepStateUnlessConfigured{}.PlanModifyInt64(context.Background(), planmodifier.Int64Request{
		ConfigValue: types.Int64Null(),
		StateValue:  types.Int64Value(10737418240),
		PlanValue:   types.Int64Unknown(),
		State:       machineObject(false),
	}, resp)
	if !resp.PlanValue.IsUnknown() {
		t.Fatalf("plan = %v, want unknown so the replacement inherits or defaults", resp.PlanValue)
	}
}

// The import-safe defaults (host mode/port, public_port protocol/net/
// target_port, disk/point pinned, machine running) keep the value the cluster
// reports when the configuration omits the attribute: an import with the
// attribute omitted must not plan a destructive change back to the default.
// This is the shared modifier behind them; the schema wiring is static.
func TestKeepStateUnlessConfiguredBools(t *testing.T) {
	resp := &planmodifier.BoolResponse{PlanValue: types.BoolUnknown()}
	keepStateUnlessConfigured{}.PlanModifyBool(context.Background(), planmodifier.BoolRequest{
		ConfigValue: types.BoolNull(),
		StateValue:  types.BoolValue(true),
		PlanValue:   types.BoolUnknown(),
		State:       machineObject(true),
	}, resp)
	if !resp.PlanValue.ValueBool() {
		t.Fatalf("plan = %v, want the imported true", resp.PlanValue)
	}
}

// defaultWhenNew still seeds the schema default on a new resource, where
// state is null and the configuration omits the attribute, so new-resource
// behavior is unchanged.
func TestDefaultWhenNewBools(t *testing.T) {
	tests := []struct {
		name     string
		modifier defaultWhenNew
		config   types.Bool
		state    types.Bool
		want     types.Bool
	}{
		{"new machine defaults to running", defaultWhenNew{boolValue: true}, types.BoolNull(), types.BoolNull(), types.BoolValue(true)},
		{"new disk defaults to unpinned", defaultWhenNew{boolValue: false}, types.BoolNull(), types.BoolNull(), types.BoolValue(false)},
		{"configured value passes through", defaultWhenNew{boolValue: true}, types.BoolValue(false), types.BoolNull(), types.BoolValue(false)},
		{"existing resource keeps cluster value", defaultWhenNew{boolValue: true}, types.BoolNull(), types.BoolValue(false), types.BoolUnknown()},
	}
	for _, tt := range tests {
		resp := &planmodifier.BoolResponse{PlanValue: types.BoolUnknown()}
		tt.modifier.PlanModifyBool(context.Background(), planmodifier.BoolRequest{
			ConfigValue: tt.config,
			StateValue:  tt.state,
			PlanValue:   types.BoolUnknown(),
			State:       machineObject(false),
		}, resp)
		if got := resp.PlanValue; got.ValueBool() != tt.want.ValueBool() || got.IsNull() != tt.want.IsNull() {
			t.Errorf("%s: plan = %v, want %v", tt.name, got, tt.want)
		}
	}
}

// The API reports a mode as "0" plus its shortest octal form, so only
// that spelling can round-trip through state without planning a replacement.
// An import has no state for an explicitly empty collection, so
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
	// A configured map that is unknown at plan may resolve to a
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

// A string the API reports as absent when it is configured empty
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

// A secret file configured with user = "" reads back as no user,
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

// An omitted mode sends the provider's 0400 default, and a cluster that
// reports the sent mode back (this one does not today, but the API allows
// it) must read as equal to an omitted mode, on import and after refresh,
// instead of planning a replacement on every apply. A real mode difference —
// any explicit mode other than the default — still replaces.
func TestSecretFilesOmittedModeConvergence(t *testing.T) {
	fileType := secretFileObjectType().(types.ObjectType).AttrTypes
	file := func(mode types.String) types.Object {
		return types.ObjectValueMust(fileType, map[string]attr.Value{
			"path": types.StringValue("/run/secrets/k"), "secret": types.StringValue("sto_1/K"),
			"mode": mode, "user": types.StringNull(),
		})
	}
	files := func(modes ...types.String) types.List {
		values := make([]attr.Value, 0, len(modes))
		for _, m := range modes {
			values = append(values, file(m))
		}
		return types.ListValueMust(secretFileObjectType(), values)
	}
	nullMode, sent := types.StringNull(), types.StringValue("0400")
	sent0644 := types.StringValue("0644")
	explicit := types.StringValue("0600")
	tests := []struct {
		name    string
		state   types.List
		config  types.List
		plan    types.List
		wantRep bool
	}{
		{"imported sent mode converges", files(sent), files(nullMode), files(nullMode), false},
		{"reported sent mode converges after refresh", files(nullMode), files(nullMode), files(sent), false},
		{"the reverse direction converges", files(sent), files(sent), files(nullMode), false},
		{"unchanged omitted modes stay", files(nullMode), files(nullMode), files(nullMode), false},
		{"unchanged explicit modes stay", files(explicit), files(explicit), files(explicit), false},
		{"an explicit mode other than the default replaces", files(sent), files(explicit), files(explicit), true},
		{"a gained explicit mode replaces", files(nullMode), files(explicit), files(explicit), true},
		{"a real mode change replaces", files(explicit), files(nullMode), files(nullMode), true},
		// A cluster that predates the provider's 0400 default reports the
		// old cluster default 0644 for the file the provider sent without a
		// mode. The provider cannot tell that 0644 from a configured one,
		// but a 0644 that pairs with an omitted mode IS the old default's
		// shape: an upgrade whose machine reports it must not replace the
		// machine (which would re-authorize, re-mount and drop the secret
		// file) — the next in-place update re-sends 0400.
		{"legacy cluster default 0644 with an omitted mode converges", files(sent0644), files(nullMode), files(nullMode), false},
		{"legacy 0644 after refresh converges", files(nullMode), files(nullMode), files(sent0644), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := secretFilesDifferOnlyByEmptyUser(tt.plan, tt.state); got == tt.wantRep {
				t.Errorf("secretFilesDifferOnlyByEmptyUser = %v, want %v", got, !tt.wantRep)
			}
			resp := &planmodifier.ListResponse{PlanValue: tt.plan}
			requiresReplaceUnlessEmptyOrEmptyUser{}.PlanModifyList(context.Background(), planmodifier.ListRequest{
				StateValue: tt.state, ConfigValue: tt.config, PlanValue: tt.plan, State: machineObject(false),
			}, resp)
			if resp.RequiresReplace != tt.wantRep {
				t.Fatalf("RequiresReplace = %v, want %v", resp.RequiresReplace, tt.wantRep)
			}
		})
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
		{"network", "net_0123456789abcdef0123", importAsID},
		{"network", "net_abc123", importAsName},
		{"network", "net_dead", importAsName},
		{"network", "web", importAsName},
		{"network", "web_prod", importAsName},
		{"disk", "dsk_0123456789abcdef0123", importAsID},
		{"disk", "dsk_1", importAsName},
		{"disk", "web boot", importAsName},
		{"disk", "my_disk", importAsName},
		{"machine", "mch_233de4389720294a2ec8", importAsID},
		{"machine", "web", importAsName},
		{"point", "pnt_0123456789abcdef0123", importAsID},
		{"point", "base-point", importAsName},
		{"point", "base_point", importAsName},
		{"public port", "prt_5f6502cd90e29fcbcf1a", importAsID},
		{"public port", "http", importAsName},
		// Descriptive names may resemble another kind's id.
		{"network", "dsk_1", importAsName},
		{"network", "dsk_dead", importAsName},
		{"disk", "mch_233de4389720294a2ec8", importAsName},
		// A value with this kind's prefix but a non-hex suffix is a name,
		// not an id.
		{"network", "net_my_network", importAsName},
		{"point", "pnt_base", importAsName},
	}
	for _, tt := range tests {
		if got := importTargetOf(tt.kind, tt.in); got != tt.want {
			t.Errorf("importTargetOf(%q, %q) = %v, want %v", tt.kind, tt.in, got, tt.want)
		}
	}
}

func TestImportIDShapedDescriptiveNameUsesExactLookup(t *testing.T) {
	ctx := context.Background()
	for _, name := range []string{"dsk_dead", "net_dead"} {
		t.Run(name, func(t *testing.T) {
			sch := schemaOf(t, NewNetworkResource())
			resp := &resource.ImportStateResponse{State: tfsdk.State{
				Schema: sch,
				Raw:    tftypes.NewValue(sch.Type().TerraformType(ctx), nil),
			}}
			calls := 0
			importByNameOrID(ctx, "network", name,
				func(_ context.Context, matching *client.Matching) ([]client.Network, error) {
					calls++
					if matching == nil || matching.Name != name || len(matching.Labels) != 0 || len(matching.Tags) != 0 {
						t.Fatalf("matching = %+v, want exact name %s", matching, name)
					}
					return []client.Network{{ID: "net_0123456789abcdef0123", Name: name}}, nil
				},
				func(n client.Network) string { return n.ID },
				func(n client.Network) string { return n.Name },
				resp,
			)
			if resp.Diagnostics.HasError() {
				t.Fatalf("ImportState: %v", resp.Diagnostics)
			}
			if calls != 1 {
				t.Fatalf("list calls = %d, want 1", calls)
			}
			var id string
			resp.Diagnostics.Append(resp.State.GetAttribute(ctx, path.Root("id"), &id)...)
			if resp.Diagnostics.HasError() || id != "net_0123456789abcdef0123" {
				t.Fatalf("imported id = %q, diagnostics = %v", id, resp.Diagnostics)
			}
		})
	}
}

// A point id is pnt_<hex>. If the prefix table drifted, an import by id
// would read the id as a name and fail "No point is named".
func TestImportPointByClusterID(t *testing.T) {
	if got := importTargetOf("point", "pnt_9952a6e14996c5c72eca"); got != importAsID {
		t.Fatalf("a point id (pnt_) imported as %v, want importAsID", got)
	}
	if got := importTargetOf("point", "dsk_1"); got != importAsName {
		t.Fatalf("another kind's id-shaped name imported as %v, want importAsName", got)
	}
}

// A cleared collection is empty in the plan but absent from the API, so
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
	// A non-empty prior the API no longer reports is a clear out of band;
	// adopting it would mask the drift, so it stays null.
	prior.Labels = types.MapValueMust(types.StringType, map[string]attr.Value{"a": types.StringValue("b")})
	prior.Tags = types.ListValueMust(types.StringType, []attr.Value{types.StringValue("x")})
	got = describedModel{}.adoptEmpty(prior)
	if !got.Labels.IsNull() || !got.Tags.IsNull() {
		t.Fatalf("out-of-band clear = %v/%v, want null/null", got.Labels, got.Tags)
	}
}
