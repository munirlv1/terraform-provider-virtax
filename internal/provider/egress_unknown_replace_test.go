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

// The carve-out is whole-attribute, element and all: a KNOWN env map holding
// one unknown VALUE (an expression over a resource made in the same apply,
// half-resolved by the replacement's re-plan) plans cleanly — Terraform
// resolves the configuration's expressions when it builds the apply's plan,
// and the re-plan of a replacement inherits that resolution, so the element
// is known there exactly when the whole attribute would be. The same holds
// for the other environment collections and for command/args: an unknown
// env_secret reference, env_from store, secret_files element or command
// element in a known collection plans the replacement. Create keeps its
// element-level refusal: on the apply's own plan a still-unknown element
// fails there, before any RPC.
func TestMachineReplacementPlansWithUnknownElementsInKnownCollections(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name   string
		mutate func(*machineModel)
	}{
		{"env element", func(p *machineModel) {
			p.Env = types.MapValueMust(types.StringType, map[string]attr.Value{
				"KNOWN":     types.StringValue("yes"),
				"FROM_DISK": types.StringUnknown(), // e.g. computed over a new disk's data
			})
		}},
		{"env_secret element", func(p *machineModel) {
			p.EnvSecret = types.MapValueMust(types.StringType, map[string]attr.Value{
				"TOK": types.StringUnknown(), // e.g. "${new_store.id}/TOKEN"
			})
		}},
		{"env_from element", func(p *machineModel) {
			p.EnvFrom = types.ListValueMust(types.StringType, []attr.Value{
				types.StringValue("sto_1"),
				types.StringUnknown(), // e.g. the id of a store made in this apply
			})
		}},
		{"secret_files element", func(p *machineModel) {
			p.SecretFiles = types.ListValueMust(secretFileObjectType(), []attr.Value{
				types.ObjectValueMust(secretFileObjectType().(types.ObjectType).AttrTypes, map[string]attr.Value{
					"path":   types.StringValue("/run/secrets/k"),
					"secret": types.StringUnknown(), // e.g. "${new_store.id}/KEY"
					"mode":   types.StringNull(),
					"user":   types.StringNull(),
				}),
			})
		}},
		{"command element", func(p *machineModel) {
			p.Command = types.ListValueMust(types.StringType, []attr.Value{
				types.StringValue("sh"),
				types.StringUnknown(), // e.g. "-c", "echo ${new_disk.id}"
			})
		}},
		{"args element", func(p *machineModel) {
			p.Args = types.ListValueMust(types.StringType, []attr.Value{
				types.StringValue("--out"),
				types.StringUnknown(),
			})
		}},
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
			if resp.Diagnostics.HasError() {
				t.Fatalf("replacement with an unknown %s errored; the element resolves at apply: %v", tc.name, resp.Diagnostics)
			}
		})
	}
}

// A reference that is KNOWN but malformed is not a resolution question: the
// create RPC cannot represent it whatever the apply resolves, so the
// replacement plan still refuses it (a secret reference that already reads
// as not STORE/SECRET, and a secret_files element whose path or secret is
// null). Create refuses the same shapes; failing the plan early spares the
// replace destroy.
func TestMachineReplacementRefusesKnownMalformedElements(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name   string
		mutate func(*machineModel)
		want   string
	}{
		{"malformed env_secret reference", func(p *machineModel) {
			p.EnvSecret = types.MapValueMust(types.StringType, map[string]attr.Value{
				"TOK": types.StringValue("no-slash-store"),
			})
		}, "Invalid secret reference"},
		{"null env value", func(p *machineModel) {
			p.Env = types.MapValueMust(types.StringType, map[string]attr.Value{
				"KNOWN": types.StringNull(),
			})
		}, "Invalid environment variable"},
		{"null secret_files path", func(p *machineModel) {
			p.SecretFiles = types.ListValueMust(secretFileObjectType(), []attr.Value{
				types.ObjectValueMust(secretFileObjectType().(types.ObjectType).AttrTypes, map[string]attr.Value{
					"path":   types.StringNull(),
					"secret": types.StringValue("sto_1/K"),
					"mode":   types.StringNull(),
					"user":   types.StringNull(),
				}),
			})
		}, "Invalid secret file"},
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
				t.Fatalf("replacement with a %s planned cleanly; want a refusal", tc.name)
			}
			found := false
			for _, d := range resp.Diagnostics.Errors() {
				if strings.Contains(d.Summary(), tc.want) {
					found = true
				}
			}
			if !found {
				t.Fatalf("diagnostics = %v, want %q", resp.Diagnostics, tc.want)
			}
		})
	}
}

// The refusal of an unknown element lives in Create, on the apply's own
// plan — not in the replacement plan: the framework pipeline test above
// covers the same shape, and this unit test pins the create-side refusal
// that stands behind it. The unknown command element fails the create RPC
// guard before anything is sent.
func TestMachineCreateStillRefusesUnknownCommandElement(t *testing.T) {
	ctx := context.Background()
	plan := createMachinePlan(ctx, &client.Machine{Kind: "oci", Phase: "running", WantedPhase: "running", CPUs: 1, MemoryBytes: 1024, BootDiskID: "dsk_1"})
	plan.Command = types.ListValueMust(types.StringType, []attr.Value{
		types.StringValue("sh"),
		types.StringUnknown(),
	})
	stub := &createReviewClient{reviewCallClient: reviewCallClient{t: t}}
	_, resp, stateSet := runMachineCreate(t, stub, plan)
	if !resp.Diagnostics.HasError() {
		t.Fatal("create with an unknown command element succeeded; want a refusal")
	}
	if len(stub.calls) != 0 {
		t.Fatalf("RPCs after unresolved command element: %v", stub.calls)
	}
	if stateSet {
		t.Fatal("rejected create wrote state")
	}
}
