package provider

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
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

// The dependent-disk replacement shape: the machine's replacement is caused
// by its own boot disk being replaced, and the configuration names the new
// disk as an attribute of a resource made in the same apply
// (disk_id = virtax_disk.other.id). Plan and configuration both read
// unknown — the new disk's id does not exist until the apply's disk
// replacement lands — and Terraform resolves the reference only before the
// apply's create RPC. The import→replace flow lands here (an imported
// machine's boot disk loses its configured image and must be replaced).
// The create-side value check must not refuse the unknown: failing the plan
// would block a replacement Terraform makes, with the replaced machine
// still standing.
func TestMachineReplacementPlansWithUnknownDependentDisk(t *testing.T) {
	ctx := context.Background()
	resp, _ := modifyPlanReplacement(t, ctx,
		func(p *machineModel) {
			p.DiskID = types.StringUnknown() // replacement trigger and unresolved reference
		},
		nil,
		func(c *machineModel) {
			c.DiskID = types.StringUnknown() // the configured reference is unknown too
		})
	if resp.Diagnostics.HasError() {
		t.Fatalf("replacement with unknown dependent disk_id errored: %v", resp.Diagnostics)
	}
}

// The inside-unknown shape: a create-only attribute the configuration
// computes over a resource made in the same apply (a command over a new
// disk's id) reads unknown on the replacement's re-plan, and Terraform
// resolves it before the apply's create RPC. The plan must not be refused.
func TestMachineReplacementPlansWithUnknownInsideValues(t *testing.T) {
	ctx := context.Background()
	resp, _ := modifyPlanReplacement(t, ctx,
		func(p *machineModel) {
			p.DiskID = types.StringValue("dsk_2") // replacement trigger
			p.Command = types.ListUnknown(types.StringType)
			p.Env = types.MapUnknown(types.StringType)
			p.NetworkID = types.StringUnknown()
		},
		nil,
		func(c *machineModel) {
			c.Command = types.ListUnknown(types.StringType)
			c.Env = types.MapUnknown(types.StringType)
			c.NetworkID = types.StringUnknown()
		})
	if resp.Diagnostics.HasError() {
		t.Fatalf("replacement with unknown inside values errored: %v", resp.Diagnostics)
	}
}

// The carve-out belongs to the replacement path only: Create itself keeps
// the plan-side refusal, so an unknown boot source still cannot reach the
// create RPC there.
func TestMachineCreateStillRefusesUnknownDiskID(t *testing.T) {
	ctx := context.Background()
	plan := createMachinePlan(ctx, &client.Machine{Kind: "oci", Phase: "running", WantedPhase: "running", CPUs: 1, MemoryBytes: 1024, BootDiskID: "dsk_1"})
	plan.DiskID = types.StringUnknown()
	stub := &createReviewClient{reviewCallClient: reviewCallClient{t: t}}
	_, resp, stateSet := runMachineCreate(t, stub, plan)
	if !resp.Diagnostics.HasError() || resp.Diagnostics.Errors()[0].Summary() != "Unresolved boot source" {
		t.Fatalf("diagnostics = %v, want Unresolved boot source", resp.Diagnostics)
	}
	if len(stub.calls) != 0 {
		t.Fatalf("RPCs after unresolved boot source: %v", stub.calls)
	}
	if stateSet {
		t.Fatal("rejected create wrote state")
	}
}
