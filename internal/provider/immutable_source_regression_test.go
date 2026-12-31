package provider

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

func TestImmutableSourceNullAndEmptyConverge(t *testing.T) {
	for _, tt := range []struct {
		name   string
		state  types.String
		config types.String
		plan   types.String
	}{
		{name: "null to empty", state: types.StringNull(), config: types.StringValue(""), plan: types.StringValue("")},
		{name: "empty to null", state: types.StringValue(""), config: types.StringNull(), plan: types.StringNull()},
	} {
		t.Run(tt.name, func(t *testing.T) {
			resp := &planmodifier.StringResponse{PlanValue: tt.plan}
			adoptWhenEmpty{}.PlanModifyString(context.Background(), planmodifier.StringRequest{
				State: machineObject(true), StateValue: tt.state, ConfigValue: tt.config, PlanValue: tt.plan,
			}, resp)
			if resp.RequiresReplace || !resp.PlanValue.Equal(tt.config) {
				t.Fatalf("plan/replace = %v/%t, want configured %v without replacement", resp.PlanValue, resp.RequiresReplace, tt.config)
			}
		})
	}
}

func TestOmittedUnknownCollectionsRestorePriorState(t *testing.T) {
	prior := types.ListNull(types.StringType)
	resp := &planmodifier.ListResponse{PlanValue: types.ListUnknown(types.StringType)}
	requiresReplaceUnlessEmpty{}.PlanModifyList(context.Background(), planmodifier.ListRequest{
		State: machineObject(true), StateValue: prior, ConfigValue: types.ListNull(types.StringType), PlanValue: types.ListUnknown(types.StringType),
	}, resp)
	if resp.RequiresReplace || !resp.PlanValue.Equal(prior) {
		t.Fatalf("plan/replace = %v/%t, want typed null prior without replacement", resp.PlanValue, resp.RequiresReplace)
	}

	respList := &planmodifier.ListResponse{PlanValue: types.ListUnknown(types.StringType)}
	requiresReplaceUnlessEmpty{}.PlanModifyList(context.Background(), planmodifier.ListRequest{
		State: machineObject(true), StateValue: prior, ConfigValue: types.ListUnknown(types.StringType), PlanValue: types.ListUnknown(types.StringType),
	}, respList)
	if !respList.RequiresReplace {
		t.Fatal("an explicitly unknown configured collection did not require replacement")
	}
}

type immutableDiskClient struct {
	partialDiskClient
	calls int
}

func (c *immutableDiskClient) UpdateDisk(ctx context.Context, id string, d client.Described) (*client.Disk, error) {
	c.calls++
	return c.partialDiskClient.UpdateDisk(ctx, id, d)
}

func TestDiskUpdateRejectsImmutableSourceBeforeRPC(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name        string
		state, plan types.String
		attribute   string
		wantRPC     bool
	}{
		{name: "null and empty converge", state: types.StringNull(), plan: types.StringValue(""), attribute: "image"},
		{name: "empty and null converge", state: types.StringValue(""), plan: types.StringNull(), attribute: "image"},
		{name: "source added", state: types.StringNull(), plan: types.StringValue("example/image"), attribute: "image"},
		{name: "source changed", state: types.StringValue("old/image"), plan: types.StringValue("new/image"), attribute: "image"},
		{name: "source removed", state: types.StringValue("old/image"), plan: types.StringNull(), attribute: "image"},
		{name: "unknown source", state: types.StringNull(), plan: types.StringUnknown(), attribute: "image"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			prior := diskState(ctx, &client.Disk{ID: "dsk_1", Name: "old", SizeBytes: 100, Ready: true}, nil)
			plan := prior
			plan.Name = types.StringValue("new")
			switch tt.attribute {
			case "image":
				prior.Image, plan.Image = tt.state, tt.plan
			}
			stub := &immutableDiskClient{partialDiskClient: partialDiskClient{
				fresh:   &client.Disk{ID: "dsk_1", Name: "old", SizeBytes: 100, Ready: true},
				updated: &client.Disk{ID: "dsk_1", Name: "new", SizeBytes: 100, Ready: true},
			}}
			_, resp := runPartialUpdate(t, &diskResource{}, stub, prior, plan)
			converges := tt.name == "null and empty converge" || tt.name == "empty and null converge"
			if converges {
				if resp.Diagnostics.HasError() {
					t.Fatalf("equivalent absence rejected: %v", resp.Diagnostics)
				}
				return
			}
			if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Summary(), "Immutable disk source") {
				t.Fatalf("diagnostics = %v, want immutable-source refusal", resp.Diagnostics)
			}
			if stub.calls != 0 {
				t.Fatalf("UpdateDisk calls = %d, want zero", stub.calls)
			}
		})
	}
}

func TestMachineUpdateRejectsImmutablePointBeforeRPC(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name  string
		state types.String
		plan  types.String
	}{
		{name: "source changed", state: types.StringValue("pnt_10000000000000000001"), plan: types.StringValue("pnt_20000000000000000002")},
		{name: "source removed", state: types.StringValue("pnt_10000000000000000001"), plan: types.StringNull()},
		{name: "unknown over a known origin", state: types.StringValue("pnt_10000000000000000001"), plan: types.StringUnknown()},
	} {
		t.Run(tt.name, func(t *testing.T) {
			prior, plan := machineUpdateModels(ctx, "running")
			prior.PointID, plan.PointID = tt.state, tt.plan
			stub := &machineUpdateClient{updated: &client.Machine{ID: "mch_1", Name: "new", Kind: "oci", Phase: "running", WantedPhase: "running", CPUs: 1, MemoryBytes: 1024}}
			_, resp := runPartialUpdate(t, &machineResource{}, stub, prior, plan)
			if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Summary(), "Immutable machine source") {
				t.Fatalf("diagnostics = %v, want immutable-source refusal", resp.Diagnostics)
			}
			if len(stub.calls) != 0 {
				t.Fatalf("RPCs after invalid immutable update: %v", stub.calls)
			}
		})
	}
}

// An origin the state does not hold is adopted from the configuration in
// place: the cluster clears a fork's origin once it has run, so import
// records point_id null, the origin is the machine's real one, and the update
// RPC carries no source field, so adoption misrepresents nothing. A
// replacement here would keep the fork's copied boot disk, which the cluster
// then refuses to start the fork from.
func TestMachineUpdateAdoptsAbsentPointOriginWithoutRPCSourceChange(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name string
		plan types.String
	}{
		{name: "origin added", plan: types.StringValue("pnt_20000000000000000002")},
		{name: "unknown origin adopted at apply", plan: types.StringUnknown()},
	} {
		t.Run(tt.name, func(t *testing.T) {
			prior, plan := machineUpdateModels(ctx, "running")
			prior.PointID, plan.PointID = types.StringNull(), tt.plan
			stub := &machineUpdateClient{updated: &client.Machine{ID: "mch_1", Name: "new", Kind: "oci", Phase: "running", WantedPhase: "running", CPUs: 1, MemoryBytes: 1024}}
			got, resp := runPartialUpdate(t, &machineResource{}, stub, prior, plan)
			if resp.Diagnostics.HasError() {
				t.Fatalf("adoption refused: %v", resp.Diagnostics)
			}
			// The metadata update ran; no source-changing RPC exists to have
			// sent anything else.
			if strings.Join(stub.calls, ",") != "update" {
				t.Fatalf("calls = %v, want the metadata update only", stub.calls)
			}
			if !got.PointID.Equal(tt.plan) {
				t.Fatalf("state point_id = %v, want the configured origin adopted", got.PointID)
			}
		})
	}
}

func TestDirectOCICreateCarriesCommandAndArgs(t *testing.T) {
	ctx := context.Background()
	plan := createMachinePlan(ctx, &client.Machine{Kind: "oci", Phase: "running", WantedPhase: "running", CPUs: 1, MemoryBytes: 1024, BootDiskID: "dsk_1"})
	plan.Command = types.ListValueMust(types.StringType, []attr.Value{types.StringValue("/bin/server")})
	plan.Args = types.ListValueMust(types.StringType, []attr.Value{types.StringValue("--foreground")})
	stub := createMachineStub()
	_, resp, _ := runMachineCreate(t, stub, plan)
	if resp.Diagnostics.HasError() {
		t.Fatalf("Create: %v", resp.Diagnostics)
	}
	if len(stub.spec.Command) != 1 || stub.spec.Command[0] != "/bin/server" || len(stub.spec.Args) != 1 || stub.spec.Args[0] != "--foreground" {
		t.Fatalf("command/args = %v/%v", stub.spec.Command, stub.spec.Args)
	}
}
