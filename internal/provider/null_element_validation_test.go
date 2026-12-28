package provider

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func TestNonNullStringElementsList(t *testing.T) {
	tests := []struct {
		name    string
		value   types.List
		wantErr bool
	}{
		{name: "null collection", value: types.ListNull(types.StringType)},
		{name: "unknown collection", value: types.ListUnknown(types.StringType)},
		{name: "known elements", value: types.ListValueMust(types.StringType, []attr.Value{types.StringValue("a"), types.StringValue("b")})},
		{name: "unknown element", value: types.ListValueMust(types.StringType, []attr.Value{types.StringUnknown()})},
		{name: "null element", value: types.ListValueMust(types.StringType, []attr.Value{types.StringValue("a"), types.StringNull()}), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := &validator.ListResponse{}
			nonNullStringElements{}.ValidateList(context.Background(), validator.ListRequest{
				Path: path.Root("tags"), ConfigValue: tt.value,
			}, resp)
			if resp.Diagnostics.HasError() != tt.wantErr {
				t.Fatalf("diagnostics = %v, want error %t", resp.Diagnostics, tt.wantErr)
			}
		})
	}
}

func TestNonNullStringElementsMap(t *testing.T) {
	tests := []struct {
		name    string
		value   types.Map
		wantErr bool
	}{
		{name: "null collection", value: types.MapNull(types.StringType)},
		{name: "unknown collection", value: types.MapUnknown(types.StringType)},
		{name: "known elements", value: types.MapValueMust(types.StringType, map[string]attr.Value{"a": types.StringValue("b")})},
		{name: "unknown element", value: types.MapValueMust(types.StringType, map[string]attr.Value{"a": types.StringUnknown()})},
		{name: "null element", value: types.MapValueMust(types.StringType, map[string]attr.Value{"a": types.StringNull()}), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := &validator.MapResponse{}
			nonNullStringElements{}.ValidateMap(context.Background(), validator.MapRequest{
				Path: path.Root("labels"), ConfigValue: tt.value,
			}, resp)
			if resp.Diagnostics.HasError() != tt.wantErr {
				t.Fatalf("diagnostics = %v, want error %t", resp.Diagnostics, tt.wantErr)
			}
		})
	}
}

func hasNonNullStringElementsListValidator(attribute schema.Attribute) bool {
	list, ok := attribute.(schema.ListAttribute)
	if !ok {
		return false
	}
	for _, v := range list.Validators {
		if _, ok := v.(nonNullStringElements); ok {
			return true
		}
	}
	return false
}

func hasNonNullStringElementsMapValidator(attribute schema.Attribute) bool {
	m, ok := attribute.(schema.MapAttribute)
	if !ok {
		return false
	}
	for _, v := range m.Validators {
		if _, ok := v.(nonNullStringElements); ok {
			return true
		}
	}
	return false
}

func TestNonNullStringElementsSchemaAttachments(t *testing.T) {
	attrs := describedAttrs()
	if !hasNonNullStringElementsListValidator(attrs["tags"]) {
		t.Error("described tags lack the null-element validator")
	}
	if !hasNonNullStringElementsMapValidator(attrs["labels"]) {
		t.Error("described labels lack the null-element validator")
	}
	port := schemaOf(t, NewPublicPortResource())
	if !hasNonNullStringElementsListValidator(port.Attributes["from"]) {
		t.Error("public port from lacks the null-element validator")
	}
	sshKey := schemaOf(t, NewSSHKeyResource())
	if !hasNonNullStringElementsListValidator(sshKey.Attributes["users"]) {
		t.Error("SSH users lack the null-element validator")
	}
}
