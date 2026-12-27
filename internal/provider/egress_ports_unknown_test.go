package provider

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// An egress rule's action or destination that Terraform has not resolved yet
// (one that comes from another resource) is unknown at plan: the action and
// destination checks must skip it as the protocol and ports checks do, not
// reject a value that is not known yet. egressAtApply re-runs the check on
// the resolved configuration at apply.
func TestValidateEgressConfigActionToUnknown(t *testing.T) {
	ctx := context.Background()
	attrs := egressRuleObjectType().(types.ObjectType).AttrTypes
	rules := types.ListValueMust(egressRuleObjectType(), []attr.Value{
		types.ObjectValueMust(attrs, map[string]attr.Value{
			"action":   types.StringUnknown(),
			"to":       types.StringUnknown(),
			"protocol": types.StringValue("tcp"),
			"ports":    types.ListValueMust(types.StringType, []attr.Value{types.StringValue("80")}),
		}),
	})
	var diags diag.Diagnostics
	validateEgressConfig(ctx, types.BoolNull(), rules, types.StringValue("net_1"), &diags)
	if diags.HasError() {
		t.Fatalf("unknown action and to failed validateEgressConfig: %v", diags)
	}
}

// Known values are still checked exactly as before: an unknown must not
// loosen the check for a value that is there.
func TestValidateEgressConfigKnownValuesStillChecked(t *testing.T) {
	ctx := context.Background()
	attrs := egressRuleObjectType().(types.ObjectType).AttrTypes
	rules := types.ListValueMust(egressRuleObjectType(), []attr.Value{
		types.ObjectValueMust(attrs, map[string]attr.Value{
			"action":   types.StringValue("permit"),
			"to":       types.StringValue("not-a-cidr"),
			"protocol": types.StringNull(),
			"ports":    types.ListNull(types.StringType),
		}),
	})
	var diags diag.Diagnostics
	validateEgressConfig(ctx, types.BoolNull(), rules, types.StringValue("net_1"), &diags)
	if len(diags.Errors()) != 2 {
		t.Fatalf("expected 2 errors for a known bad action and to, got %d: %v", len(diags.Errors()), diags)
	}
	var sawAction, sawTo bool
	for _, err := range diags.Errors() {
		switch {
		case strings.Contains(err.Detail(), "allow or deny"):
			sawAction = true
		case strings.Contains(err.Detail(), "IPv4 block"):
			sawTo = true
		}
	}
	if !sawAction || !sawTo {
		t.Fatalf("missing the action (%v) or to (%v) error: %v", sawAction, sawTo, diags)
	}
}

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
