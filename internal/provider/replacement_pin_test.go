package provider

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// guardPlanPrior is guardPlan with an explicit prior state: pass one plans a
// change against the replaced object, pass two is the re-plan Terraform core
// sends for the replacement (same configuration, null prior state).
func guardPlanPrior(t *testing.T, r resource.Resource, typeName string, prior, configured tftypes.Value) (tftypes.Value, *tfprotov6.PlanResourceChangeResponse) {
	t.Helper()
	ctx := context.Background()
	server := providerserver.NewProtocol6(guardProvider{resource: func() resource.Resource { return r }})()
	schemas, err := server.GetProviderSchema(ctx, &tfprotov6.GetProviderSchemaRequest{})
	if err != nil {
		t.Fatalf("GetProviderSchema: %v", err)
	}
	resourceSchema := schemas.ResourceSchemas[typeName]
	if resourceSchema == nil {
		t.Fatalf("%s schema is missing", typeName)
	}
	if _, err := server.ConfigureProvider(ctx, &tfprotov6.ConfigureProviderRequest{
		TerraformVersion: "1.9.0",
		Config:           secretStoreProtocolValue(t, schemas.Provider.ValueType(), tftypes.NewValue(schemas.Provider.ValueType(), nil)),
	}); err != nil {
		t.Fatalf("ConfigureProvider: %v", err)
	}
	typ := resourceSchema.ValueType()
	dynamic := secretStoreProtocolValue(t, typ, configured)
	plan, err := server.PlanResourceChange(ctx, &tfprotov6.PlanResourceChangeRequest{
		TypeName:         typeName,
		PriorState:       secretStoreProtocolValue(t, typ, prior),
		ProposedNewState: dynamic,
		Config:           dynamic,
	})
	if err != nil {
		t.Fatalf("PlanResourceChange: %v", err)
	}
	return secretStoreProtocolRaw(t, typ, plan.PlannedState), plan
}

// A replacement must not pin the replaced object's values: Terraform core
// re-plans a create with null prior state, and the plan modifiers must then
// produce a create-like plan — the cluster picks the omitted optional+
// computed attributes, the defaults apply — never the old object's address,
// port or target_port. Driven through the real PlanResourceChange pipeline.
func TestPublicPortReplacementDoesNotPinPriorValues(t *testing.T) {
	r := &publicPortResource{}
	sch := schemaOf(t, r)
	object := sch.Type().TerraformType(context.Background()).(tftypes.Object)

	nullAttrs := func() map[string]tftypes.Value {
		attrs := map[string]tftypes.Value{}
		for name, attrType := range object.AttributeTypes {
			attrs[name] = tftypes.NewValue(attrType, nil)
		}
		return attrs
	}

	priorAttrs := nullAttrs()
	priorAttrs["id"] = tftypes.NewValue(tftypes.String, "prt_1")
	priorAttrs["range"] = tftypes.NewValue(tftypes.String, "ports-a")
	priorAttrs["protocol"] = tftypes.NewValue(tftypes.String, "tcp")
	priorAttrs["address"] = tftypes.NewValue(tftypes.String, "192.0.2.5")
	priorAttrs["port"] = tftypes.NewValue(tftypes.Number, 12345)
	priorAttrs["machine_id"] = tftypes.NewValue(tftypes.String, "mch_1")
	priorAttrs["net"] = tftypes.NewValue(tftypes.String, "net0")
	priorAttrs["target_port"] = tftypes.NewValue(tftypes.Number, 8080)
	prior := tftypes.NewValue(object, priorAttrs)

	// The configuration keeps the port but renames the range — the
	// replacement trigger. Everything else stays omitted.
	cfgAttrs := nullAttrs()
	cfgAttrs["range"] = tftypes.NewValue(tftypes.String, "ports-b")
	cfgAttrs["machine_id"] = tftypes.NewValue(tftypes.String, "mch_1")
	cfg := tftypes.NewValue(object, cfgAttrs)

	// Pass one: the change is planned against the prior state — the
	// replacement must be planned.
	firstRaw, first := guardPlanPrior(t, r, "virtax_public_port", prior, cfg)
	if len(first.RequiresReplace) == 0 {
		t.Fatalf("changing the range planned no replacement")
	}
	_ = firstRaw

	// Pass two: what Terraform core sends for the replacement — same
	// configuration, null prior state. The plan must be create-like.
	empty := tftypes.NewValue(object, nil)
	plannedRaw, planResp := guardPlanPrior(t, r, "virtax_public_port", empty, cfg)
	if len(planResp.RequiresReplace) != 0 {
		t.Fatal("the replacement's own re-plan requires replace again")
	}
	var plan publicPortModel
	if diags := (tfsdk.Plan{Schema: sch, Raw: plannedRaw}).Get(context.Background(), &plan); diags.HasError() {
		t.Fatalf("plan decode: %v", diags)
	}
	if got := plan.Address.ValueString(); got == "192.0.2.5" {
		t.Errorf("replacement plan pins the prior address %q; the cluster must pick", got)
	}
	if got := plan.Port.ValueInt64(); got == 12345 {
		t.Errorf("replacement plan pins the prior port %d; the cluster must allocate", got)
	}
	if got := plan.TargetPort.ValueInt64(); got == 8080 {
		t.Errorf("replacement plan pins the prior target_port %d; the default 80 must apply", got)
	}
	if !plan.Address.IsUnknown() || !plan.Port.IsUnknown() {
		t.Errorf("replacement plan address/port = %v/%v, want unknown (the cluster picks both)", plan.Address, plan.Port)
	}
	if plan.Net.ValueString() != "net0" || plan.TargetPort.ValueInt64() != 80 {
		t.Errorf("replacement plan net/target_port = %q/%d, want the net0/80 defaults", plan.Net.ValueString(), plan.TargetPort.ValueInt64())
	}
}

// The replacement gate (machinePlansReplacement over ModifyPlan) must read
// only attributes that decide replacement. phase/on/ip_address are
// computed-only and unknown on a replacement's own create-like plan; a
// create-side validation reading them would read an unresolved value. The
// in-place resize with those attributes unknown plans cleanly.
func TestMachineReplacementPlansWithDerivedUnknowns(t *testing.T) {
	ctx := context.Background()
	resp, _ := modifyPlanReplacement(t, ctx,
		func(p *machineModel) {
			p.DiskID = types.StringValue("dsk_2") // replacement trigger
			p.Phase = types.StringUnknown()
			p.On = types.StringUnknown()
			p.IPAddress = types.StringUnknown()
		},
		nil, nil)
	if resp.Diagnostics.HasError() {
		t.Fatalf("replacement with unknown derived attributes errored: %v", resp.Diagnostics)
	}
}
