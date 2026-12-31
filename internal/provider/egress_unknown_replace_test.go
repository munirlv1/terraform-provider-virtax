package provider

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
)

// A replacement whose egress attributes are still unknown on its
// create-like plan (unresolved configured expressions) must plan cleanly:
// the create-side validations run against the replacement's own plan and
// may not refuse values Terraform has not resolved yet.
func TestMachineReplacementPlansWithUnknownEgress(t *testing.T) {
	ctx := context.Background()
	resp, _ := modifyPlanReplacement(t, ctx,
		func(p *machineModel) {
			p.DiskID = types.StringValue("dsk_2") // replacement trigger
			p.EgressAll = types.BoolUnknown()
			p.EgressRules = types.ListUnknown(egressRuleObjectType())
		},
		nil, nil)
	if resp.Diagnostics.HasError() {
		t.Fatalf("replacement with unknown egress errored: %v", resp.Diagnostics)
	}
}
