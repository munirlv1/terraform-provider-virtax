package provider

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

func secretPlanProtocolServer(t *testing.T) (tfprotov6.ProviderServer, tftypes.Type) {
	t.Helper()
	ctx := context.Background()
	server := providerserver.NewProtocol6(&frameworkSecretStoreProvider{client: &frameworkSecretStoreClient{
		store: &client.SecretStore{ID: "st_1", Name: "store"},
	}})()
	schemas, err := server.GetProviderSchema(ctx, &tfprotov6.GetProviderSchemaRequest{})
	if err != nil {
		t.Fatalf("GetProviderSchema: %v", err)
	}
	secretStoreProtocolDiagnostics(t, "GetProviderSchema", schemas.Diagnostics)
	resourceSchema := schemas.ResourceSchemas["virtax_secret_store"]
	if resourceSchema == nil {
		t.Fatal("virtax_secret_store schema is missing")
	}
	if _, err := server.ConfigureProvider(ctx, &tfprotov6.ConfigureProviderRequest{
		TerraformVersion: "1.9.0",
		Config: secretStoreProtocolValue(t, schemas.Provider.ValueType(),
			tftypes.NewValue(schemas.Provider.ValueType(), nil)),
	}); err != nil {
		t.Fatalf("ConfigureProvider: %v", err)
	}
	return server, resourceSchema.ValueType()
}

func secretPlanWithName(t *testing.T, typ tftypes.Type, value tftypes.Value, name string) tftypes.Value {
	t.Helper()
	var attrs map[string]tftypes.Value
	if err := value.As(&attrs); err != nil {
		t.Fatalf("read object attributes: %v", err)
	}
	attrs["name"] = tftypes.NewValue(tftypes.String, name)
	return tftypes.NewValue(typ, attrs)
}

func secretPlanProtocolPlan(t *testing.T, server tfprotov6.ProviderServer, typ tftypes.Type, configured, prior map[string]string, priorNames []string, priorName, configName string) secretStoreModel {
	t.Helper()
	priorModel := secretStoreTestModel(prior, priorNames)
	priorModel.Name = types.StringValue(priorName)
	priorDynamic := secretStoreProtocolValue(t, typ, secretStoreTestRaw(t, secretStoreTestSchema(t), priorModel))
	configRaw, proposedRaw := secretStoreProtocolConfig(t, typ, configured, priorDynamic)
	configRaw = secretPlanWithName(t, typ, configRaw, configName)
	proposedRaw = secretPlanWithName(t, typ, proposedRaw, configName)
	plan, err := server.PlanResourceChange(context.Background(), &tfprotov6.PlanResourceChangeRequest{
		TypeName:         "virtax_secret_store",
		PriorState:       priorDynamic,
		ProposedNewState: secretStoreProtocolValue(t, typ, proposedRaw),
		Config:           secretStoreProtocolValue(t, typ, configRaw),
	})
	if err != nil {
		t.Fatalf("PlanResourceChange: %v", err)
	}
	secretStoreProtocolDiagnostics(t, "PlanResourceChange", plan.Diagnostics)
	return secretStoreProtocolModel(t, typ, plan.PlannedState)
}

func TestSecretStoreFrameworkStableMembershipHasCanonicalNames(t *testing.T) {
	for _, tt := range []struct {
		name                  string
		configured, prior     map[string]string
		priorNames            []string
		priorName, configName string
		wantNames             []string
	}{
		{
			name: "same key rotation", configured: map[string]string{"TOKEN": "new"},
			prior: map[string]string{"TOKEN": "old"}, priorNames: []string{"TOKEN"},
			priorName: "store", configName: "store", wantNames: []string{"TOKEN"},
		},
		{
			name: "metadata update", configured: map[string]string{"Z": "same", "A": "same"},
			prior: map[string]string{"Z": "same", "A": "same"}, priorNames: []string{"Z", "A"},
			priorName: "store", configName: "renamed", wantNames: []string{"A", "Z"},
		},
		{
			name: "stable empty store", configured: map[string]string{}, prior: map[string]string{},
			priorName: "store", configName: "renamed", wantNames: []string{},
		},
		{
			name: "legacy unsorted no-op", configured: map[string]string{"Z": "same", "A": "same"},
			prior: map[string]string{"Z": "same", "A": "same"}, priorNames: []string{"Z", "A"},
			priorName: "store", configName: "store", wantNames: []string{"A", "Z"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server, typ := secretPlanProtocolServer(t)
			planned := secretPlanProtocolPlan(t, server, typ, tt.configured, tt.prior, tt.priorNames, tt.priorName, tt.configName)
			if want := listValue(tt.wantNames); !planned.Names.Equal(want) {
				t.Fatalf("secret_names = %v, want canonical sorted %v", planned.Names, want)
			}
		})
	}
}

func TestSecretStoreFrameworkUnknownPriorKeepsNamesUnknown(t *testing.T) {
	ctx := context.Background()
	sch := secretStoreTestSchema(t)
	unknownMap := tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, tftypes.UnknownValue)
	unknownList := tftypes.NewValue(tftypes.List{ElementType: tftypes.String}, tftypes.UnknownValue)
	for _, tt := range []struct {
		name         string
		priorSecrets tftypes.Value
		priorNames   tftypes.Value
	}{
		{name: "null secrets", priorSecrets: tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, nil), priorNames: secretStoreTestNames("TOKEN")},
		{name: "unknown secrets", priorSecrets: unknownMap, priorNames: secretStoreTestNames("TOKEN")},
		{name: "unknown names", priorSecrets: secretStoreTestMap(map[string]string{"TOKEN": "old"}), priorNames: unknownList},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server, protocolType := secretPlanProtocolServer(t)
			priorRaw := secretStoreTestValue(t, sch, tt.priorSecrets, tt.priorNames)
			prior := secretStoreProtocolValue(t, protocolType, priorRaw)
			configRaw, proposedRaw := secretStoreProtocolConfig(t, protocolType, map[string]string{"TOKEN": "new"}, prior)
			plan, err := server.PlanResourceChange(ctx, &tfprotov6.PlanResourceChangeRequest{
				TypeName:         "virtax_secret_store",
				PriorState:       prior,
				ProposedNewState: secretStoreProtocolValue(t, protocolType, proposedRaw),
				Config:           secretStoreProtocolValue(t, protocolType, configRaw),
			})
			if err != nil {
				t.Fatalf("PlanResourceChange: %v", err)
			}
			secretStoreProtocolDiagnostics(t, "PlanResourceChange", plan.Diagnostics)
			state := tfsdk.State{Raw: secretStoreProtocolRaw(t, protocolType, plan.PlannedState), Schema: sch}
			var planned secretStoreModel
			if diags := state.Get(ctx, &planned); diags.HasError() {
				t.Fatalf("read plan: %v", diags)
			}
			if !planned.Names.IsUnknown() {
				t.Fatalf("secret_names = %v, want unknown", planned.Names)
			}
		})
	}
}

func TestSecretStoreFrameworkMembershipChangesKeepNamesUnknown(t *testing.T) {
	for _, tt := range []struct {
		name              string
		configured, prior map[string]string
		priorNames        []string
	}{
		{name: "addition", configured: map[string]string{"OLD": "same", "NEW": "new"}, prior: map[string]string{"OLD": "same"}, priorNames: []string{"OLD"}},
		{name: "deletion", configured: map[string]string{}, prior: map[string]string{"OLD": "same"}, priorNames: []string{"OLD"}},
		{name: "rename", configured: map[string]string{"NEW": "same"}, prior: map[string]string{"OLD": "same"}, priorNames: []string{"OLD"}},
		{name: "remote extra", configured: map[string]string{"OLD": "same"}, prior: map[string]string{"OLD": "same"}, priorNames: []string{"OLD", "EXTRA"}},
		{name: "remote missing", configured: map[string]string{"OLD": "same"}, prior: map[string]string{"OLD": "same"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server, typ := secretPlanProtocolServer(t)
			planned := secretPlanProtocolPlan(t, server, typ, tt.configured, tt.prior, tt.priorNames, "store", "store")
			if !planned.Names.IsUnknown() {
				t.Fatalf("secret_names = %v, want unknown", planned.Names)
			}
		})
	}
}
