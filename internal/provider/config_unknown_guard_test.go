package provider

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	frameworkprovider "github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

// The unresolved-create guards must tell a CONFIGURED unknown from an unknown
// an omitted optional+computed attribute plans. A config-null attribute is
// the cluster's choice (omit it on create, read the answer back); a
// config-unknown attribute is a value the configuration names that Terraform
// has not resolved yet (refuse before the RPC, a zero value would lie).
// The plan alone cannot tell the two apart — only the config can.

// guardCallClient records every mutating call; the guards under test must
// produce none, and the happy paths exactly the create call.
type guardCallClient struct {
	client.Client
	calls []string
}

func (c *guardCallClient) record(name string) { c.calls = append(c.calls, name) }

func (c *guardCallClient) AllocatePort(_ context.Context, spec client.PublicPortSpec) (*client.PublicPort, error) {
	c.record("AllocatePort")
	addr := spec.Address
	if addr == "" {
		addr = "192.0.2.1"
	}
	port := spec.Port
	if port == 0 {
		port = 22022
	}
	out := &client.PublicPort{ID: "prt_1", Range: spec.Range, Protocol: spec.Protocol, Address: addr, Port: port}
	if spec.Target != nil {
		out.Target = &client.PortTarget{MachineID: spec.Target.MachineID, Net: spec.Target.Net, Port: spec.Target.Port}
	}
	return out, nil
}

func (c *guardCallClient) AuthorizeSSHKey(_ context.Context, gateway, key string, users []string, d client.Described) (*client.SSHKey, error) {
	c.record("AuthorizeSSHKey")
	name := ""
	if d.Name != nil {
		name = *d.Name
	}
	return &client.SSHKey{ID: "shk_1", Gateway: gateway, Key: key, Users: users, Name: name}, nil
}

type guardProvider struct{ resource func() resource.Resource }

func (p guardProvider) Metadata(_ context.Context, _ frameworkprovider.MetadataRequest, resp *frameworkprovider.MetadataResponse) {
	resp.TypeName = "virtax"
}
func (p guardProvider) Schema(context.Context, frameworkprovider.SchemaRequest, *frameworkprovider.SchemaResponse) {
}
func (p guardProvider) Configure(context.Context, frameworkprovider.ConfigureRequest, *frameworkprovider.ConfigureResponse) {
}
func (p guardProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{p.resource}
}
func (p guardProvider) DataSources(context.Context) []func() datasource.DataSource {
	return nil
}

// guardPlan runs the real PlanResourceChange pipeline for one resource with
// the given configured attributes, the way Terraform would produce the plan
// for an apply. Returns the planned model.
func guardPlan(t *testing.T, r resource.Resource, typeName string, configured map[string]tftypes.Value) tftypes.Value {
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
	object := typ.(tftypes.Object)
	attrs := make(map[string]tftypes.Value, len(object.AttributeTypes))
	for name, attrType := range object.AttributeTypes {
		attrs[name] = tftypes.NewValue(attrType, nil)
	}
	for name, value := range configured {
		attrs[name] = value
	}
	raw := tftypes.NewValue(object, attrs)
	dynamic := secretStoreProtocolValue(t, typ, raw)
	plan, err := server.PlanResourceChange(ctx, &tfprotov6.PlanResourceChangeRequest{
		TypeName:         typeName,
		PriorState:       secretStoreProtocolValue(t, typ, tftypes.NewValue(object, nil)),
		ProposedNewState: dynamic,
		Config:           dynamic,
	})
	if err != nil {
		t.Fatalf("PlanResourceChange: %v", err)
	}
	secretStoreProtocolDiagnostics(t, "PlanResourceChange", plan.Diagnostics)
	return secretStoreProtocolRaw(t, typ, plan.PlannedState)
}

// guardCreate drives Create with the planned value as the plan and the
// configuration's own raw value as the config: an omitted attribute is null
// in the config and unknown in the plan, which is exactly the distinction
// the guards under test must make.
func guardCreate(t *testing.T, r resource.Resource, c client.Client, typeName string, configured map[string]tftypes.Value, plannedRaw tftypes.Value) *resource.CreateResponse {
	t.Helper()
	ctx := context.Background()
	sch := schemaOf(t, r)
	configure(t, r, c)
	object := sch.Type().TerraformType(ctx).(tftypes.Object)
	attrs := make(map[string]tftypes.Value, len(object.AttributeTypes))
	for name, attrType := range object.AttributeTypes {
		attrs[name] = tftypes.NewValue(attrType, nil)
	}
	for name, value := range configured {
		attrs[name] = value
	}
	configRaw := tftypes.NewValue(object, attrs)
	resp := &resource.CreateResponse{State: tfsdk.State{
		Schema: sch,
		Raw:    tftypes.NewValue(sch.Type().TerraformType(ctx), nil),
	}}
	r.Create(ctx, resource.CreateRequest{
		Config: tfsdk.Config{Schema: sch, Raw: configRaw},
		Plan:   tfsdk.Plan{Schema: sch, Raw: plannedRaw},
	}, resp)
	return resp
}

func guardPublicPortConfigured() map[string]tftypes.Value {
	return map[string]tftypes.Value{
		"range":      tftypes.NewValue(tftypes.String, "ports"),
		"protocol":   tftypes.NewValue(tftypes.String, "tcp"),
		"machine_id": tftypes.NewValue(tftypes.String, "mch_1"),
	}
}

func guardSSHKeyConfigured() map[string]tftypes.Value {
	return map[string]tftypes.Value{
		"gateway_id": tftypes.NewValue(tftypes.String, "gtw_1"),
		"public_key": tftypes.NewValue(tftypes.String, "ssh-ed25519 AAAA guard-test"),
	}
}

func unknownOf(t *testing.T, raw tftypes.Value, name string, object tftypes.Object) tftypes.Value {
	t.Helper()
	if _, ok := object.AttributeTypes[name]; !ok {
		t.Fatalf("attribute %s is not in the schema", name)
	}
	return tftypes.NewValue(object.AttributeTypes[name], tftypes.UnknownValue)
}

// Omitted optional+computed attributes plan unknown on a create and must be
// sent as the cluster's choice: the create goes through, with the read-back
// filling state.
func TestCreateOmittedComputedUnknownsRun(t *testing.T) {
	ctx := context.Background()

	t.Run("public_port address/port create omitted", func(t *testing.T) {
		r := &publicPortResource{}
		plannedRaw := guardPlan(t, r, "virtax_public_port", guardPublicPortConfigured())
		// Sanity: the framework really plans the omitted optional+computed
		// attributes unknown on a create.
		var plan publicPortModel
		sch := schemaOf(t, r)
		if diags := (tfsdk.Plan{Schema: sch, Raw: plannedRaw}).Get(ctx, &plan); diags.HasError() {
			t.Fatalf("plan decode: %v", diags)
		}
		if !plan.Address.IsUnknown() || !plan.Port.IsUnknown() {
			t.Fatalf("address/port planned %v/%v, want unknown", plan.Address, plan.Port)
		}
		stub := &guardCallClient{}
		resp := guardCreate(t, r, stub, "virtax_public_port", guardPublicPortConfigured(), plannedRaw)
		if resp.Diagnostics.HasError() {
			t.Fatalf("omitted computed unknowns were refused: %v", resp.Diagnostics)
		}
		if len(stub.calls) != 1 || stub.calls[0] != "AllocatePort" {
			t.Fatalf("calls = %v, want exactly AllocatePort", stub.calls)
		}
		var got publicPortModel
		if diags := resp.State.Get(ctx, &got); diags.HasError() {
			t.Fatalf("state: %v", diags)
		}
		// The read-back fills what the cluster picked.
		if got.Address.ValueString() != "192.0.2.1" || got.Port.ValueInt64() != 22022 {
			t.Fatalf("address/port = %q/%d, want the stub's picks", got.Address.ValueString(), got.Port.ValueInt64())
		}
		// The omitted net/target_port rode along as the schema defaults.
		if got.Net.ValueString() != "net0" || got.TargetPort.ValueInt64() != 80 {
			t.Fatalf("net/target_port = %q/%d, want net0/80", got.Net.ValueString(), got.TargetPort.ValueInt64())
		}
	})

	t.Run("ssh_key users/name omitted", func(t *testing.T) {
		r := &sshKeyResource{}
		plannedRaw := guardPlan(t, r, "virtax_ssh_key", guardSSHKeyConfigured())
		var plan sshKeyModel
		sch := schemaOf(t, r)
		if diags := (tfsdk.Plan{Schema: sch, Raw: plannedRaw}).Get(ctx, &plan); diags.HasError() {
			t.Fatalf("plan decode: %v", diags)
		}
		if !plan.Users.IsUnknown() || !plan.Name.IsUnknown() {
			t.Fatalf("users/name planned %v/%v, want unknown", plan.Users, plan.Name)
		}
		stub := &guardCallClient{}
		resp := guardCreate(t, r, stub, "virtax_ssh_key", guardSSHKeyConfigured(), plannedRaw)
		if resp.Diagnostics.HasError() {
			t.Fatalf("omitted computed unknowns were refused: %v", resp.Diagnostics)
		}
		if len(stub.calls) != 1 || stub.calls[0] != "AuthorizeSSHKey" {
			t.Fatalf("calls = %v, want exactly AuthorizeSSHKey", stub.calls)
		}
		var got sshKeyModel
		if diags := resp.State.Get(ctx, &got); diags.HasError() {
			t.Fatalf("state: %v", diags)
		}
		if !got.Users.IsNull() || !got.Name.IsNull() {
			t.Fatalf("users/name = %v/%v, want the cluster's no-users/no-name nulls", got.Users, got.Name)
		}
	})
}

// A CONFIGURED unknown is a value the configuration names that the plan has
// not resolved: the create must refuse it before any RPC, never send its
// zero value.
func TestCreateConfiguredUnknownsRefusedBeforeRPC(t *testing.T) {
	t.Run("public_port configured unknowns", func(t *testing.T) {
		for _, name := range []string{"address", "port", "net", "target_port", "machine_id"} {
			t.Run(name, func(t *testing.T) {
				r := &publicPortResource{}
				configured := guardPublicPortConfigured()
				typ := schemaOf(t, r).Type().TerraformType(context.Background()).(tftypes.Object)
				configured[name] = unknownOf(t, tftypes.NewValue(typ, nil), name, typ)
				plannedRaw := guardPlan(t, r, "virtax_public_port", configured)
				// The plan is what a real apply would hold: Terraform passes
				// an unresolved configured value through as unknown.
				stub := &guardCallClient{}
				resp := guardCreate(t, r, stub, "virtax_public_port", configured, plannedRaw)
				if !resp.Diagnostics.HasError() {
					t.Fatal("a configured unknown was accepted")
				}
				if got := resp.Diagnostics.Errors()[0].Summary(); got != "Unresolved create value" {
					t.Fatalf("summary = %q, want Unresolved create value", got)
				}
				if len(stub.calls) != 0 {
					t.Fatalf("RPCs for a configured unknown: %v", stub.calls)
				}
			})
		}
	})

	t.Run("ssh_key configured unknowns", func(t *testing.T) {
		for _, name := range []string{"name", "users"} {
			t.Run(name, func(t *testing.T) {
				r := &sshKeyResource{}
				configured := guardSSHKeyConfigured()
				typ := schemaOf(t, r).Type().TerraformType(context.Background()).(tftypes.Object)
				configured[name] = unknownOf(t, tftypes.NewValue(typ, nil), name, typ)
				plannedRaw := guardPlan(t, r, "virtax_ssh_key", configured)
				stub := &guardCallClient{}
				resp := guardCreate(t, r, stub, "virtax_ssh_key", configured, plannedRaw)
				if !resp.Diagnostics.HasError() {
					t.Fatal("a configured unknown was accepted")
				}
				if got := resp.Diagnostics.Errors()[0].Summary(); got != "Authorize SSH key failed" {
					t.Fatalf("summary = %q, want Authorize SSH key failed", got)
				}
				if len(stub.calls) != 0 {
					t.Fatalf("RPCs for a configured unknown: %v", stub.calls)
				}
				if detail := resp.Diagnostics.Errors()[0].Detail(); !strings.Contains(detail, "no key was sent") {
					t.Fatalf("detail = %q, want the no-RPC promise", detail)
				}
			})
		}
	})
}
