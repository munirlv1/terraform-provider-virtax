package provider

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// secretStoreObjectValue is the resource-level configuration value
// ValidateConfig reads: every attribute null except the ones given.
func secretStoreObjectValue(t *testing.T, object tftypes.Object, attrs map[string]tftypes.Value) tftypes.Value {
	t.Helper()
	values := make(map[string]tftypes.Value, len(object.AttributeTypes))
	for name, attrType := range object.AttributeTypes {
		values[name] = tftypes.NewValue(attrType, nil)
	}
	for name, value := range attrs {
		values[name] = value
	}
	return tftypes.NewValue(object, values)
}

// A secret value Terraform has not resolved yet (for example var.db_password)
// is unknown inside an otherwise known secrets map. The name check must skip
// it, not fail the conversion of the map into map[string]string.
func TestValidateConfigSecretValueUnknown(t *testing.T) {
	ctx := context.Background()
	schemaResp := &resource.SchemaResponse{}
	(&secretStoreResource{}).Schema(ctx, resource.SchemaRequest{}, schemaResp)
	schema := schemaResp.Schema
	object := schema.Type().TerraformType(ctx).(tftypes.Object)

	secrets := tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, map[string]tftypes.Value{
		"DB_PASSWORD": tftypes.NewValue(tftypes.String, tftypes.UnknownValue),
		"API_KEY":     tftypes.NewValue(tftypes.String, "vk_1"),
	})

	config := secretStoreObjectValue(t, object, map[string]tftypes.Value{"secrets": secrets})
	resp := &resource.ValidateConfigResponse{}
	(&secretStoreResource{}).ValidateConfig(ctx, resource.ValidateConfigRequest{
		Config: tfsdk.Config{Raw: config, Schema: schema},
	}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("an unknown secret value failed ValidateConfig: %v", resp.Diagnostics)
	}
}

// A known value still has its name checked, and a whole-map unknown or null
// (secrets not resolvable yet, or not set) is left alone.
func TestValidateConfigSecretName(t *testing.T) {
	ctx := context.Background()
	schemaResp := &resource.SchemaResponse{}
	(&secretStoreResource{}).Schema(ctx, resource.SchemaRequest{}, schemaResp)
	schema := schemaResp.Schema
	object := schema.Type().TerraformType(ctx).(tftypes.Object)

	tests := []struct {
		name    string
		secrets tftypes.Value
		wantErr string
	}{
		{"a bad known name", tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, map[string]tftypes.Value{
			"9bad": tftypes.NewValue(tftypes.String, "x"),
		}), "Invalid secret name"},
		{"a good name", tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, map[string]tftypes.Value{
			"DB_PASSWORD": tftypes.NewValue(tftypes.String, "x"),
		}), ""},
		{"an unknown map", tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, tftypes.UnknownValue), ""},
		{"a null map", tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, nil), ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := secretStoreObjectValue(t, object, map[string]tftypes.Value{"secrets": tt.secrets})
			resp := &resource.ValidateConfigResponse{}
			(&secretStoreResource{}).ValidateConfig(ctx, resource.ValidateConfigRequest{
				Config: tfsdk.Config{Raw: config, Schema: schema},
			}, resp)
			if tt.wantErr == "" {
				if resp.Diagnostics.HasError() {
					t.Fatalf("ValidateConfig: %v", resp.Diagnostics)
				}
				return
			}
			if !resp.Diagnostics.HasError() {
				t.Fatalf("ValidateConfig accepted %q", tt.name)
			}
			if !strings.Contains(resp.Diagnostics.Errors()[0].Summary(), tt.wantErr) {
				t.Fatalf("diagnostic = %q, want it to contain %q", resp.Diagnostics.Errors()[0].Summary(), tt.wantErr)
			}
		})
	}
}
