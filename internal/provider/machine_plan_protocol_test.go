package provider

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	frameworkprovider "github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

type frameworkMachineProvider struct{}

func (frameworkMachineProvider) Metadata(_ context.Context, _ frameworkprovider.MetadataRequest, resp *frameworkprovider.MetadataResponse) {
	resp.TypeName = "virtax"
}
func (frameworkMachineProvider) Schema(context.Context, frameworkprovider.SchemaRequest, *frameworkprovider.SchemaResponse) {
}
func (frameworkMachineProvider) Configure(context.Context, frameworkprovider.ConfigureRequest, *frameworkprovider.ConfigureResponse) {
}
func (frameworkMachineProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{NewMachineResource}
}
func (frameworkMachineProvider) DataSources(context.Context) []func() datasource.DataSource {
	return nil
}

func machineProtocolPlan(t *testing.T, configured map[string]tftypes.Value) machineModel {
	t.Helper()
	ctx := context.Background()
	server := providerserver.NewProtocol6(frameworkMachineProvider{})()
	schemas, err := server.GetProviderSchema(ctx, &tfprotov6.GetProviderSchemaRequest{})
	if err != nil {
		t.Fatalf("GetProviderSchema: %v", err)
	}
	secretStoreProtocolDiagnostics(t, "GetProviderSchema", schemas.Diagnostics)
	resourceSchema := schemas.ResourceSchemas["virtax_machine"]
	if resourceSchema == nil {
		t.Fatal("virtax_machine schema is missing")
	}
	if _, err := server.ConfigureProvider(ctx, &tfprotov6.ConfigureProviderRequest{
		TerraformVersion: "1.9.0",
		Config:           secretStoreProtocolValue(t, schemas.Provider.ValueType(), tftypes.NewValue(schemas.Provider.ValueType(), nil)),
	}); err != nil {
		t.Fatalf("ConfigureProvider: %v", err)
	}

	typ := resourceSchema.ValueType()
	object := typ.(tftypes.Object)
	attrs := make(map[string]tftypes.Value, len(object.AttributeTypes))
	for name, attrType := range object.AttributeTypes {
		attrs[name] = tftypes.NewValue(attrType, nil)
	}
	attrs["disk_id"] = tftypes.NewValue(tftypes.String, "dsk_1")
	for name, value := range configured {
		attrs[name] = value
	}
	raw := tftypes.NewValue(object, attrs)
	dynamic := secretStoreProtocolValue(t, typ, raw)
	plan, err := server.PlanResourceChange(ctx, &tfprotov6.PlanResourceChangeRequest{
		TypeName:         "virtax_machine",
		PriorState:       secretStoreProtocolValue(t, typ, tftypes.NewValue(object, nil)),
		ProposedNewState: dynamic,
		Config:           dynamic,
	})
	if err != nil {
		t.Fatalf("PlanResourceChange: %v", err)
	}
	secretStoreProtocolDiagnostics(t, "PlanResourceChange", plan.Diagnostics)
	state := tfsdk.State{Raw: secretStoreProtocolRaw(t, typ, plan.PlannedState), Schema: schemaOf(t, &machineResource{})}
	var planned machineModel
	if diags := state.Get(ctx, &planned); diags.HasError() {
		t.Fatalf("decode plan: %v", diags)
	}
	return planned
}

func TestMachineFrameworkCreateResolvesOnlyOmittedComputedValues(t *testing.T) {
	planned := machineProtocolPlan(t, nil)
	if !planned.Name.IsUnknown() || !planned.Labels.IsUnknown() || !planned.Tags.IsUnknown() {
		t.Fatalf("omitted description = %v/%v/%v, want unknown", planned.Name, planned.Labels, planned.Tags)
	}
	if planned.Kind.ValueString() != "oci" || planned.CPUs.ValueInt64() != 1 || planned.MemoryBytes.ValueInt64() != 1<<30 {
		t.Fatalf("direct boot defaults = %s/%d/%d", planned.Kind.ValueString(), planned.CPUs.ValueInt64(), planned.MemoryBytes.ValueInt64())
	}
	if planned.MaxCPUs.ValueInt64() != planned.CPUs.ValueInt64() || planned.MaxMemory.ValueInt64() != planned.MemoryBytes.ValueInt64() {
		t.Fatalf("omitted ceilings = %d/%d, want current size %d/%d", planned.MaxCPUs.ValueInt64(), planned.MaxMemory.ValueInt64(), planned.CPUs.ValueInt64(), planned.MemoryBytes.ValueInt64())
	}
	if !planned.Running.ValueBool() || !planned.EgressAll.ValueBool() || !planned.EgressRules.IsNull() {
		t.Fatalf("running/egress defaults = %v/%v/%v", planned.Running, planned.EgressAll, planned.EgressRules)
	}
}

func TestMachineFrameworkForkCreateLeavesInheritedValuesUnknown(t *testing.T) {
	planned := machineProtocolPlan(t, map[string]tftypes.Value{
		"point_id": tftypes.NewValue(tftypes.String, "pnt_1"),
	})
	for name, value := range map[string]interface{ IsUnknown() bool }{
		"name": planned.Name, "labels": planned.Labels, "tags": planned.Tags,
		"kind": planned.Kind, "cpus": planned.CPUs, "memory_bytes": planned.MemoryBytes,
		"max_cpus": planned.MaxCPUs, "max_memory_bytes": planned.MaxMemory,
	} {
		if !value.IsUnknown() {
			t.Errorf("%s = %v, want unknown for an omitted fork value", name, value)
		}
	}
}

func TestMachineFrameworkCreateKeepsConfiguredValuesUnknown(t *testing.T) {
	unknownString := tftypes.NewValue(tftypes.String, tftypes.UnknownValue)
	unknownNumber := tftypes.NewValue(tftypes.Number, tftypes.UnknownValue)
	planned := machineProtocolPlan(t, map[string]tftypes.Value{
		"name":             unknownString,
		"labels":           tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, tftypes.UnknownValue),
		"tags":             tftypes.NewValue(tftypes.List{ElementType: tftypes.String}, tftypes.UnknownValue),
		"max_cpus":         unknownNumber,
		"max_memory_bytes": unknownNumber,
	})
	for name, value := range map[string]interface{ IsUnknown() bool }{
		"name": planned.Name, "labels": planned.Labels, "tags": planned.Tags,
		"max_cpus": planned.MaxCPUs, "max_memory_bytes": planned.MaxMemory,
	} {
		if !value.IsUnknown() {
			t.Errorf("%s = %v, want unknown", name, value)
		}
	}
	if planned.Kind.Equal(types.StringUnknown()) || planned.CPUs.IsUnknown() || planned.MemoryBytes.IsUnknown() {
		t.Fatal("unrelated omitted boot defaults must still resolve")
	}
}
