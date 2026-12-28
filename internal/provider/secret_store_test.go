package provider

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	frameworkprovider "github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

func secretStoreTestSchema(t *testing.T) schema.Schema {
	t.Helper()
	resp := &resource.SchemaResponse{}
	(&secretStoreResource{}).Schema(context.Background(), resource.SchemaRequest{}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("schema: %v", resp.Diagnostics)
	}
	return resp.Schema
}

func secretStoreTestValue(t *testing.T, sch schema.Schema, secrets, names tftypes.Value) tftypes.Value {
	t.Helper()
	ctx := context.Background()
	object := sch.Type().TerraformType(ctx).(tftypes.Object)
	values := map[string]tftypes.Value{}
	for name, typ := range object.AttributeTypes {
		values[name] = tftypes.NewValue(typ, nil)
	}
	values["id"] = tftypes.NewValue(tftypes.String, "st_1")
	values["name"] = tftypes.NewValue(tftypes.String, "old")
	values["secrets"] = secrets
	values["secret_names"] = names
	return tftypes.NewValue(object, values)
}

func secretStoreTestMap(values map[string]string) tftypes.Value {
	elements := make(map[string]tftypes.Value, len(values))
	for name, value := range values {
		elements[name] = tftypes.NewValue(tftypes.String, value)
	}
	return tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, elements)
}

func secretStoreTestNames(names ...string) tftypes.Value {
	elements := make([]tftypes.Value, len(names))
	for i, name := range names {
		elements[i] = tftypes.NewValue(tftypes.String, name)
	}
	return tftypes.NewValue(tftypes.List{ElementType: tftypes.String}, elements)
}

func TestSecretStoreModifyPlan(t *testing.T) {
	ctx := context.Background()
	sch := secretStoreTestSchema(t)
	unknownNames := tftypes.NewValue(tftypes.List{ElementType: tftypes.String}, tftypes.UnknownValue)
	unknownSecrets := tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, tftypes.UnknownValue)
	nullSecrets := tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, nil)
	tests := []struct {
		name          string
		config        map[string]string
		stateSecrets  tftypes.Value
		stateNames    tftypes.Value
		planNames     tftypes.Value
		wantUnknown   bool
		wantSameNames bool
		wantNames     []string
	}{
		{name: "addition", config: map[string]string{"OLD": "old", "NEW": "new"}, stateSecrets: secretStoreTestMap(map[string]string{"OLD": "old"}), stateNames: secretStoreTestNames("OLD"), planNames: secretStoreTestNames("OLD"), wantUnknown: true},
		{name: "deletion", config: map[string]string{}, stateSecrets: secretStoreTestMap(map[string]string{"OLD": "old"}), stateNames: secretStoreTestNames("OLD"), planNames: secretStoreTestNames("OLD"), wantUnknown: true},
		{name: "rename", config: map[string]string{"NEW": "new"}, stateSecrets: secretStoreTestMap(map[string]string{"OLD": "old"}), stateNames: secretStoreTestNames("OLD"), planNames: secretStoreTestNames("OLD"), wantUnknown: true},
		{name: "remote extra", config: map[string]string{"OLD": "old"}, stateSecrets: secretStoreTestMap(map[string]string{"OLD": "old"}), stateNames: secretStoreTestNames("OLD", "EXTRA"), planNames: secretStoreTestNames("OLD", "EXTRA"), wantUnknown: true},
		{name: "remote duplicate", config: map[string]string{"OLD": "old"}, stateSecrets: secretStoreTestMap(map[string]string{"OLD": "old"}), stateNames: secretStoreTestNames("OLD", "OLD"), planNames: secretStoreTestNames("OLD", "OLD"), wantUnknown: true},
		{name: "remote missing", config: map[string]string{"OLD": "old", "NEW": "new"}, stateSecrets: secretStoreTestMap(map[string]string{"OLD": "old", "NEW": "new"}), stateNames: secretStoreTestNames("OLD"), planNames: secretStoreTestNames("OLD"), wantUnknown: true},
		{name: "all deleted remotely", config: map[string]string{"OLD": "old"}, stateSecrets: secretStoreTestMap(map[string]string{"OLD": "old"}), stateNames: secretStoreTestNames(), planNames: secretStoreTestNames(), wantUnknown: true},
		{name: "all deleted remotely null names", config: map[string]string{"OLD": "old"}, stateSecrets: secretStoreTestMap(map[string]string{"OLD": "old"}), stateNames: secretStoreTestNamesValue(nil), planNames: secretStoreTestNamesValue(nil), wantUnknown: true},
		{name: "same key rotation", config: map[string]string{"OLD": "new"}, stateSecrets: secretStoreTestMap(map[string]string{"OLD": "old"}), stateNames: secretStoreTestNames("OLD"), planNames: unknownNames, wantNames: []string{"OLD"}},
		{name: "stable unsorted names canonicalized", config: map[string]string{"Z": "new", "A": "new"}, stateSecrets: secretStoreTestMap(map[string]string{"Z": "old", "A": "old"}), stateNames: secretStoreTestNames("Z", "A"), planNames: unknownNames, wantNames: []string{"A", "Z"}},
		{name: "stable empty store", config: map[string]string{}, stateSecrets: secretStoreTestMap(map[string]string{}), stateNames: secretStoreTestNamesValue(nil), planNames: unknownNames, wantNames: []string{}},
		{name: "no drift", config: map[string]string{"OLD": "old"}, stateSecrets: secretStoreTestMap(map[string]string{"OLD": "old"}), stateNames: secretStoreTestNames("OLD"), planNames: secretStoreTestNames("OLD"), wantSameNames: true},
		{name: "null names and empty config", config: map[string]string{}, stateSecrets: secretStoreTestMap(map[string]string{}), stateNames: secretStoreTestNamesValue(nil), planNames: secretStoreTestNamesValue(nil), wantSameNames: true},
		{name: "unknown names excluded", config: map[string]string{"OLD": "old"}, stateSecrets: secretStoreTestMap(map[string]string{"OLD": "old"}), stateNames: unknownNames, planNames: unknownNames, wantUnknown: true},
		{name: "unknown config stays unknown", config: nil, stateSecrets: secretStoreTestMap(map[string]string{"OLD": "old"}), stateNames: secretStoreTestNames("EXTRA"), planNames: secretStoreTestNames("EXTRA"), wantUnknown: true},
		{name: "unknown prior secrets excluded", config: map[string]string{"OLD": "old"}, stateSecrets: unknownSecrets, stateNames: secretStoreTestNames("OLD"), planNames: unknownNames, wantUnknown: true},
		{name: "import shaped null prior secrets", config: map[string]string{"NEW": "new"}, stateSecrets: nullSecrets, stateNames: secretStoreTestNames("OLD"), planNames: secretStoreTestNames("OLD"), wantUnknown: true},
		{name: "import shaped matching names", config: map[string]string{"OLD": "old"}, stateSecrets: nullSecrets, stateNames: secretStoreTestNames("OLD"), planNames: secretStoreTestNames("OLD"), wantUnknown: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			configSecrets := secretStoreTestMap(tt.config)
			if tt.name == "unknown config stays unknown" {
				configSecrets = unknownSecrets
			}
			config := secretStoreTestValue(t, sch, configSecrets, tftypes.NewValue(tftypes.List{ElementType: tftypes.String}, nil))
			state := secretStoreTestValue(t, sch, tt.stateSecrets, tt.stateNames)
			proposed := secretStoreTestValue(t, sch, configSecrets, tt.planNames)
			resp := &resource.ModifyPlanResponse{Plan: tfsdk.Plan{Raw: proposed, Schema: sch}}
			(&secretStoreResource{}).ModifyPlan(ctx, resource.ModifyPlanRequest{
				Config: tfsdk.Config{Raw: config, Schema: sch},
				State:  tfsdk.State{Raw: state, Schema: sch},
				Plan:   tfsdk.Plan{Raw: proposed, Schema: sch},
			}, resp)
			if resp.Diagnostics.HasError() {
				t.Fatalf("ModifyPlan: %v", resp.Diagnostics)
			}
			var plan secretStoreModel
			resp.Diagnostics.Append(resp.Plan.Get(ctx, &plan)...)
			if resp.Diagnostics.HasError() {
				t.Fatalf("read plan: %v", resp.Diagnostics)
			}
			if tt.wantUnknown && !plan.Names.IsUnknown() {
				t.Fatalf("secret_names = %v, want unknown", plan.Names)
			}
			if tt.wantSameNames && !resp.Plan.Raw.Equal(proposed) {
				t.Fatalf("plan changed without drift: %v", plan.Names)
			}
			if tt.wantNames != nil {
				want := listValue(tt.wantNames)
				if !plan.Names.Equal(want) {
					t.Fatalf("secret_names = %v, want canonical %v", plan.Names, want)
				}
			}
		})
	}

	for _, tt := range []struct {
		name        string
		plan, state tftypes.Value
	}{
		{name: "create", plan: secretStoreTestValue(t, sch, secretStoreTestMap(map[string]string{"NEW": "new"}), unknownNames), state: tftypes.NewValue(sch.Type().TerraformType(ctx), nil)},
		{name: "destroy", plan: tftypes.NewValue(sch.Type().TerraformType(ctx), nil), state: secretStoreTestValue(t, sch, secretStoreTestMap(map[string]string{"OLD": "old"}), secretStoreTestNames("OLD"))},
	} {
		t.Run(tt.name, func(t *testing.T) {
			resp := &resource.ModifyPlanResponse{Plan: tfsdk.Plan{Raw: tt.plan, Schema: sch}}
			(&secretStoreResource{}).ModifyPlan(ctx, resource.ModifyPlanRequest{
				Config: tfsdk.Config{Raw: tt.plan, Schema: sch},
				Plan:   tfsdk.Plan{Raw: tt.plan, Schema: sch},
				State:  tfsdk.State{Raw: tt.state, Schema: sch},
			}, resp)
			if resp.Diagnostics.HasError() || !resp.Plan.Raw.Equal(tt.plan) {
				t.Fatalf("ModifyPlan changed %s: %v", tt.name, resp.Diagnostics)
			}
		})
	}
}

// recordingSecretStoreClient supplies the two Update RPCs; the embedded
// interface keeps this stub limited to the calls under test.
type recordingSecretStoreClient struct {
	client.Client
	updated *client.SecretStore
	fresh   *client.SecretStore
	readErr error
	setErr  error
	calls   int
	reads   int
	store   string
	values  map[string][]byte
}

func (c *recordingSecretStoreClient) UpdateSecretStore(context.Context, string, client.Described) (*client.SecretStore, error) {
	return c.updated, nil
}

func (c *recordingSecretStoreClient) SetAllSecrets(_ context.Context, store string, values map[string][]byte) (*client.SecretStore, error) {
	c.calls++
	c.store = store
	c.values = values
	if c.setErr != nil {
		return nil, c.setErr
	}
	return c.updated, nil
}

func (c *recordingSecretStoreClient) GetSecretStore(context.Context, string) (*client.SecretStore, error) {
	c.reads++
	return c.fresh, c.readErr
}

func secretStoreTestModel(secrets map[string]string, names []string) secretStoreModel {
	secretValues := make(map[string]attr.Value, len(secrets))
	for name, value := range secrets {
		secretValues[name] = types.StringValue(value)
	}
	nameValues := make([]attr.Value, len(names))
	for i, name := range names {
		nameValues[i] = types.StringValue(name)
	}
	return secretStoreModel{
		ID:      types.StringValue("st_1"),
		Secrets: types.MapValueMust(types.StringType, secretValues),
		Names:   types.ListValueMust(types.StringType, nameValues),
		describedModel: describedModel{
			Name:   types.StringValue("new"),
			Labels: types.MapNull(types.StringType),
			Tags:   types.ListNull(types.StringType),
		},
	}
}

func secretStoreTestNamesValue(names []string) tftypes.Value {
	if names == nil {
		return tftypes.NewValue(tftypes.List{ElementType: tftypes.String}, nil)
	}
	return secretStoreTestNames(names...)
}

func secretStoreTestRaw(t *testing.T, sch schema.Schema, model secretStoreModel) tftypes.Value {
	t.Helper()
	state := tfsdk.State{Schema: sch}
	if diags := state.Set(context.Background(), model); diags.HasError() {
		t.Fatalf("state value: %v", diags)
	}
	return state.Raw
}

func TestSecretStoreUpdateAlwaysSetsExactSecrets(t *testing.T) {
	ctx := context.Background()
	sch := secretStoreTestSchema(t)
	prior := secretStoreTestModel(map[string]string{"ZERO": "\x00byte\n", "EMPTY": ""}, []string{"EMPTY", "ZERO"})
	prior.Name = types.StringValue("old")
	plan := secretStoreTestModel(map[string]string{"ZERO": "\x00byte\n", "EMPTY": ""}, []string{"EMPTY", "ZERO"})
	stub := &recordingSecretStoreClient{updated: &client.SecretStore{
		ID: "st_1", Name: "new", Secrets: []string{"EMPTY", "ZERO"},
	}}
	r := &secretStoreResource{baseResource: baseResource{client: stub}}
	resp := &resource.UpdateResponse{State: tfsdk.State{Schema: sch, Raw: secretStoreTestRaw(t, sch, plan)}}
	r.Update(ctx, resource.UpdateRequest{
		Plan:  tfsdk.Plan{Schema: sch, Raw: secretStoreTestRaw(t, sch, plan)},
		State: tfsdk.State{Schema: sch, Raw: secretStoreTestRaw(t, sch, prior)},
	}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("Update: %v", resp.Diagnostics)
	}
	want := map[string][]byte{"ZERO": {0, 'b', 'y', 't', 'e', '\n'}, "EMPTY": {}}
	if stub.calls != 1 || stub.store != "st_1" || !reflect.DeepEqual(stub.values, want) {
		t.Fatalf("SetAllSecrets calls/store/values = %d/%q/%v, want 1/st_1/%v", stub.calls, stub.store, stub.values, want)
	}
}

// frameworkSecretStoreClient is the cluster state for the protocol-level
// drift test. It records SetAll calls and returns only names, never values.
type frameworkSecretStoreClient struct {
	client.Client
	store     *client.SecretStore
	setCalls  int
	setStore  string
	setValues map[string][]byte
}

func (c *frameworkSecretStoreClient) GetSecretStore(context.Context, string) (*client.SecretStore, error) {
	copy := *c.store
	copy.Secrets = append([]string(nil), c.store.Secrets...)
	return &copy, nil
}

func (c *frameworkSecretStoreClient) UpdateSecretStore(_ context.Context, _ string, d client.Described) (*client.SecretStore, error) {
	if d.Name != nil {
		c.store.Name = *d.Name
	}
	return c.GetSecretStore(context.Background(), c.store.ID)
}

func (c *frameworkSecretStoreClient) SetAllSecrets(_ context.Context, store string, values map[string][]byte) (*client.SecretStore, error) {
	c.setCalls++
	c.setStore = store
	c.setValues = values
	c.store.Secrets = c.store.Secrets[:0]
	for name := range values {
		c.store.Secrets = append(c.store.Secrets, name)
	}
	sort.Strings(c.store.Secrets)
	return c.GetSecretStore(context.Background(), store)
}

// frameworkSecretStoreProvider injects the fake client without dialing a
// cluster. The resource and all plan/apply behavior are the production code.
type frameworkSecretStoreProvider struct {
	client client.Client
}

func (p *frameworkSecretStoreProvider) Metadata(_ context.Context, _ frameworkprovider.MetadataRequest, resp *frameworkprovider.MetadataResponse) {
	resp.TypeName = "virtax"
}

func (p *frameworkSecretStoreProvider) Schema(context.Context, frameworkprovider.SchemaRequest, *frameworkprovider.SchemaResponse) {
}

func (p *frameworkSecretStoreProvider) Configure(_ context.Context, _ frameworkprovider.ConfigureRequest, resp *frameworkprovider.ConfigureResponse) {
	resp.ResourceData = p.client
}

func (p *frameworkSecretStoreProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{NewSecretStoreResource}
}

func (p *frameworkSecretStoreProvider) DataSources(context.Context) []func() datasource.DataSource {
	return nil
}

func secretStoreProtocolValue(t *testing.T, typ tftypes.Type, value tftypes.Value) *tfprotov6.DynamicValue {
	t.Helper()
	dynamic, err := tfprotov6.NewDynamicValue(typ, value)
	if err != nil {
		t.Fatalf("encode protocol value: %v", err)
	}
	return &dynamic
}

func secretStoreProtocolRaw(t *testing.T, typ tftypes.Type, dynamic *tfprotov6.DynamicValue) tftypes.Value {
	t.Helper()
	raw, err := dynamic.Unmarshal(typ)
	if err != nil {
		t.Fatalf("decode protocol value: %v", err)
	}
	return raw
}

func secretStoreProtocolEqual(t *testing.T, typ tftypes.Type, a, b *tfprotov6.DynamicValue) bool {
	t.Helper()
	return secretStoreProtocolRaw(t, typ, a).Equal(secretStoreProtocolRaw(t, typ, b))
}

func secretStoreProtocolModel(t *testing.T, typ tftypes.Type, dynamic *tfprotov6.DynamicValue) secretStoreModel {
	t.Helper()
	state := tfsdk.State{Raw: secretStoreProtocolRaw(t, typ, dynamic), Schema: secretStoreTestSchema(t)}
	var model secretStoreModel
	if diags := state.Get(context.Background(), &model); diags.HasError() {
		t.Fatalf("decode resource model: %v", diags)
	}
	return model
}

func secretStoreProtocolDiagnostics(t *testing.T, operation string, diags []*tfprotov6.Diagnostic) {
	t.Helper()
	for _, diagnostic := range diags {
		if diagnostic.Severity == tfprotov6.DiagnosticSeverityError {
			t.Fatalf("%s: %s: %s", operation, diagnostic.Summary, diagnostic.Detail)
		}
	}
}

// secretStoreProtocolConfig builds the two different objects Terraform Core
// sends: configuration has null computed attributes, while its proposed new
// state carries those attributes forward from the refreshed prior state.
func secretStoreProtocolConfig(t *testing.T, typ tftypes.Type, configured map[string]string, prior *tfprotov6.DynamicValue) (config, proposed tftypes.Value) {
	t.Helper()
	object := typ.(tftypes.Object)
	configAttrs := make(map[string]tftypes.Value, len(object.AttributeTypes))
	for name, attrType := range object.AttributeTypes {
		configAttrs[name] = tftypes.NewValue(attrType, nil)
	}
	configAttrs["name"] = tftypes.NewValue(tftypes.String, "store")
	configAttrs["secrets"] = secretStoreTestMap(configured)
	config = tftypes.NewValue(object, configAttrs)

	priorRaw, err := prior.Unmarshal(typ)
	if err != nil {
		t.Fatalf("decode prior state: %v", err)
	}
	var proposedAttrs map[string]tftypes.Value
	if err := priorRaw.As(&proposedAttrs); err != nil {
		t.Fatalf("read prior state attributes: %v", err)
	}
	proposedAttrs["name"] = configAttrs["name"]
	proposedAttrs["secrets"] = configAttrs["secrets"]
	proposed = tftypes.NewValue(object, proposedAttrs)
	return config, proposed
}

func TestSecretStoreFrameworkCorrectsMembershipDrift(t *testing.T) {
	ctx := context.Background()
	configured := map[string]string{"OLD": "configured\x00value", "NEW": ""}
	stub := &frameworkSecretStoreClient{store: &client.SecretStore{
		ID: "st_1", Name: "store", Secrets: []string{"OLD", "EXTRA"},
	}}
	server := providerserver.NewProtocol6(&frameworkSecretStoreProvider{client: stub})()
	schemas, err := server.GetProviderSchema(ctx, &tfprotov6.GetProviderSchemaRequest{})
	if err != nil {
		t.Fatalf("GetProviderSchema: %v", err)
	}
	secretStoreProtocolDiagnostics(t, "GetProviderSchema", schemas.Diagnostics)
	resourceSchema := schemas.ResourceSchemas["virtax_secret_store"]
	if resourceSchema == nil {
		t.Fatal("virtax_secret_store schema is missing")
	}
	typ := resourceSchema.ValueType()
	if _, err := server.ConfigureProvider(ctx, &tfprotov6.ConfigureProviderRequest{
		TerraformVersion: "1.9.0",
		Config: secretStoreProtocolValue(t, schemas.Provider.ValueType(),
			tftypes.NewValue(schemas.Provider.ValueType(), nil)),
	}); err != nil {
		t.Fatalf("ConfigureProvider: %v", err)
	}

	// Config and prior state have the same keys; only remote membership
	// drifted (NEW is missing and EXTRA appeared). Read preserves the
	// write-only values and refreshes the names that drive reconciliation.
	prior := secretStoreTestModel(configured, []string{"NEW", "OLD"})
	prior.Name = types.StringValue("store")
	priorRaw := secretStoreTestRaw(t, secretStoreTestSchema(t), prior)
	read, err := server.ReadResource(ctx, &tfprotov6.ReadResourceRequest{
		TypeName:     "virtax_secret_store",
		CurrentState: secretStoreProtocolValue(t, typ, priorRaw),
	})
	if err != nil {
		t.Fatalf("ReadResource: %v", err)
	}
	secretStoreProtocolDiagnostics(t, "ReadResource", read.Diagnostics)
	refreshed := secretStoreProtocolModel(t, typ, read.NewState)
	if refreshed.Secrets.IsNull() || refreshed.Secrets.IsUnknown() || !secretKeysEqual(refreshed.Secrets, prior.Secrets) {
		t.Fatalf("refreshed secrets = %v, want preserved configured keys", refreshed.Secrets)
	}
	if secretNamesEqual(refreshed.Secrets, refreshed.Names) {
		t.Fatalf("refreshed names = %v, want remote drift visible", refreshed.Names)
	}

	configRaw, proposedRaw := secretStoreProtocolConfig(t, typ, configured, read.NewState)
	config := secretStoreProtocolValue(t, typ, configRaw)
	plan, err := server.PlanResourceChange(ctx, &tfprotov6.PlanResourceChangeRequest{
		TypeName:         "virtax_secret_store",
		PriorState:       read.NewState,
		ProposedNewState: secretStoreProtocolValue(t, typ, proposedRaw),
		Config:           config,
	})
	if err != nil {
		t.Fatalf("PlanResourceChange: %v", err)
	}
	secretStoreProtocolDiagnostics(t, "PlanResourceChange", plan.Diagnostics)
	planned := secretStoreProtocolModel(t, typ, plan.PlannedState)
	if planned.Secrets.IsNull() || planned.Secrets.IsUnknown() || !planned.Names.IsUnknown() {
		t.Fatalf("corrective plan secrets/names = %v/%v, want configured values and unknown names", planned.Secrets, planned.Names)
	}
	if secretStoreProtocolEqual(t, typ, plan.PlannedState, read.NewState) {
		t.Fatal("membership drift produced an empty plan")
	}

	apply, err := server.ApplyResourceChange(ctx, &tfprotov6.ApplyResourceChangeRequest{
		TypeName:     "virtax_secret_store",
		PriorState:   read.NewState,
		PlannedState: plan.PlannedState,
		Config:       config,
	})
	if err != nil {
		t.Fatalf("ApplyResourceChange: %v", err)
	}
	secretStoreProtocolDiagnostics(t, "ApplyResourceChange", apply.Diagnostics)
	wantValues := map[string][]byte{"OLD": []byte("configured\x00value"), "NEW": {}}
	if stub.setCalls != 1 || stub.setStore != "st_1" || !reflect.DeepEqual(stub.setValues, wantValues) {
		t.Fatalf("SetAllSecrets calls/store/values = %d/%q/%v, want 1/st_1/%v", stub.setCalls, stub.setStore, stub.setValues, wantValues)
	}
	converged := secretStoreProtocolModel(t, typ, apply.NewState)
	if converged.Secrets.IsNull() || converged.Secrets.IsUnknown() || converged.Names.IsNull() || converged.Names.IsUnknown() {
		t.Fatalf("applied secrets/names = %v/%v, want known values and names", converged.Secrets, converged.Names)
	}
	if !secretNamesEqual(converged.Secrets, converged.Names) {
		t.Fatalf("applied names %v do not match configured keys %v", converged.Names, converged.Secrets)
	}

	// A fresh refresh and plan over the applied state must converge to no
	// update. This compares membership only, never secret values.
	readAgain, err := server.ReadResource(ctx, &tfprotov6.ReadResourceRequest{
		TypeName:     "virtax_secret_store",
		CurrentState: apply.NewState,
	})
	if err != nil {
		t.Fatalf("second ReadResource: %v", err)
	}
	secretStoreProtocolDiagnostics(t, "second ReadResource", readAgain.Diagnostics)
	_, proposedAgain := secretStoreProtocolConfig(t, typ, configured, readAgain.NewState)
	planAgain, err := server.PlanResourceChange(ctx, &tfprotov6.PlanResourceChangeRequest{
		TypeName:         "virtax_secret_store",
		PriorState:       readAgain.NewState,
		ProposedNewState: secretStoreProtocolValue(t, typ, proposedAgain),
		Config:           config,
	})
	if err != nil {
		t.Fatalf("second PlanResourceChange: %v", err)
	}
	secretStoreProtocolDiagnostics(t, "second PlanResourceChange", planAgain.Diagnostics)
	if !secretStoreProtocolEqual(t, typ, planAgain.PlannedState, readAgain.NewState) {
		plannedAgain := secretStoreProtocolModel(t, typ, planAgain.PlannedState)
		t.Fatalf("converged plan differs from refreshed state: secrets/names = %v/%v", plannedAgain.Secrets, plannedAgain.Names)
	}
	if stub.setCalls != 1 {
		t.Fatalf("SetAllSecrets calls after converged plan = %d, want still 1", stub.setCalls)
	}
}

func TestSecretStoreUpdateSetErrorRetainsOnlyConfirmedMembership(t *testing.T) {
	for _, tt := range []struct {
		name        string
		remoteNames []string
		freshNames  []string
		readErr     error
		wantNames   []string
	}{
		{name: "matching names cannot confirm rotated values", remoteNames: []string{"STALE"}, freshNames: []string{"OLD"}, wantNames: []string{"OLD"}},
		{name: "different names null prior values", remoteNames: []string{"STALE"}, freshNames: []string{"OLD", "EXTRA"}, wantNames: []string{"OLD", "EXTRA"}},
		{name: "renamed remotely nulls prior values", remoteNames: []string{"STALE"}, freshNames: []string{"NEW"}, wantNames: []string{"NEW"}},
		{name: "failed refresh falls back to metadata", remoteNames: []string{"OLD"}, readErr: errors.New("read failed"), wantNames: []string{"OLD"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			sch := secretStoreTestSchema(t)
			prior := secretStoreTestModel(map[string]string{"OLD": "prior\x00value"}, []string{"OLD"})
			prior.Name = types.StringValue("old")
			plan := secretStoreTestModel(map[string]string{"NEW": "unconfirmed"}, []string{"NEW"})
			stub := &recordingSecretStoreClient{
				updated: &client.SecretStore{ID: "st_1", Name: "new", Secrets: tt.remoteNames},
				fresh:   &client.SecretStore{ID: "st_1", Name: "refreshed", Secrets: tt.freshNames},
				readErr: tt.readErr,
				setErr:  errors.New("set failed"),
			}
			r := &secretStoreResource{baseResource: baseResource{client: stub}}
			resp := &resource.UpdateResponse{State: tfsdk.State{Schema: sch, Raw: secretStoreTestRaw(t, sch, prior)}}
			r.Update(ctx, resource.UpdateRequest{
				Plan:  tfsdk.Plan{Schema: sch, Raw: secretStoreTestRaw(t, sch, plan)},
				State: tfsdk.State{Schema: sch, Raw: secretStoreTestRaw(t, sch, prior)},
			}, resp)
			if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Detail(), "Metadata was updated") {
				t.Fatalf("diagnostics = %v, want partial-update error", resp.Diagnostics)
			}
			var got secretStoreModel
			if diags := resp.State.Get(ctx, &got); diags.HasError() {
				t.Fatalf("read state: %v", diags)
			}
			if !got.Secrets.IsNull() {
				t.Fatalf("state secrets = %v, want null after an ambiguous write", got.Secrets)
			}
			sortedNames := append([]string(nil), tt.wantNames...)
			sort.Strings(sortedNames)
			wantNames := listValue(sortedNames)
			if !got.Names.Equal(wantNames) {
				t.Fatalf("state names = %v, want confirmed remote names %v", got.Names, wantNames)
			}
			wantName := "refreshed"
			if tt.readErr != nil {
				wantName = "new"
			}
			if got.Name.ValueString() != wantName {
				t.Fatalf("state name = %q, want confirmed name %q", got.Name.ValueString(), wantName)
			}
			if stub.calls != 1 || stub.reads != 1 {
				t.Fatalf("SetAllSecrets/read calls = %d/%d, want 1/1", stub.calls, stub.reads)
			}
		})
	}
}
