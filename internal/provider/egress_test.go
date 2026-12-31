package provider

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

func TestParsePortOrRange(t *testing.T) {
	tests := []struct {
		in      string
		want    client.PortOrRange
		wantErr bool
	}{
		{"80", client.PortOrRange{Port: 80}, false},
		{"1", client.PortOrRange{Port: 1}, false},
		{"65535", client.PortOrRange{Port: 65535}, false},
		{"8000-8099", client.PortOrRange{From: 8000, To: 8099, IsSpan: true}, false},
		{"80-80", client.PortOrRange{From: 80, To: 80, IsSpan: true}, false},
		{"0", client.PortOrRange{}, true},
		{"65536", client.PortOrRange{}, true},
		{"8099-8000", client.PortOrRange{}, true},
		{"abc", client.PortOrRange{}, true},
		{"", client.PortOrRange{}, true},
		{"80-", client.PortOrRange{}, true},
		{"080", client.PortOrRange{}, true}, // non-canonical: would diff forever
		{"0080-0099", client.PortOrRange{}, true},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := parsePortOrRange(tt.in)
			if (err != nil) != tt.wantErr {
				t.Fatalf("parsePortOrRange(%q) error = %v, wantErr %v", tt.in, err, tt.wantErr)
			}
			if !tt.wantErr && got != tt.want {
				t.Fatalf("parsePortOrRange(%q) = %+v, want %+v", tt.in, got, tt.want)
			}
		})
	}
}

func TestValidIPv4Block(t *testing.T) {
	for _, s := range []string{"0.0.0.0/0", "10.0.0.0/8", "192.168.1.5/32"} {
		if !validIPv4Block(s) {
			t.Errorf("validIPv4Block(%q) = false, want true", s)
		}
	}
	for _, s := range []string{"", "10.0.0.0", "2001:db8::/32", "not-a-cidr", "10.0.0.0/33"} {
		if validIPv4Block(s) {
			t.Errorf("validIPv4Block(%q) = true, want false", s)
		}
	}
}

func egressRuleList(t *testing.T, rules ...egressRuleModel) types.List {
	t.Helper()
	v, diags := types.ListValueFrom(context.Background(), egressRuleObjectType(), rules)
	if diags.HasError() {
		t.Fatalf("ListValueFrom: %v", diags)
	}
	return v
}

func rule(action, to, proto string, ports []string) egressRuleModel {
	m := egressRuleModel{
		Action:   types.StringValue(action),
		To:       types.StringValue(to),
		Protocol: optionalString(proto),
		Ports:    types.ListNull(types.StringType),
	}
	// A non-nil empty slice is an explicitly empty ports list; nil is omitted.
	if ports != nil {
		m.Ports = types.ListValueMust(types.StringType, stringValues(ports))
	}
	return m
}

func TestEgressFromModel(t *testing.T) {
	ctx := context.Background()

	var diags diag.Diagnostics
	if got := egressFromModel(ctx, types.BoolNull(), types.ListNull(egressRuleObjectType()), &diags); got == nil || got.Everything == nil || !*got.Everything {
		t.Fatalf("default egress = %+v, want Everything=true", got)
	}
	if diags.HasError() {
		t.Fatalf("unexpected diagnostics: %v", diags)
	}

	got := egressFromModel(ctx, types.BoolValue(false), types.ListNull(egressRuleObjectType()), &diags)
	if got == nil || got.Everything == nil || *got.Everything {
		t.Fatalf("egress_all=false = %+v, want Everything=false", got)
	}

	rules := egressRuleList(t,
		rule("deny", "0.0.0.0/0", "tcp", []string{"25"}),
		rule("allow", "10.0.0.0/8", "tcp", []string{"80", "443", "8000-8099"}),
	)
	got = egressFromModel(ctx, types.BoolValue(false), rules, &diags)
	if got == nil || len(got.Rules) != 2 {
		t.Fatalf("rules egress = %+v, want 2 rules", got)
	}
	if got.Rules[0].Action != "deny" || got.Rules[0].Protocol != "tcp" || len(got.Rules[0].Ports) != 1 || got.Rules[0].Ports[0].Port != 25 {
		t.Fatalf("rule 0 = %+v", got.Rules[0])
	}
	if len(got.Rules[1].Ports) != 3 || !got.Rules[1].Ports[2].IsSpan || got.Rules[1].Ports[2].From != 8000 || got.Rules[1].Ports[2].To != 8099 {
		t.Fatalf("rule 1 ports = %+v", got.Rules[1].Ports)
	}
	if diags.HasError() {
		t.Fatalf("unexpected diagnostics: %v", diags)
	}
}

func TestEgressStateRoundTrip(t *testing.T) {
	ctx := context.Background()
	in := []client.EgressRule{
		{Action: "deny", To: "0.0.0.0/0", Protocol: "tcp", Ports: []client.PortOrRange{{Port: 25}}},
		{Action: "allow", To: "10.0.0.0/8", Protocol: "tcp", Ports: []client.PortOrRange{{From: 8000, To: 8099, IsSpan: true}}},
	}
	all, list := egressState(ctx, &client.Egress{Rules: in}, true, types.ListNull(egressRuleObjectType()))
	if all.ValueBool() != false {
		t.Fatalf("egress_all = %v, want false", all)
	}
	if list.IsNull() || len(list.Elements()) != 2 {
		t.Fatalf("rules list = %v, want 2 elements", list)
	}
	var out []egressRuleModel
	if diags := list.ElementsAs(ctx, &out, false); diags.HasError() {
		t.Fatalf("ElementsAs: %v", diags)
	}
	if out[0].Action.ValueString() != "deny" || out[0].Protocol.ValueString() != "tcp" {
		t.Fatalf("rule 0 = %+v", out[0])
	}
	if out[1].To.ValueString() != "10.0.0.0/8" || len(out[1].Ports.Elements()) != 1 {
		t.Fatalf("rule 1 = %+v", out[1])
	}
	// nil egress is Unsaid: nothing out, no rules.
	all, list = egressState(ctx, nil, true, types.ListNull(egressRuleObjectType()))
	if all.ValueBool() || !list.IsNull() {
		t.Fatalf("nil egress = %v, %v, want false and no rules", all, list)
	}
	// everything=true clears rules
	all, list = egressState(ctx, &client.Egress{Everything: boolPtr(true)}, true, types.ListNull(egressRuleObjectType()))
	if !all.ValueBool() || !list.IsNull() {
		t.Fatalf("everything=true = %v, %v", all, list)
	}
}

// An explicitly empty ports list is kept when the API reports
// none, so it does not plan a replacement on every apply.
func TestEgressRulesKeepEmptyPorts(t *testing.T) {
	ctx := context.Background()
	priorRule := rule("deny", "0.0.0.0/0", "tcp", nil)
	priorRule.Ports = types.ListValueMust(types.StringType, nil)
	prior := egressRuleList(t, priorRule)
	got, diags := egressRulesValue(ctx, []client.EgressRule{{Action: "deny", To: "0.0.0.0/0", Protocol: "tcp"}}, prior)
	if diags.HasError() {
		t.Fatalf("egressRulesValue: %v", diags)
	}
	ports := got.Elements()[0].(types.Object).Attributes()["ports"].(types.List)
	if ports.IsNull() || len(ports.Elements()) != 0 {
		t.Fatalf("ports = %v, want the configured empty list", ports)
	}
}

func TestValidateEgressConfig(t *testing.T) {
	ctx := context.Background()
	valid := egressRuleList(t, rule("deny", "0.0.0.0/0", "tcp", []string{"25"}))

	var diags diag.Diagnostics
	validateEgressConfig(ctx, types.BoolNull(), valid, types.StringValue("net_1"), &diags)
	if diags.HasError() {
		t.Fatalf("valid config diagnostics: %v", diags)
	}

	diags = diag.Diagnostics{}
	validateEgressConfig(ctx, types.BoolNull(), valid, types.StringNull(), &diags)
	if !diags.HasError() {
		t.Fatal("expected an error when egress is configured without network_id")
	}

	diags = diag.Diagnostics{}
	validateEgressConfig(ctx, types.BoolValue(false), valid, types.StringValue("net_1"), &diags)
	if !diags.HasError() {
		t.Fatal("expected an error when both egress_all and egress_rules are configured")
	}

	bad := egressRuleList(t,
		rule("permit", "not-a-cidr", "sctp", []string{"99999"}),
		rule("allow", "0.0.0.0/0", "icmp", []string{"80"}),
	)
	diags = diag.Diagnostics{}
	validateEgressConfig(ctx, types.BoolNull(), bad, types.StringValue("net_1"), &diags)
	if len(diags.Errors()) < 5 {
		t.Fatalf("expected at least 5 validation errors, got %d: %v", len(diags.Errors()), diags)
	}
}

// A non-null empty rules list is not "no rules", and Terraform
// will not let the provider plan null for a configured value, so it is
// rejected at validate with the omission that does mean no rules.
func TestValidateEgressRejectsEmptyRules(t *testing.T) {
	ctx := context.Background()
	empty := types.ListValueMust(egressRuleObjectType(), []attr.Value{})
	var diags diag.Diagnostics
	validateEgressConfig(ctx, types.BoolNull(), empty, types.StringValue("net_1"), &diags)
	if !diags.HasError() {
		t.Fatal("validate accepted an empty egress_rules list")
	}
	if got := diags.Errors()[0].Detail(); !strings.Contains(got, "Omit egress_rules") {
		t.Fatalf("detail = %q, want the omit-egress_rules message", got)
	}
	// A configured egress_all alongside it still reports the empty list first.
	diags = diag.Diagnostics{}
	validateEgressConfig(ctx, types.BoolValue(false), empty, types.StringValue("net_1"), &diags)
	if len(diags.Errors()) != 1 || !strings.Contains(diags.Errors()[0].Detail(), "Omit egress_rules") {
		t.Fatalf("diagnostics = %v, want only the empty-rules error", diags)
	}
	// An unset list is fine: no rules means egress_all decides.
	diags = diag.Diagnostics{}
	validateEgressConfig(ctx, types.BoolNull(), types.ListNull(egressRuleObjectType()), types.StringValue("net_1"), &diags)
	if diags.HasError() {
		t.Fatalf("an unset egress_rules was rejected: %v", diags)
	}
}

// A configured value that is unknown at plan stays unknown there,
// so the policy the configuration resolved to is read at apply, and the checks
// that could not run at plan run on the resolved value.
func TestEgressAtApply(t *testing.T) {
	rules := egressRuleList(t, rule("allow", "0.0.0.0/0", "tcp", []string{"80"}))
	empty := types.ListValueMust(egressRuleObjectType(), []attr.Value{})
	tests := []struct {
		name      string
		planAll   types.Bool
		planRules types.List
		cfgAll    types.Bool
		cfgRules  types.List
		wantAll   types.Bool
		wantRules types.List
		wantErr   string
	}{
		{"unknown rules come from the configuration",
			types.BoolUnknown(), types.ListUnknown(egressRuleObjectType()),
			types.BoolNull(), rules,
			types.BoolNull(), rules, ""},
		{"unknown egress_all comes from the configuration",
			types.BoolUnknown(), types.ListUnknown(egressRuleObjectType()),
			types.BoolValue(false), types.ListNull(egressRuleObjectType()),
			types.BoolValue(false), types.ListNull(egressRuleObjectType()), ""},
		{"a known plan value is kept as it is",
			types.BoolValue(true), types.ListNull(egressRuleObjectType()),
			types.BoolValue(false), types.ListNull(egressRuleObjectType()),
			types.BoolValue(true), types.ListNull(egressRuleObjectType()), ""},
		{"a resolved empty list is refused at apply",
			types.BoolUnknown(), types.ListUnknown(egressRuleObjectType()),
			types.BoolNull(), empty,
			types.BoolNull(), empty, "Empty egress rules"},
		{"a resolved list next to a configured egress_all is refused",
			types.BoolValue(false), types.ListUnknown(egressRuleObjectType()),
			types.BoolNull(), rules,
			types.BoolValue(false), rules, "Conflicting egress configuration"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plan := machineModel{EgressAll: tt.planAll, EgressRules: tt.planRules, NetworkID: types.StringValue("net_1")}
			cfg := machineModel{EgressAll: tt.cfgAll, EgressRules: tt.cfgRules}
			var diags diag.Diagnostics
			got := egressAtApply(context.Background(), plan, cfg, &diags)
			if !got.EgressAll.Equal(tt.wantAll) {
				t.Errorf("EgressAll = %v, want %v", got.EgressAll, tt.wantAll)
			}
			if !got.EgressRules.Equal(tt.wantRules) {
				t.Errorf("EgressRules = %v, want %v", got.EgressRules, tt.wantRules)
			}
			if tt.wantErr == "" {
				if diags.HasError() {
					t.Fatalf("unexpected diagnostics: %v", diags)
				}
				return
			}
			if !diags.HasError() {
				t.Fatalf("expected a %q diagnostic, got none", tt.wantErr)
			}
			if !strings.Contains(diags.Errors()[0].Summary(), tt.wantErr) {
				t.Fatalf("diagnostic = %q, want it to contain %q", diags.Errors()[0].Summary(), tt.wantErr)
			}
		})
	}
	// The rule the configuration resolved to is the one applied, not the
	// "everything out" default an unknown list would otherwise read as.
	plan := machineModel{
		EgressAll: types.BoolUnknown(), EgressRules: types.ListUnknown(egressRuleObjectType()),
		NetworkID: types.StringValue("net_1"),
	}
	var diags diag.Diagnostics
	got := egressAtApply(context.Background(), plan, machineModel{EgressRules: rules}, &diags)
	if diags.HasError() {
		t.Fatalf("egressAtApply: %v", diags)
	}
	policy := egressFromModel(context.Background(), got.EgressAll, got.EgressRules, &diags)
	if diags.HasError() {
		t.Fatalf("egressFromModel: %v", diags)
	}
	if policy == nil || len(policy.Rules) != 1 || policy.Rules[0].To != "0.0.0.0/0" {
		t.Fatalf("applied policy = %+v, want the configured rule", policy)
	}
}

// machineObjectValue is the resource-level value ModifyPlan reads: every
// attribute null except the ones given.
func machineObjectValue(t *testing.T, object tftypes.Object, attrs map[string]tftypes.Value) tftypes.Value {
	values := make(map[string]tftypes.Value, len(object.AttributeTypes))
	for name, attrType := range object.AttributeTypes {
		values[name] = tftypes.NewValue(attrType, nil)
	}
	for name, value := range attrs {
		values[name] = value
	}
	return tftypes.NewValue(object, values)
}

// An egress_all that is not known at plan, configured on its own, plans
// the rules as removed on a machine that holds them. The plan Terraform
// re-makes at apply knows the value and drops the rules; a plan that kept
// the prior ones would fail at apply as inconsistent. Rules configured next
// to it are left as configured, and an unknown rule list is left unknown.
func TestModifyPlanUnknownEgress(t *testing.T) {
	ctx := context.Background()
	rules := egressRuleList(t, rule("allow", "0.0.0.0/0", "tcp", []string{"80"}))
	rulesValue, err := rules.ToTerraformValue(ctx)
	if err != nil {
		t.Fatalf("rules value: %v", err)
	}
	unknown := func(v tftypes.Value) tftypes.Value { return tftypes.NewValue(v.Type(), tftypes.UnknownValue) }
	schemaResp := &resource.SchemaResponse{}
	(&machineResource{}).Schema(ctx, resource.SchemaRequest{}, schemaResp)
	schema := schemaResp.Schema
	object := schema.Type().TerraformType(ctx).(tftypes.Object)
	held := machineObjectValue(t, object, map[string]tftypes.Value{
		"id":           tftypes.NewValue(tftypes.String, "mch_1"),
		"egress_all":   tftypes.NewValue(tftypes.Bool, false),
		"egress_rules": rulesValue,
	})
	tests := []struct {
		name      string
		state     tftypes.Value
		proposed  tftypes.Value
		config    map[string]tftypes.Value
		wantAll   types.Bool
		wantRules types.List
	}{
		{"egress_all alone, on a machine that holds rules", held, held,
			map[string]tftypes.Value{"egress_all": tftypes.NewValue(tftypes.Bool, tftypes.UnknownValue)},
			types.BoolUnknown(), types.ListNull(egressRuleObjectType())},
		{"egress_all alone, on a new machine", tftypes.NewValue(object, nil),
			machineObjectValue(t, object, map[string]tftypes.Value{"egress_all": tftypes.NewValue(tftypes.Bool, tftypes.UnknownValue), "egress_rules": unknown(rulesValue)}),
			map[string]tftypes.Value{"egress_all": tftypes.NewValue(tftypes.Bool, tftypes.UnknownValue)},
			types.BoolUnknown(), types.ListNull(egressRuleObjectType())},
		{"rules next to it stay as configured", held, held,
			map[string]tftypes.Value{
				"egress_all":   tftypes.NewValue(tftypes.Bool, tftypes.UnknownValue),
				"egress_rules": rulesValue,
			},
			types.BoolUnknown(), rules},
		{"an unknown rule list on a machine that holds rules", held, held,
			map[string]tftypes.Value{"egress_rules": unknown(rulesValue)},
			types.BoolUnknown(), types.ListUnknown(egressRuleObjectType())},
		{"an unknown rule list on a machine that holds no rules", machineObjectValue(t, object, map[string]tftypes.Value{
			"id":         tftypes.NewValue(tftypes.String, "mch_1"),
			"egress_all": tftypes.NewValue(tftypes.Bool, true),
		}), machineObjectValue(t, object, map[string]tftypes.Value{
			"id":         tftypes.NewValue(tftypes.String, "mch_1"),
			"egress_all": tftypes.NewValue(tftypes.Bool, true),
		}),
			map[string]tftypes.Value{"egress_rules": unknown(rulesValue)},
			types.BoolUnknown(), types.ListUnknown(egressRuleObjectType())},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := machineObjectValue(t, object, tt.config)
			resp := &resource.ModifyPlanResponse{Plan: tfsdk.Plan{Raw: tt.proposed, Schema: schema}}
			(&machineResource{}).ModifyPlan(ctx, resource.ModifyPlanRequest{
				Config: tfsdk.Config{Raw: config, Schema: schema},
				Plan:   tfsdk.Plan{Raw: tt.proposed, Schema: schema},
				State:  tfsdk.State{Raw: tt.state, Schema: schema},
			}, resp)
			if resp.Diagnostics.HasError() {
				t.Fatalf("ModifyPlan: %v", resp.Diagnostics)
			}
			var plan machineModel
			resp.Diagnostics.Append(resp.Plan.Get(ctx, &plan)...)
			if !plan.EgressAll.Equal(tt.wantAll) {
				t.Errorf("egress_all = %v, want %v", plan.EgressAll, tt.wantAll)
			}
			if !plan.EgressRules.Equal(tt.wantRules) {
				t.Errorf("egress_rules = %v, want %v", plan.EgressRules, tt.wantRules)
			}
		})
	}
}

func TestEgressRuleObjectType(t *testing.T) {
	want := map[string]attr.Type{
		"action":   types.StringType,
		"to":       types.StringType,
		"protocol": types.StringType,
		"ports":    types.ListType{ElemType: types.StringType},
	}
	got := egressRuleObjectType().(types.ObjectType).AttrTypes
	if len(got) != len(want) {
		t.Fatalf("attr types = %v, want %v", got, want)
	}
	for k, v := range want {
		if !got[k].Equal(v) {
			t.Fatalf("attr %s = %v, want %v", k, got[k], v)
		}
	}
}

// egressNarrows decides whether the machine must be narrowed BEFORE it is
// started, resumed or woken, so its answer has to follow the rules'
// first-match semantics: a deny makes a set narrower, an added deny narrows
// a set whose allows are unchanged, and dropping a deny widens. The old
// implementation compared only allow-rule removals and answered the
// opposite in all three.
func TestEgressNarrowsDenySemantics(t *testing.T) {
	all := func(b bool) *bool { return &b }
	rule := func(action, to string) client.EgressRule {
		return client.EgressRule{Action: action, To: to}
	}
	tests := []struct {
		name   string
		before client.Egress
		after  client.Egress
		want   bool
	}{
		{
			name:   "allow-all to anything narrows",
			before: client.Egress{Everything: all(true)},
			after:  client.Egress{Rules: []client.EgressRule{rule("allow", "0.0.0.0/0")}},
			want:   true,
		},
		{
			name:   "anything to allow-all widens",
			before: client.Egress{Rules: []client.EgressRule{rule("allow", "10.0.0.0/8")}},
			after:  client.Egress{Everything: all(true)},
			want:   false,
		},
		{
			name:   "a new deny narrows even with the allows unchanged",
			before: client.Egress{Rules: []client.EgressRule{rule("allow", "0.0.0.0/0")}},
			after:  client.Egress{Rules: []client.EgressRule{rule("deny", "10.0.0.0/8"), rule("allow", "0.0.0.0/0")}},
			want:   true,
		},
		{
			name:   "dropping a deny widens",
			before: client.Egress{Rules: []client.EgressRule{rule("deny", "10.0.0.0/8"), rule("allow", "0.0.0.0/0")}},
			after:  client.Egress{Rules: []client.EgressRule{rule("allow", "0.0.0.0/0")}},
			want:   false,
		},
		{
			name:   "removing an allow with no deny on the block is not a narrowing",
			before: client.Egress{Rules: []client.EgressRule{rule("allow", "10.0.0.0/8"), rule("allow", "192.168.0.0/16")}},
			after:  client.Egress{Rules: []client.EgressRule{rule("allow", "192.168.0.0/16")}},
			// Unmatched traffic is let out: the block was reachable before
			// and is still reachable (no rule of the new set matches it).
			// The old allow-rule-removal test answered true and forced the
			// narrowing ordering on a change that took nothing away.
			want: false,
		},
		{
			name:   "a removed allow in front of a deny narrows",
			before: client.Egress{Rules: []client.EgressRule{rule("allow", "10.0.0.0/8"), rule("deny", "10.0.0.0/8")}},
			after:  client.Egress{Rules: []client.EgressRule{rule("deny", "10.0.0.0/8")}},
			// First match wins: before, the allow permitted the block; the
			// new set's first match is the deny.
			want: true,
		},
		{
			name:   "an earlier deny shadows a later allow for its block",
			before: client.Egress{Rules: []client.EgressRule{rule("allow", "10.0.0.0/8")}},
			after:  client.Egress{Rules: []client.EgressRule{rule("deny", "10.0.0.0/8"), rule("allow", "10.0.0.0/8")}},
			want:   true,
		},
		{
			name:   "same rules are not a narrowing",
			before: client.Egress{Rules: []client.EgressRule{rule("deny", "10.0.0.0/8"), rule("allow", "0.0.0.0/0")}},
			after:  client.Egress{Rules: []client.EgressRule{rule("deny", "10.0.0.0/8"), rule("allow", "0.0.0.0/0")}},
			want:   false,
		},
		{
			name:   "a block neither set names follows the implicit let-out",
			before: client.Egress{Rules: []client.EgressRule{rule("allow", "10.0.0.0/8")}},
			after:  client.Egress{Rules: []client.EgressRule{rule("allow", "10.0.0.0/8"), rule("deny", "172.16.0.0/12")}},
			want:   true, // the block was let out unmatched before; the new set denies it
		},
		{
			name:   "rules to deny-all narrows",
			before: client.Egress{Rules: []client.EgressRule{rule("allow", "10.0.0.0/8")}},
			after:  client.Egress{Everything: all(false)},
			// The deny-all policy names no blocks, so without this case the
			// loop below would read every packet as unmatched and let out:
			// a machine could be started with the old, wider policy.
			want: true,
		},
		{
			name:   "deny-all to anything widens",
			before: client.Egress{Everything: all(false)},
			after:  client.Egress{Rules: []client.EgressRule{rule("deny", "10.0.0.0/8")}},
			want:   false, // nothing was getting out; no policy permits less
		},
		{
			name:   "deny-all to deny-all is not a narrowing",
			before: client.Egress{Everything: all(false)},
			after:  client.Egress{Everything: all(false)},
			want:   false,
		},
		{
			name:   "allow-all to deny-all narrows",
			before: client.Egress{Everything: all(true)},
			after:  client.Egress{Everything: all(false)},
			want:   true,
		},
		{
			name:   "a wider block replaced by a subnet is not a narrowing by exact match",
			before: client.Egress{Rules: []client.EgressRule{rule("allow", "10.0.0.0/8")}},
			after:  client.Egress{Rules: []client.EgressRule{rule("allow", "10.1.0.0/16")}},
			// Block matching is the exact string: the two rules are
			// different blocks. The new set still PERMITS the /16 (its
			// first match is an allow), so under the per-block question
			// this is not a narrowing — the subnet IS reachable in both,
			// and the traffic between /8 and /16 was never named by the
			// first policy either (unmatched = let out in BOTH sets, so
			// nothing is taken away). A CIDR-aware comparison would answer
			// the same: 10.1/16 ⊂ 10/8 was reachable before and stays
			// reachable; 10.2.x was unmatched-let-out before and is
			// unmatched-let-out after (the /16 rule does not match it).
			want: false,
		},
		{
			name:   "a deny in front of the wider allow narrows its block",
			before: client.Egress{Rules: []client.EgressRule{rule("allow", "10.0.0.0/8")}},
			after:  client.Egress{Rules: []client.EgressRule{rule("deny", "10.1.0.0/16"), rule("allow", "10.0.0.0/8")}},
			// The /16 is a block only the new set names, and its first
			// match is the deny: it went from unmatched-let-out to denied,
			// which is a narrowing. The /8's first match is still its own
			// allow, so that block's question answers no change.
			want: true,
		},
		{
			name:   "same action different protocol on one block narrows",
			before: client.Egress{Rules: []client.EgressRule{rule("allow", "10.0.0.0/8")}},
			after:  client.Egress{Rules: []client.EgressRule{{Action: "allow", To: "10.0.0.0/8", Protocol: "tcp"}}},
			// blockAllows answers for the WHOLE block, protocol-blind: the
			// whole block reads as allowed in both, so this plans as no
			// narrowing by design — the doc comment says so, and the rules
			// RPC re-lands the policy before any start anyway. The
			// protocol cut is NOT the narrowing signal here.
			want: false,
		},
		{
			name:   "a deny on a specific protocol narrows its block",
			before: client.Egress{Rules: []client.EgressRule{rule("allow", "10.0.0.0/8")}},
			after:  client.Egress{Rules: []client.EgressRule{{Action: "deny", To: "10.0.0.0/8", Protocol: "udp"}}},
			// The block's first match in the new set is the deny: the
			// whole block reads as denied — conservative, but it IS a
			// narrowing (udp to the block is gone).
			want: true,
		},
		{
			name:   "a port-tightened allow is not a narrowing",
			before: client.Egress{Rules: []client.EgressRule{{Action: "allow", To: "10.0.0.0/8"}}},
			after:  client.Egress{Rules: []client.EgressRule{{Action: "allow", To: "10.0.0.0/8", Ports: []client.PortOrRange{{Port: 443}}}}},
			// blockAllows folds ports in conservatively: the block reads
			// allowed in both. The doc comment names this exact case — the
			// port cut lands via the rules RPC before any start.
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := egressNarrows(tt.before, tt.after); got != tt.want {
				t.Fatalf("egressNarrows = %v, want %v", got, tt.want)
			}
		})
	}
}
