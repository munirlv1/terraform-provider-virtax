package provider

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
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

// The carve-out is whole-attribute, not whole-collection: a KNOWN env map
// holding one unknown VALUE (an expression over a resource made in the same
// apply, half-resolved by the replacement's re-plan) is refused at plan. The
// value would convert to the empty string in the environment RPC, and no
// Terraform shape resolves a single map element between plan and apply —
// whole attributes are what get refined. The same holds for the other
// environment collections: an unknown env_secret reference, an unknown
// env_from store, and an unknown secret_files element are each refused
// while their collections stay known.
func TestMachineReplacementRefusesUnknownElementsInKnownCollections(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name   string
		mutate func(*machineModel)
		want   string // attribute path the error must name
	}{
		{"env element", func(p *machineModel) {
			p.Env = types.MapValueMust(types.StringType, map[string]attr.Value{
				"KNOWN":     types.StringValue("yes"),
				"FROM_DISK": types.StringUnknown(), // e.g. computed over a new disk's data
			})
		}, "env"},
		{"env_secret element", func(p *machineModel) {
			p.EnvSecret = types.MapValueMust(types.StringType, map[string]attr.Value{
				"TOK": types.StringUnknown(), // e.g. "${new_store.id}/TOKEN"
			})
		}, "env_secret"},
		{"env_from element", func(p *machineModel) {
			p.EnvFrom = types.ListValueMust(types.StringType, []attr.Value{
				types.StringValue("sto_1"),
				types.StringUnknown(), // e.g. the id of a store made in this apply
			})
		}, "env_from"},
		{"secret_files element", func(p *machineModel) {
			p.SecretFiles = types.ListValueMust(secretFileObjectType(), []attr.Value{
				types.ObjectValueMust(secretFileObjectType().(types.ObjectType).AttrTypes, map[string]attr.Value{
					"path":   types.StringValue("/run/secrets/k"),
					"secret": types.StringUnknown(), // e.g. "${new_store.id}/KEY"
					"mode":   types.StringNull(),
					"user":   types.StringNull(),
				}),
			})
		}, "secret_files"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, _ := modifyPlanReplacement(t, ctx,
				func(p *machineModel) {
					p.DiskID = types.StringValue("dsk_2") // replacement trigger
					tc.mutate(p)
				},
				nil,
				func(c *machineModel) {
					c.Env = types.MapNull(types.StringType)
					c.EnvSecret = types.MapNull(types.StringType)
					c.EnvFrom = types.ListNull(types.StringType)
					c.SecretFiles = types.ListNull(secretFileObjectType())
					tc.mutate(c)
				})
			if !resp.Diagnostics.HasError() {
				t.Fatalf("replacement with an unknown %s element planned cleanly; want a refusal", tc.name)
			}
			found := false
			for _, d := range resp.Diagnostics.Errors() {
				if strings.Contains(d.Summary(), "Unresolved") {
					found = true
				}
			}
			if !found {
				t.Fatalf("diagnostics = %v, want an Unresolved error naming %s", resp.Diagnostics, tc.want)
			}
		})
	}
}

// A nested unknown must not slip past the replacement either when it rides
// on an attribute outside replacementPlanUnknowns' element loops: a known
// command list holding an unknown element is refused (the same
// half-resolved shape), and the whole-collection carve-out still applies —
// a fully unknown command list plans cleanly, as the inside-unknown test
// above covers.
func TestMachineReplacementRefusesUnknownCommandElement(t *testing.T) {
	ctx := context.Background()
	resp, _ := modifyPlanReplacement(t, ctx,
		func(p *machineModel) {
			p.DiskID = types.StringValue("dsk_2")
			p.Command = types.ListValueMust(types.StringType, []attr.Value{
				types.StringValue("sh"),
				types.StringUnknown(), // e.g. "-c", "echo ${new_disk.id}"
			})
		},
		nil,
		func(c *machineModel) {
			c.Command = types.ListValueMust(types.StringType, []attr.Value{
				types.StringValue("sh"),
				types.StringUnknown(),
			})
		})
	if !resp.Diagnostics.HasError() {
		t.Fatal("replacement with an unknown command element planned cleanly; want a refusal")
	}
}
