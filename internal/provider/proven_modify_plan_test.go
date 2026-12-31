package provider

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// An approve combined with a replacement (machine_id/task/agent_command/check
// changed) must fail at PLAN, not at the apply's create — the destroy half of
// the replacement runs before that create would refuse, removing the marker,
// the rollback point and the proof record nobody asked to remove.
func TestProvenModifyPlanRefusesApproveOnReplacement(t *testing.T) {
	ctx := context.Background()
	r := &provenChangeResource{}
	sch := schemaOf(t, r)
	configure(t, r, nil)

	state := provenChangeModel{
		ID: types.StringValue("pcv-aaaaaaaaaaaa"), MachineID: types.StringValue("mch_1"),
		Task: types.StringValue("t"), AgentCommand: types.StringValue("c"), Check: types.StringValue(strings.Repeat("k", 40)),
		Script: types.StringValue("s"), ProofID: types.StringValue("aaaaaaaaaaaa"),
		Status: types.StringValue(provenStatusProven), Name: types.StringNull(),
		Labels: types.MapNull(types.StringType), Tags: types.ListNull(types.StringType),
		LeftoverForks: types.SetNull(types.StringType), LeftoverDisks: types.SetNull(types.StringType),
		LeftoverPoints: types.SetNull(types.StringType),
	}
	plan := state
	plan.MachineID = types.StringValue("mch_2") // the replacement
	plan.Approve = types.StringValue("aaaaaaaaaaaa")

	st := tfsdk.State{Schema: sch}
	if diags := st.Set(ctx, state); diags.HasError() {
		t.Fatalf("state: %v", diags)
	}
	planned := tfsdk.Plan{Schema: sch}
	if diags := planned.Set(ctx, plan); diags.HasError() {
		t.Fatalf("plan: %v", diags)
	}
	resp := &resource.ModifyPlanResponse{Plan: tfsdk.Plan{Schema: sch, Raw: planned.Raw}}
	(&provenChangeResource{}).ModifyPlan(ctx, resource.ModifyPlanRequest{
		Config: tfsdk.Config{Schema: sch, Raw: planned.Raw}, Plan: planned, State: st,
	}, resp)
	if !resp.Diagnostics.HasError() {
		t.Fatal("the replacement + approve plan was not refused at plan time")
	}
	if got := resp.Diagnostics.Errors()[0].Summary(); got != "Approve cannot ride a replacement" {
		t.Fatalf("summary = %q", got)
	}
}

// The same replacement with the approve unchanged (the state's value) plans:
// the create refuses nothing when approve is absent, and the destroy is what
// the operator asked for.
func TestProvenModifyPlanAllowsReplacementWithoutApprove(t *testing.T) {
	ctx := context.Background()
	r := &provenChangeResource{}
	sch := schemaOf(t, r)
	configure(t, r, nil)

	state := provenChangeModel{
		ID: types.StringValue("pcv-aaaaaaaaaaaa"), MachineID: types.StringValue("mch_1"),
		Task: types.StringValue("t"), AgentCommand: types.StringValue("c"), Check: types.StringValue(strings.Repeat("k", 40)),
		Script: types.StringValue("s"), ProofID: types.StringValue("aaaaaaaaaaaa"),
		Status: types.StringValue(provenStatusProven), Name: types.StringNull(),
		Labels: types.MapNull(types.StringType), Tags: types.ListNull(types.StringType),
		LeftoverForks: types.SetNull(types.StringType), LeftoverDisks: types.SetNull(types.StringType),
		LeftoverPoints: types.SetNull(types.StringType),
	}
	plan := state
	plan.MachineID = types.StringValue("mch_2")
	plan.Approve = types.StringNull() // config omits approve: nothing rides

	st := tfsdk.State{Schema: sch}
	if diags := st.Set(ctx, state); diags.HasError() {
		t.Fatalf("state: %v", diags)
	}
	planned := tfsdk.Plan{Schema: sch}
	if diags := planned.Set(ctx, plan); diags.HasError() {
		t.Fatalf("plan: %v", diags)
	}
	resp := &resource.ModifyPlanResponse{Plan: tfsdk.Plan{Schema: sch, Raw: planned.Raw}}
	(&provenChangeResource{}).ModifyPlan(ctx, resource.ModifyPlanRequest{
		Config: tfsdk.Config{Schema: sch, Raw: planned.Raw}, Plan: planned, State: st,
	}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("a replacement without an approve must plan: %v", resp.Diagnostics)
	}
}
