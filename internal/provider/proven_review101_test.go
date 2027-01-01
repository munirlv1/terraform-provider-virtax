package provider

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"google.golang.org/grpc/codes"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
	machinepb "github.com/munirlv1/terraform-provider-virtax/internal/gen/machinepb"
)

// The tests here cover the third round of fixes to virtax_proven_change:
//   - the replace guard reads null and "" as the same "no approve" (a failed
//     apply leaves "" in the state; an omitted approve plans null), so the
//     documented replace-after-needs_human recovery plans,
//   - the empty-approve no-op mirrors the plan's approve shape instead of
//     pinning "", so null and "" converge instead of diffing forever,
//   - a verify-read failure after a passing run stays proven and the next
//     approved apply completes the record as an already-promoted no-op,
//   - a marker moved after a passing run ends needs_human: no apply runs
//     the script again over a change that already took effect,
//   - Read on a machine whose phase cannot serve the exec stream warns
//     instead of failing every refresh with a read error.

// --- the replace guard: null and "" are the same "no approve" --------------

// A replacement whose state holds the "" a failed apply left and whose plan
// omits the approve (null) plans: the two shapes are the same "no approve",
// and refusing them would block the documented recovery from needs_human —
// replace the resource for a fresh proof, approve left out.
func TestProvenModifyPlanAllowsReplacementOverEmptyStateApprove(t *testing.T) {
	ctx := context.Background()
	r := &provenChangeResource{}
	sch := schemaOf(t, r)
	configure(t, r, nil)

	for name, planApprove := range map[string]types.String{
		"omitted approve": types.StringNull(),
		"empty approve":   types.StringValue(""),
	} {
		t.Run(name, func(t *testing.T) {
			state := provenChangeModel{
				ID: types.StringValue("pcv-aaaaaaaaaaaa"), MachineID: types.StringValue("mch_1"),
				Task: types.StringValue("t"), AgentCommand: types.StringValue("c"), Check: types.StringValue(strings.Repeat("k", 40)),
				Script: types.StringValue("s"), ProofID: types.StringValue("aaaaaaaaaaaa"),
				Status: types.StringValue(provenStatusNeedsHuman),
				// The approve a failed apply left in the state.
				Approve: types.StringValue(""),
				Name:    types.StringNull(),
				Labels:  types.MapNull(types.StringType), Tags: types.ListNull(types.StringType),
				LeftoverForks: types.SetNull(types.StringType), LeftoverDisks: types.SetNull(types.StringType),
				LeftoverPoints: types.SetNull(types.StringType),
			}
			plan := state
			plan.MachineID = types.StringValue("mch_2") // the replacement
			plan.Approve = planApprove

			st := tfsdk.State{Schema: sch}
			if diags := st.Set(ctx, state); diags.HasError() {
				t.Fatalf("state: %v", diags)
			}
			planned := tfsdk.Plan{Schema: sch}
			if diags := planned.Set(ctx, plan); diags.HasError() {
				t.Fatalf("plan: %v", diags)
			}
			resp := &resource.ModifyPlanResponse{Plan: tfsdk.Plan{Schema: sch, Raw: planned.Raw}}
			(r).ModifyPlan(ctx, resource.ModifyPlanRequest{
				Config: tfsdk.Config{Schema: sch, Raw: planned.Raw}, Plan: planned, State: st,
			}, resp)
			if resp.Diagnostics.HasError() {
				t.Fatalf("a replacement carrying no approve must plan: %v", resp.Diagnostics)
			}
		})
	}
}

// An approve that may still carry a value — an unknown the configuration
// resolves later — rides into the replacement's create and is refused at
// plan, exactly like a set one.
func TestProvenModifyPlanRefusesUnknownApproveOnReplacement(t *testing.T) {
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
	plan.Approve = types.StringUnknown()

	st := tfsdk.State{Schema: sch}
	if diags := st.Set(ctx, state); diags.HasError() {
		t.Fatalf("state: %v", diags)
	}
	planned := tfsdk.Plan{Schema: sch}
	if diags := planned.Set(ctx, plan); diags.HasError() {
		t.Fatalf("plan: %v", diags)
	}
	resp := &resource.ModifyPlanResponse{Plan: tfsdk.Plan{Schema: sch, Raw: planned.Raw}}
	(r).ModifyPlan(ctx, resource.ModifyPlanRequest{
		Config: tfsdk.Config{Schema: sch, Raw: planned.Raw}, Plan: planned, State: st,
	}, resp)
	if !resp.Diagnostics.HasError() {
		t.Fatal("an unknown approve on a replacement was not refused at plan time")
	}
	if got := resp.Diagnostics.Errors()[0].Summary(); got != "Approve cannot ride a replacement" {
		t.Fatalf("summary = %q", got)
	}
}

// --- the empty-approve no-op mirrors the plan's approve shape --------------

// runProvenUpdateWithApprove runs one Update whose plan carries the given
// approve value over the given state (everything else unchanged).
func runProvenUpdateWithApprove(t *testing.T, c client.Client, state provenChangeModel, approve types.String) (provenChangeModel, diagSet) {
	t.Helper()
	ctx := context.Background()
	r := &provenChangeResource{}
	sch := schemaOf(t, r)
	configure(t, r, c)
	st := tfsdk.State{Schema: sch}
	if diags := st.Set(ctx, state); diags.HasError() {
		t.Fatalf("state: %v", diags)
	}
	plan := state
	plan.Approve = approve
	planned := tfsdk.Plan{Schema: sch}
	if diags := planned.Set(ctx, plan); diags.HasError() {
		t.Fatalf("plan: %v", diags)
	}
	resp := &resource.UpdateResponse{State: tfsdk.State{Schema: sch, Raw: st.Raw}}
	r.Update(ctx, resource.UpdateRequest{
		Config: tfsdk.Config{Schema: sch, Raw: planned.Raw}, Plan: planned, State: st,
	}, resp)
	var got provenChangeModel
	if resp.State.Raw.IsNull() {
		return got, diagSet{resp.Diagnostics}
	}
	if diags := resp.State.Get(ctx, &got); diags.HasError() {
		t.Fatalf("resulting state: %v", diags)
	}
	return got, diagSet{resp.Diagnostics}
}

// The empty-approve no-op writes the plan's approve shape, not a pinned "":
// an omitted approve plans null, and "" over that null would never converge
// — every later apply of the unchanged configuration would plan the same
// in-place diff. Both directions converge here: state "" over plan null
// lands null, state null over plan "" lands "".
func TestProvenClearApproveMirrorsPlanShape(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	_, h := fsHandler("echo promoted-by-test > /var/lib/demo/changed\n")
	f.handler = h
	promoted := promoteState(t, c, machineID)

	cases := []struct {
		name     string
		plan     types.String
		wantNull bool
	}{
		{"omitted approve plans null, state holds empty", types.StringNull(), true},
		{"empty approve plans empty, state holds null", types.StringValue(""), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// The state's approve starts at the opposite shape each time.
			state := promoted
			if tc.wantNull {
				state.Approve = types.StringValue("")
			} else {
				state.Approve = types.StringNull()
			}
			out, udiags := runProvenUpdateWithApprove(t, c, state, tc.plan)
			if udiags.hasError() {
				t.Fatalf("clear approve: %v", udiags.diags)
			}
			if out.Status.ValueString() != provenStatusPromoted {
				t.Errorf("status = %q, want promoted kept on the cleared approve", out.Status.ValueString())
			}
			if out.Approve.IsNull() != tc.wantNull {
				t.Errorf("state approve = %v (null: %v), want null: %v", out.Approve, out.Approve.IsNull(), tc.wantNull)
			}
		})
	}
}

// --- the post-run verify failure completes without a re-run ----------------

// A failure of the post-run verify read (the marker read-back after the
// run passed and the stamp landed) keeps status proven: the promotion
// stands, only its verification is missing. The approve resets so the next
// apply of the unchanged configuration plans a diff, and that apply is the
// already-promoted no-op — it verifies the record and runs nothing.
func TestProvenVerifyReadFailureStaysProvenAndNextApplyCompletes(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	fs, h := fsHandler("echo promoted-by-test > /var/lib/demo/changed\n")
	f.handler = h

	got, diags := runProvenCreate(t, c, provenPlan(machineID))
	if diags.hasError() {
		t.Fatalf("create: %v", diags.diags)
	}
	proof := got.ProofID.ValueString()

	// Fail the marker read-back only once the marker exists: the pre-run
	// marker read (no marker yet) is served, the post-run verify read
	// (marker staged) fails with a transport error.
	f.handler = func(e *fakeExec) fakeExecAnswer {
		if e.Machine == machineID && strings.Contains(strings.Join(e.Command, " "), "nomarker") &&
			fs.file(machineID, provenMarkerPath) != "" {
			return fakeExecAnswer{errCode: codes.Unavailable}
		}
		return h(e)
	}
	failed, udiags := runProvenUpdateApprove(t, c, got, proof)
	if !udiags.hasError() || !udiags.errorNames("Verify promotion marker failed") {
		t.Fatalf("update diags = %v, want a verify-read failure", udiags.diags)
	}
	if failed.Status.ValueString() != provenStatusProven {
		t.Errorf("status = %q after the verify failure, want proven (the run passed and the stamp landed)", failed.Status.ValueString())
	}
	if failed.Approve.ValueString() != "" {
		t.Errorf("state approve = %q after the failed apply, want the state's old value reset", failed.Approve.ValueString())
	}
	if stamp := fs.file(machineID, provenMarkerPath+".done"); stamp != proof {
		t.Errorf("done stamp = %q, want the proof %q (the record is complete)", stamp, proof)
	}

	// The next apply of the unchanged configuration: the stamp beside the
	// marker makes it the already-promoted no-op, and no script runs.
	runsBefore := 0
	for _, e := range f.execRecord() {
		if e.Machine == machineID && strings.Contains(strings.Join(e.Command, " "), "if [ ! -f ") {
			runsBefore++
		}
	}
	f.handler = h
	out, udiags := runProvenUpdateApprove(t, c, failed, proof)
	if udiags.hasError() {
		t.Fatalf("the completing apply failed: %v", udiags.diags)
	}
	if out.Status.ValueString() != provenStatusPromoted {
		t.Errorf("status = %q after the completing apply, want promoted", out.Status.ValueString())
	}
	if out.Approve.ValueString() != proof {
		t.Errorf("state approve = %q, want the plan's approve %q recorded", out.Approve.ValueString(), proof)
	}
	runsAfter := 0
	for _, e := range f.execRecord() {
		if e.Machine == machineID && strings.Contains(strings.Join(e.Command, " "), "if [ ! -f ") {
			runsAfter++
		}
	}
	if runsAfter != runsBefore {
		t.Errorf("the completing apply ran the production script %d -> %d times, want no run", runsBefore, runsAfter)
	}
}

// --- a marker moved after the run is needs_human, never a re-run -----------

// The run passed but the marker did not survive it (something on the machine
// moved it): the record the whole protocol stands on is gone, re-running the
// script cannot help and would decide over a production the change already
// took effect on. The status ends needs_human, the approve resets, and the
// next apply is refused at the gate before anything runs.
func TestProvenMovedMarkerAfterRunNeedsHuman(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	fs, h := fsHandler("echo promoted-by-test > /var/lib/demo/changed\n")
	f.handler = h

	got, diags := runProvenCreate(t, c, provenPlan(machineID))
	if diags.hasError() {
		t.Fatalf("create: %v", diags.diags)
	}
	proof := got.ProofID.ValueString()

	// The verify read-back answers another change's content once the marker
	// exists: the pre-run read (no marker) is served normally.
	f.handler = func(e *fakeExec) fakeExecAnswer {
		if e.Machine == machineID && strings.Contains(strings.Join(e.Command, " "), "nomarker") &&
			fs.file(machineID, provenMarkerPath) != "" {
			return fakeExecAnswer{stdout: []byte("movedproof000")}
		}
		return h(e)
	}
	failed, udiags := runProvenUpdateApprove(t, c, got, proof)
	if !udiags.hasError() || !udiags.errorNames("Promotion marker does not hold the proof") {
		t.Fatalf("update diags = %v, want a moved-marker failure", udiags.diags)
	}
	if failed.Status.ValueString() != provenStatusNeedsHuman {
		t.Errorf("status = %q after the moved marker, want needs_human", failed.Status.ValueString())
	}
	if failed.Approve.ValueString() != "" {
		t.Errorf("state approve = %q after the failed apply, want the state's old value reset", failed.Approve.ValueString())
	}
	if failed.RollbackPointID.ValueString() == "" {
		t.Error("no rollback point after the moved-marker failure")
	}

	// The gate refuses the next apply before anything runs.
	runsBefore := 0
	for _, e := range f.execRecord() {
		if e.Machine == machineID && strings.Contains(strings.Join(e.Command, " "), "if [ ! -f ") {
			runsBefore++
		}
	}
	_, udiags = runProvenUpdateApprove(t, c, failed, proof)
	if !udiags.hasError() || !udiags.errorNames("Promotion refused") {
		t.Fatalf("apply after the moved marker = %v, want the needs_human gate refusal", udiags.diags)
	}
	runsAfter := 0
	for _, e := range f.execRecord() {
		if e.Machine == machineID && strings.Contains(strings.Join(e.Command, " "), "if [ ! -f ") {
			runsAfter++
		}
	}
	if runsAfter != runsBefore {
		t.Errorf("the apply after the moved marker ran the production script %d -> %d times, want no rerun", runsBefore, runsAfter)
	}
}

// --- Read on a machine that cannot serve the exec stream -------------------

// A stopped, paused or hibernated machine fails every marker read. That is
// the machine's power state, not drift in the promotion record: Read warns
// and keeps the state instead of failing every refresh with a read error.
func TestProvenReadStoppedMachineWarnsInsteadOfErroring(t *testing.T) {
	for _, phase := range []struct {
		name string
		pb   machinepb.Phase
	}{
		{"stopped", machinepb.Phase_PHASE_STOPPED},
		{"paused", machinepb.Phase_PHASE_PAUSED},
		{"hibernated", machinepb.Phase_PHASE_HIBERNATED},
	} {
		t.Run(phase.name, func(t *testing.T) {
			f, c := newFakeCluster(t)
			machineID := seedProvenMachine(f)
			_, h := fsHandler("echo promoted-by-test > /var/lib/demo/changed\n")
			f.handler = h
			out := promoteState(t, c, machineID)

			f.mu.Lock()
			f.machines[machineID].Phase = phase.pb
			f.machines[machineID].Wanted = phase.pb
			f.mu.Unlock()

			got, diags := runProvenRead(t, c, out)
			if diags.HasError() {
				t.Fatalf("read diags = %v, want a warning, not an error", diags)
			}
			if !diagWarnings(diags, "Machine is not running") {
				t.Errorf("diagnostics = %v, want a not-running warning", diags)
			}
			if got.Status.ValueString() != out.Status.ValueString() {
				t.Errorf("status = %q, want the state kept as it was (%q)", got.Status.ValueString(), out.Status.ValueString())
			}
		})
	}
}

// A running machine still gets the full marker verification: the warning
// path must not have loosened the drift checks.
func TestProvenReadRunningMachineStillVerifies(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	fs, h := fsHandler("echo promoted-by-test > /var/lib/demo/changed\n")
	f.handler = h
	out := promoteState(t, c, machineID)
	fs.put(machineID, provenMarkerPath, "otherproof00")

	_, diags := runProvenRead(t, c, out)
	if !diagWarnings(diags, "Promotion marker holds another change") {
		t.Errorf("diagnostics = %v, want the another-marker warning on a running machine", diags)
	}
}
