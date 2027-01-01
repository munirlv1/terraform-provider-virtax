package provider

import (
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
)

// The tests here cover the third round of fixes to virtax_proven_change:
//   - a verify-read failure after a passing run stays proven and the next
//     approved apply completes the record as an already-promoted no-op,
//   - a marker moved after a passing run ends needs_human: no apply runs
//     the script again over a change that already took effect.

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
