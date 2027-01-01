package provider

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"google.golang.org/grpc/codes"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

// The tests here cover the fixes to virtax_proven_change:
//   - a successful promotion leaves every leftover_* set empty while the
//     rollback point stays in the cluster, named by rollback_point_id,
//   - the rollback point survives an approve re-assert and a labels change,
//   - the promotion's retryable failures (staging, marker) keep status
//     proven so the next apply retries; a done-stamp failure after a
//     passing run ends needs_human instead (the change took effect),
//   - the done stamp holds the proof_id, not an anonymous "done",
//   - destroy removes the marker, its stamp and the staged script — only
//     what this change's proof owns,
//   - an omitted name lands as the proven-change base in state.

// leftoverIDs reads one leftover_* set's strings back.
func leftoverIDs(t *testing.T, s types.Set) []string {
	t.Helper()
	var d diag.Diagnostics
	out := stringsOfSet(context.Background(), s, &d)
	if d.HasError() {
		t.Fatalf("reading a leftover set back: %v", d)
	}
	return out
}

// promoteState runs create + approve over the fake and returns the promoted
// state.
func promoteState(t *testing.T, c client.Client, machineID string) provenChangeModel {
	t.Helper()
	got, diags := runProvenCreate(t, c, provenPlan(machineID))
	if diags.hasError() {
		t.Fatalf("create: %v", diags.diags)
	}
	out, udiags := runProvenUpdateApprove(t, c, got, got.ProofID.ValueString())
	if udiags.hasError() {
		t.Fatalf("update: %v", udiags.diags)
	}
	return out
}

// A promotion leaves nothing behind: every leftover_* set in the state is
// empty, and the cluster holds only production and the rollback point.
func TestProvenPromoteLeavesNoLeftovers(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	fs, h := fsHandler("echo promoted-by-test > /var/lib/demo/changed\n")
	f.handler = h

	out := promoteState(t, c, machineID)
	if out.Status.ValueString() != provenStatusPromoted {
		t.Errorf("status = %q, want promoted", out.Status.ValueString())
	}
	if ids := leftoverIDs(t, out.LeftoverForks); len(ids) != 0 {
		t.Errorf("leftover_forks = %v, want empty", ids)
	}
	if ids := leftoverIDs(t, out.LeftoverDisks); len(ids) != 0 {
		t.Errorf("leftover_disks = %v, want empty", ids)
	}
	if ids := leftoverIDs(t, out.LeftoverPoints); len(ids) != 0 {
		t.Errorf("leftover_points = %v, want empty", ids)
	}
	// The rollback point exists and is the only point.
	if left := len(f.points); left != 1 {
		t.Errorf("%d points in the cluster, want the rollback point only", left)
	}
	if _, ok := f.points[out.RollbackPointID.ValueString()]; !ok {
		t.Errorf("rollback point %q is not in the cluster", out.RollbackPointID.ValueString())
	}
	// No fork machine survived. The disks in the cluster are the rollback
	// point's own frozen boot disks (they go with the point, per the
	// cluster), never a helper fork's copy.
	if left := countMachines(f); left != 1 {
		t.Errorf("%d machines in the cluster, want only production", left)
	}
	for _, p := range f.points {
		for _, pd := range p.GetDisks() {
			if _, ok := f.disks[pd.GetDisk()]; !ok {
				t.Errorf("point %s's frozen disk %s is gone from the cluster", p.GetId(), pd.GetDisk())
			}
		}
	}
	for id := range f.disks {
		var inPoint bool
		for _, p := range f.points {
			for _, pd := range p.GetDisks() {
				if pd.GetDisk() == id {
					inPoint = true
				}
			}
		}
		if !inPoint {
			t.Errorf("disk %s is in the cluster but belongs to no point, want no helper disk left", id)
		}
	}
	_ = fs
}

// The rollback point survives an approve re-asserted on the promoted change
// (cleared, then set again): the no-op must not clean it away.
func TestProvenRollbackSurvivesApproveReAssert(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	_, h := fsHandler("echo promoted-by-test > /var/lib/demo/changed\n")
	f.handler = h

	promoted := promoteState(t, c, machineID)
	first := promoted.RollbackPointID.ValueString()

	cleared, udiags := runProvenUpdateClearApprove(t, c, promoted)
	if udiags.hasError() {
		t.Fatalf("clear: %v", udiags.diags)
	}
	out, udiags := runProvenUpdateApprove(t, c, cleared, promoted.ProofID.ValueString())
	if udiags.hasError() {
		t.Fatalf("re-asserted approve: %v", udiags.diags)
	}
	if out.RollbackPointID.ValueString() != first {
		t.Errorf("rollback point changed on the re-asserted approve: %q -> %q", first, out.RollbackPointID.ValueString())
	}
	if ids := leftoverIDs(t, out.LeftoverPoints); len(ids) != 0 {
		t.Errorf("leftover_points = %v, want the rollback point out of it", ids)
	}
	if _, ok := f.points[first]; !ok {
		t.Error("the rollback point did not survive the re-asserted approve")
	}
}

// The rollback point also survives an approve whose plan carries different
// labels: an Update applies labels in place and must not treat the rollback
// point as a stale leftover.
func TestProvenRollbackSurvivesLabelsChange(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	_, h := fsHandler("echo promoted-by-test > /var/lib/demo/changed\n")
	f.handler = h

	promoted := promoteState(t, c, machineID)
	first := promoted.RollbackPointID.ValueString()

	// Re-assert the approve with different labels in the plan.
	ctx := context.Background()
	plan := promoted
	plan.Approve = types.StringValue(promoted.ProofID.ValueString())
	labels, ld := types.MapValueFrom(ctx, types.StringType, map[string]string{"team": "changed"})
	if ld.HasError() {
		t.Fatalf("labels: %v", ld)
	}
	plan.Labels = labels

	r := &provenChangeResource{}
	sch := schemaOf(t, r)
	configure(t, r, c)
	st := tfsdk.State{Schema: sch}
	if diags := st.Set(ctx, promoted); diags.HasError() {
		t.Fatalf("state: %v", diags)
	}
	planned := tfsdk.Plan{Schema: sch}
	if diags := planned.Set(ctx, plan); diags.HasError() {
		t.Fatalf("plan: %v", diags)
	}
	resp := &resource.UpdateResponse{State: tfsdk.State{Schema: sch, Raw: st.Raw}}
	r.Update(ctx, resource.UpdateRequest{
		Config: tfsdk.Config{Schema: sch, Raw: planned.Raw}, Plan: planned, State: st,
	}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("update with a labels change: %v", resp.Diagnostics)
	}
	var out provenChangeModel
	if diags := resp.State.Get(ctx, &out); diags.HasError() {
		t.Fatalf("resulting state: %v", diags)
	}
	if out.RollbackPointID.ValueString() != first {
		t.Errorf("rollback point changed on the labels change: %q -> %q", first, out.RollbackPointID.ValueString())
	}
	if _, ok := f.points[first]; !ok {
		t.Error("the rollback point did not survive the labels change")
	}
	if !out.Labels.Equal(labels) {
		t.Error("the state did not take the plan's labels")
	}
}

// A staging failure (the script write dies) keeps status proven: the proof
// stands, and the next apply retries the promotion and finishes it.
func TestProvenStageFailureIsRetryable(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	fs, h := fsHandler("echo promoted-by-test > /var/lib/demo/changed\n")
	f.handler = h

	got, diags := runProvenCreate(t, c, provenPlan(machineID))
	if diags.hasError() {
		t.Fatalf("create: %v", diags.diags)
	}
	proof := got.ProofID.ValueString()

	// The script write on production fails with a transport error.
	f.handler = func(e *fakeExec) fakeExecAnswer {
		if e.Machine == machineID && strings.Contains(strings.Join(e.Command, " "), `cat > "`) {
			return fakeExecAnswer{errCode: codes.Unavailable}
		}
		return h(e)
	}
	failed, udiags := runProvenUpdateApprove(t, c, got, proof)
	if !udiags.hasError() || !udiags.errorNames("Stage the change script on production failed") {
		t.Fatalf("update diags = %v, want a staging failure", udiags.diags)
	}
	if failed.Status.ValueString() != provenStatusProven {
		t.Errorf("status = %q after a staging failure, want proven (retryable)", failed.Status.ValueString())
	}
	if failed.RollbackPointID.ValueString() == "" {
		t.Error("no rollback point after a staging failure")
	}

	// The next apply retries and promotes.
	f.handler = h
	out, udiags := runProvenUpdateApprove(t, c, failed, proof)
	if udiags.hasError() {
		t.Fatalf("retry after a staging failure: %v", udiags.diags)
	}
	if out.Status.ValueString() != provenStatusPromoted {
		t.Errorf("status = %q after the retry, want promoted", out.Status.ValueString())
	}
	if _, ok := fs.files[machineID][provenMarkerPath+".done"]; !ok {
		t.Error("no done stamp after the retry")
	}
}

// A done-stamp write failure after a passing run ends needs_human: the
// change has taken effect on production, so the script is not run again —
// the failed apply resets the approve, and a later apply is refused at the
// gate (needs_human) before anything runs.
func TestProvenStampFailureNeedsHuman(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	fs, h := fsHandler("echo promoted-by-test > /var/lib/demo/changed\n")
	f.handler = h

	got, diags := runProvenCreate(t, c, provenPlan(machineID))
	if diags.hasError() {
		t.Fatalf("create: %v", diags.diags)
	}
	proof := got.ProofID.ValueString()

	// The run passes, but the stamp write fails.
	f.handler = func(e *fakeExec) fakeExecAnswer {
		if e.Machine == machineID && strings.Contains(quotedPathAfter(strings.Join(e.Command, " "), `cat > "`), ".done") {
			return fakeExecAnswer{code: 1, stderr: []byte("disk full")}
		}
		return h(e)
	}
	failed, udiags := runProvenUpdateApprove(t, c, got, proof)
	if !udiags.hasError() || !udiags.errorNames("Write the promotion's done stamp failed") {
		t.Fatalf("update diags = %v, want a stamp-write failure", udiags.diags)
	}
	if failed.Status.ValueString() != provenStatusNeedsHuman {
		t.Errorf("status = %q after a stamp-write failure, want needs_human (the change took effect)", failed.Status.ValueString())
	}
	if failed.Approve.ValueString() != "" {
		t.Errorf("state approve = %q after the failed apply, want the state's old value reset", failed.Approve.ValueString())
	}
	rollback := failed.RollbackPointID.ValueString()
	if rollback == "" {
		t.Fatal("no rollback point after the stamp-write failure")
	}

	// The gate refuses the next apply before anything runs: a human decides.
	_, udiags = runProvenUpdateApprove(t, c, failed, proof)
	if !udiags.hasError() || !udiags.errorNames("Promotion refused") {
		t.Fatalf("apply after the stamp failure = %v, want the needs_human gate refusal", udiags.diags)
	}
	if fs.file(machineID, provenMarkerPath) != proof {
		t.Errorf("marker = %q, want the proof %q (the run's record stands)", fs.file(machineID, provenMarkerPath), proof)
	}
}

// The done stamp carries the proof_id, not an anonymous "done": a completed
// promotion's stamp is checkable proof of which change finished.
func TestProvenDoneStampHoldsProofID(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	fs, h := fsHandler("echo promoted-by-test > /var/lib/demo/changed\n")
	f.handler = h

	out := promoteState(t, c, machineID)
	if stamp := fs.file(machineID, provenMarkerPath+".done"); stamp != out.ProofID.ValueString() {
		t.Errorf("done stamp = %q, want the proof_id %q", stamp, out.ProofID.ValueString())
	}
}

// Destroy removes the promotion's files from production: the marker, its
// stamp and the staged script.
func TestProvenDestroyCleansProductionFiles(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	fs, h := fsHandler("echo promoted-by-test > /var/lib/demo/changed\n")
	f.handler = h

	out := promoteState(t, c, machineID)
	if fs.file(machineID, provenMarkerPath) == "" {
		t.Fatal("no marker before destroy")
	}
	if diags := runProvenDelete(t, c, out); diags.HasError() {
		t.Fatalf("destroy: %v", diags)
	}
	if got := fs.file(machineID, provenMarkerPath); got != "" {
		t.Errorf("marker = %q after destroy, want it removed", got)
	}
	if got := fs.file(machineID, provenMarkerPath+".done"); got != "" {
		t.Errorf("done stamp = %q after destroy, want it removed", got)
	}
	if got := fs.file(machineID, provenScriptPath); got != "" {
		t.Errorf("script = %q after destroy, want it removed", got)
	}
}

// A marker of another change survives this resource's destroy, and nothing
// on the machine is touched in that case: the marker names their promotion,
// and the script at the staged path is as likely theirs as ours — removing
// "our script" could pull the legs from under their change.
func TestProvenDestroyKeepsAnotherChangesMarker(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	fs, h := fsHandler("echo promoted-by-test > /var/lib/demo/changed\n")
	f.handler = h

	out := promoteState(t, c, machineID)
	// Another change's marker replaces ours on the machine; their script
	// sits at the same staged path.
	fs.put(machineID, provenMarkerPath, "someoneelses01")
	fs.put(machineID, provenMarkerPath+".done", "someoneelses01")
	fs.put(machineID, provenScriptPath, "echo their change\n")
	if diags := runProvenDelete(t, c, out); diags.HasError() {
		t.Fatalf("destroy: %v", diags)
	}
	if got := fs.file(machineID, provenMarkerPath); got != "someoneelses01" {
		t.Errorf("another change's marker = %q after destroy, want it kept", got)
	}
	if got := fs.file(machineID, provenMarkerPath+".done"); got != "someoneelses01" {
		t.Errorf("another change's stamp = %q after destroy, want it kept", got)
	}
	if got := fs.file(machineID, provenScriptPath); got != "echo their change\n" {
		t.Errorf("the staged path = %q after destroy, want it untouched", got)
	}
}

// An omitted name lands in state as the base the helpers were named on.
func TestProvenNameOmittedNormalizesInState(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	f.handler = agentHandler(t, "echo proven-by-test > /var/lib/demo/changed\n", nil)
	plan := provenPlan(machineID)
	plan.Name = types.StringNull()
	got, diags := runProvenCreate(t, c, plan)
	if diags.hasError() {
		t.Fatalf("create: %v", diags.diags)
	}
	if got.Name.ValueString() != provenNameBase {
		t.Errorf("state name = %q, want %q after a create with the name omitted", got.Name.ValueString(), provenNameBase)
	}
}

// failCreate's tainted state carries the normalized name too: an omitted
// name never stays unknown in a state that went out with leftovers.
func TestProvenFailCreateNormalizesName(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	f.handler = func(e *fakeExec) fakeExecAnswer {
		if strings.Contains(strings.Join(e.Command, " "), "change-artifacts") {
			return fakeExecAnswer{code: 1, stderr: []byte("agent: no script this time")}
		}
		return fakeExecAnswer{}
	}
	stub := &failRemoveClient{Client: c}
	plan := provenPlan(machineID)
	plan.Name = types.StringNull()
	got, diags := runProvenCreateClient(t, stub, plan)
	if !diags.hasError() || !diags.errorNames("Agent run failed") {
		t.Fatalf("create diags = %v, want an Agent run failed error", diags.diags)
	}
	if got.Name.ValueString() != provenNameBase {
		t.Errorf("state name = %q, want %q after a failed create with the name omitted", got.Name.ValueString(), provenNameBase)
	}
	if ids := leftoverIDs(t, got.LeftoverForks); len(ids) == 0 {
		t.Error("the failed create left no leftovers in state, want the tainted sets")
	}
}
