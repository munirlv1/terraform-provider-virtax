package provider

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// An egress rule's ports entry that Terraform has not resolved yet
// (for example var.port) is unknown inside an otherwise known list: the port
// checks must skip it, not fail the conversion of the list into []string.
func TestValidateEgressConfigPortUnknown(t *testing.T) {
	ctx := context.Background()
	rules := types.ListValueMust(egressRuleObjectType(), []attr.Value{
		types.ObjectValueMust(egressRuleObjectType().(types.ObjectType).AttrTypes, map[string]attr.Value{
			"action":   types.StringValue("allow"),
			"to":       types.StringValue("0.0.0.0/0"),
			"protocol": types.StringValue("tcp"),
			"ports":    types.ListValueMust(types.StringType, []attr.Value{types.StringUnknown()}),
		}),
	})
	var diags diag.Diagnostics
	validateEgressConfig(ctx, types.BoolNull(), rules, types.StringValue("net_1"), &diags)
	if diags.HasError() {
		t.Fatalf("an unknown ports value failed validateEgressConfig: %v", diags)
	}
}
