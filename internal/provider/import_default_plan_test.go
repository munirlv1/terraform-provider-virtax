package provider

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/path"
	frameworkprovider "github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// The import-safe defaults (host mode/port, public_port
// protocol/net/target_port, disk/point pinned, machine running) are wiring in
// five schemas. These tests drive the real plan pipeline — schema defaults,
// MarkComputedNilsAsUnknown, then the plan modifiers — so the wiring itself is
// what is proven, for both cases it must hold:
//
//   - a new resource with the attribute omitted plans the documented default;
//   - an existing/imported resource with the attribute omitted keeps the
//     value state holds (the cluster's), planning no replacement for it.

type frameworkDefaultsProvider struct{}

func (frameworkDefaultsProvider) Metadata(_ context.Context, _ frameworkprovider.MetadataRequest, resp *frameworkprovider.MetadataResponse) {
	resp.TypeName = "virtax"
}
func (frameworkDefaultsProvider) Schema(context.Context, frameworkprovider.SchemaRequest, *frameworkprovider.SchemaResponse) {
}
func (frameworkDefaultsProvider) Configure(context.Context, frameworkprovider.ConfigureRequest, *frameworkprovider.ConfigureResponse) {
}
func (frameworkDefaultsProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{
		NewHostResource, NewPublicPortResource, NewDiskResource, NewPointResource, NewMachineResource,
	}
}
func (frameworkDefaultsProvider) DataSources(context.Context) []func() datasource.DataSource {
	return nil
}

// defaultsProtocolPlan plans one resource through the protocol server. prior
// and config name attribute overrides on an otherwise all-null object.
func defaultsProtocolPlan(t *testing.T, typeName string, prior, config map[string]tftypes.Value) (tftypes.Value, path.Paths) {
	t.Helper()
	ctx := context.Background()
	server := providerserver.NewProtocol6(frameworkDefaultsProvider{})()
	schemas, err := server.GetProviderSchema(ctx, &tfprotov6.GetProviderSchemaRequest{})
	if err != nil {
		t.Fatalf("GetProviderSchema: %v", err)
	}
	secretStoreProtocolDiagnostics(t, "GetProviderSchema", schemas.Diagnostics)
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
	build := func(overrides map[string]tftypes.Value) tftypes.Value {
		object := typ.(tftypes.Object)
		attrs := make(map[string]tftypes.Value, len(object.AttributeTypes))
		for name, attrType := range object.AttributeTypes {
			attrs[name] = tftypes.NewValue(attrType, nil)
		}
		for name, value := range overrides {
			attrs[name] = value
		}
		return tftypes.NewValue(object, attrs)
	}
	configValue := secretStoreProtocolValue(t, typ, build(config))
	priorValue := secretStoreProtocolValue(t, typ, build(prior))
	if prior == nil {
		priorValue = secretStoreProtocolValue(t, typ, tftypes.NewValue(typ.(tftypes.Object), nil))
	}
	plan, err := server.PlanResourceChange(ctx, &tfprotov6.PlanResourceChangeRequest{
		TypeName:         typeName,
		PriorState:       priorValue,
		ProposedNewState: configValue,
		Config:           configValue,
	})
	if err != nil {
		t.Fatalf("PlanResourceChange: %v", err)
	}
	secretStoreProtocolDiagnostics(t, "PlanResourceChange", plan.Diagnostics)
	raw := secretStoreProtocolRaw(t, typ, plan.PlannedState)
	replace := path.Paths{}
	for _, p := range plan.RequiresReplace {
		if steps := p.Steps(); len(steps) == 1 {
			name, _ := steps[0].(tftypes.AttributeName)
			replace.Append(path.Root(string(name)))
		}
	}
	return raw, replace
}

// planAttr reads one top-level attribute of a planned object.
func planAttr(t *testing.T, plan tftypes.Value, name string) tftypes.Value {
	t.Helper()
	out, rest, err := tftypes.WalkAttributePath(plan, tftypes.NewAttributePath().WithAttributeName(name))
	if err != nil {
		t.Fatalf("plan attribute %s: %v (remaining %s)", name, err, rest)
	}
	value, ok := out.(tftypes.Value)
	if !ok {
		t.Fatalf("plan attribute %s is %T, want a value", name, out)
	}
	return value
}

func strVal(s string) tftypes.Value { return tftypes.NewValue(tftypes.String, s) }
func numVal(n int64) tftypes.Value  { return tftypes.NewValue(tftypes.Number, n) }
func boolVal(b bool) tftypes.Value  { return tftypes.NewValue(tftypes.Bool, b) }

// Every resource keeps the cluster's value when the attribute is omitted on
// an existing (imported) resource, and plans no replacement for it.
func TestPlanImportOmitKeepsClusterValues(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		typeName string
		prior    map[string]tftypes.Value
		attr     string
		want     tftypes.Value
	}{
		{"host mode", "virtax_host", map[string]tftypes.Value{"mode": strVal("tls")}, "mode", strVal("tls")},
		{"host port", "virtax_host", map[string]tftypes.Value{"port": numVal(8080)}, "port", numVal(8080)},
		{"public_port protocol", "virtax_public_port", map[string]tftypes.Value{"protocol": strVal("udp")}, "protocol", strVal("udp")},
		{"public_port net", "virtax_public_port", map[string]tftypes.Value{"net": strVal("net1")}, "net", strVal("net1")},
		{"public_port target_port", "virtax_public_port", map[string]tftypes.Value{"target_port": numVal(8080)}, "target_port", numVal(8080)},
		{"disk pinned", "virtax_disk", map[string]tftypes.Value{"pinned": boolVal(true)}, "pinned", boolVal(true)},
		{"point pinned", "virtax_point", map[string]tftypes.Value{"pinned": boolVal(true)}, "pinned", boolVal(true)},
		{"machine running", "virtax_machine", map[string]tftypes.Value{"running": boolVal(false)}, "running", boolVal(false)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			plan, replace := defaultsProtocolPlan(t, tt.typeName, tt.prior, nil)
			if got := planAttr(t, plan, tt.attr); !got.Equal(tt.want) {
				t.Fatalf("plan %s = %v, want the state value %v", tt.attr, got, tt.want)
			}
			for _, p := range replace {
				if p.String() == path.Root(tt.attr).String() {
					t.Fatalf("plan replaces %s for an omitted attribute, want an in-place keep", tt.attr)
				}
			}
		})
	}
}

// The same omission on a new resource plans the documented default.
func TestPlanNewResourceDefaults(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		typeName string
		attr     string
		want     tftypes.Value
	}{
		{"host mode", "virtax_host", "mode", strVal("http")},
		{"host port", "virtax_host", "port", numVal(80)},
		{"public_port protocol", "virtax_public_port", "protocol", strVal("tcp")},
		{"public_port net", "virtax_public_port", "net", strVal("net0")},
		{"public_port target_port", "virtax_public_port", "target_port", numVal(80)},
		{"disk pinned", "virtax_disk", "pinned", boolVal(false)},
		{"point pinned", "virtax_point", "pinned", boolVal(false)},
		{"machine running", "virtax_machine", "running", boolVal(true)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			plan, _ := defaultsProtocolPlan(t, tt.typeName, nil, nil)
			if got := planAttr(t, plan, tt.attr); !got.Equal(tt.want) {
				t.Fatalf("new-resource plan %s = %v, want the default %v", tt.attr, got, tt.want)
			}
		})
	}
}
