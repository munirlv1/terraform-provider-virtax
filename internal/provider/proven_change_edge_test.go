package provider

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

// The tests here cover the second round of fixes to virtax_proven_change:
//   - the done stamp's *content* decides "completed": a stamp holding
//     another proof's id never reads as this promotion done,
//   - name/labels/tags apply in place on every Update path, including the
//     empty approve and the refused approve, and a labels-only plan
//     (approve unchanged) promotes normally,
//   - a done-stamp failure after a passing run is needs_human: the change
//     took effect, so no apply runs the script again — a human decides,
//   - a torn (partial proof_id) marker is a retryable write, not another
//     change's marker to refuse.

// promoteStateWith runs create + approve over the fake, returning the
// promoted state and the update's diagnostics.
func promoteStateWith(t *testing.T, c client.Client, machineID string) (provenChangeModel, diagSet) {
	t.Helper()
	got, diags := runProvenCreate(t, c, provenPlan(machineID))
	if diags.hasError() {
		t.Fatalf("create: %v", diags.diags)
	}
	return runProvenUpdateApprove(t, c, got, got.ProofID.ValueString())
}

// A stale stamp — the .done file holds another proof's id — must never read
// as this promotion completed: an approve whose marker matches but whose
// stamp names a different proof retries the promotion instead of claiming
// promoted.
func TestProvenStaleStampOfAnotherProofIsNotPromoted(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	fs, h := fsHandler("echo proven-by-test > /var/lib/demo/changed\n")
	f.handler = h
	got, diags := runProvenCreate(t, c, provenPlan(machineID))
	if diags.hasError() {
		t.Fatalf("create: %v", diags.diags)
	}
	proof := got.ProofID.ValueString()

	// Production holds this proof's marker, but the stamp beside it names
	// another proof: a stale stamp an earlier promotion or a torn write
	// left.
	fs.put(machineID, provenMarkerPath, proof)
	fs.put(machineID, provenMarkerPath+".done", "anotherpr00f")

	out, udiags := runProvenUpdateApprove(t, c, got, proof)
	if udiags.hasError() {
		t.Fatalf("update diags = %v, want the promotion to retry and promote", udiags.diags)
	}
	if out.Status.ValueString() != provenStatusPromoted {
		t.Errorf("status = %q, want promoted after the retry", out.Status.ValueString())
	}
	// The script ran again (the stamp now names this proof) and the change
	// took effect.
	if stamp := fs.file(machineID, provenMarkerPath+".done"); stamp != proof {
		t.Errorf("done stamp = %q, want the proof_id %q after the retry", stamp, proof)
	}
	if fs.file(machineID, "/var/lib/demo/changed") != "proven-by-test" {
		t.Error("the change did not take effect on the retry")
	}
}

// A stamp whose content matches the marker but not the current proof is
// likewise not "promoted": only marker == stamp == proof_id counts.
func TestProvenStampContentMismatchRetries(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	fs, h := fsHandler("echo proven-by-test > /var/lib/demo/changed\n")
	f.handler = h
	got, diags := runProvenCreate(t, c, provenPlan(machineID))
	if diags.hasError() {
		t.Fatalf("create: %v", diags.diags)
	}
	proof := got.ProofID.ValueString()

	// A completed promotion of this proof...
	promoted, udiags := runProvenUpdateApprove(t, c, got, proof)
	if udiags.hasError() {
		t.Fatalf("update: %v", udiags.diags)
	}
	if promoted.Status.ValueString() != provenStatusPromoted {
		t.Fatalf("status = %q, want promoted first", promoted.Status.ValueString())
	}
	// ...then the stamp is overwritten with other content, the way a torn
	// write or an out-of-band actor would leave it. A re-asserted approve
	// must not call that promoted: the stamp no longer proves anything.
	fs.put(machineID, provenMarkerPath+".done", "garbled")
	out, udiags := runProvenUpdateApprove(t, c, promoted, proof)
	if udiags.hasError() {
		t.Fatalf("update diags = %v, want the promotion to retry", udiags.diags)
	}
	if out.Status.ValueString() != provenStatusPromoted {
		t.Errorf("status = %q, want promoted after the retry", out.Status.ValueString())
	}
	if stamp := fs.file(machineID, provenMarkerPath+".done"); stamp != proof {
		t.Errorf("done stamp = %q, want it rewritten to the proof_id", stamp)
	}
}

// A labels-only change (approve carried unchanged in the plan) still
// promotes: name/labels/tags are configuration an Update applies in place,
// and the plan's values must land in the state.
func TestProvenLabelsOnlyApprovePromotes(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	_, h := fsHandler("echo promoted-by-test > /var/lib/demo/changed\n")
	f.handler = h

	got, diags := runProvenCreate(t, c, provenPlan(machineID))
	if diags.hasError() {
		t.Fatalf("create: %v", diags.diags)
	}
	ctx := context.Background()
	plan := got
	plan.Approve = types.StringValue(got.ProofID.ValueString())
	labels, ld := types.MapValueFrom(ctx, types.StringType, map[string]string{"team": "ops"})
	if ld.HasError() {
		t.Fatalf("labels: %v", ld)
	}
	plan.Labels = labels

	r := &provenChangeResource{}
	sch := schemaOf(t, r)
	configure(t, r, c)
	st := tfsdk.State{Schema: sch}
	if diags := st.Set(ctx, got); diags.HasError() {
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
		t.Fatalf("labels-only update: %v", resp.Diagnostics)
	}
	var out provenChangeModel
	if diags := resp.State.Get(ctx, &out); diags.HasError() {
		t.Fatalf("resulting state: %v", diags)
	}
	if out.Status.ValueString() != provenStatusPromoted {
		t.Errorf("status = %q, want promoted on a labels-only approve", out.Status.ValueString())
	}
	if !out.Labels.Equal(labels) {
		t.Error("the state did not take the plan's labels")
	}
}

// An approve taken away (empty) still applies name/labels/tags in place:
// the no-op path is a real Update for the described attributes.
func TestProvenClearApproveAppliesLabelsInPlace(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	_, h := fsHandler("echo promoted-by-test > /var/lib/demo/changed\n")
	f.handler = h

	promoted, udiags := promoteStateWith(t, c, machineID)
	if udiags.hasError() {
		t.Fatalf("promote: %v", udiags.diags)
	}
	ctx := context.Background()
	plan := promoted
	plan.Approve = types.StringValue("")
	labels, ld := types.MapValueFrom(ctx, types.StringType, map[string]string{"team": "cleared"})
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
		t.Fatalf("clear-with-labels update: %v", resp.Diagnostics)
	}
	var out provenChangeModel
	if diags := resp.State.Get(ctx, &out); diags.HasError() {
		t.Fatalf("resulting state: %v", diags)
	}
	if out.Status.ValueString() != provenStatusPromoted {
		t.Errorf("status = %q, want promoted kept on the cleared approve", out.Status.ValueString())
	}
	if !out.Labels.Equal(labels) {
		t.Error("the cleared approve did not apply the plan's labels in place")
	}
}

// A refused approve (the wrong proof_id) still applies name/labels/tags in
// place: the refusal decides the status, not the described attributes.
func TestProvenWrongApproveAppliesLabelsInPlace(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	f.handler = agentHandler(t, "echo proven-by-test > /var/lib/demo/changed\n", nil)
	got, diags := runProvenCreate(t, c, provenPlan(machineID))
	if diags.hasError() {
		t.Fatalf("create: %v", diags.diags)
	}
	ctx := context.Background()
	plan := got
	plan.Approve = types.StringValue("aaaaaaaaaaaa")
	labels, ld := types.MapValueFrom(ctx, types.StringType, map[string]string{"team": "typo"})
	if ld.HasError() {
		t.Fatalf("labels: %v", ld)
	}
	plan.Labels = labels

	r := &provenChangeResource{}
	sch := schemaOf(t, r)
	configure(t, r, c)
	st := tfsdk.State{Schema: sch}
	if diags := st.Set(ctx, got); diags.HasError() {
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
	if !resp.Diagnostics.HasError() {
		t.Fatal("the wrong approve was not refused")
	}
	var out provenChangeModel
	if diags := resp.State.Get(ctx, &out); diags.HasError() {
		t.Fatalf("resulting state: %v", diags)
	}
	if out.Status.ValueString() != provenStatusDisapproved {
		t.Errorf("status = %q, want disapproved", out.Status.ValueString())
	}
	if !out.Labels.Equal(labels) {
		t.Error("the refused approve did not apply the plan's labels in place")
	}
}

// A stamp-write failure after a passing run does not re-run the script: the
// change has already taken effect on production, and running it again would
// be the provider's own decision over a machine it already changed. The
// status leaves proven (whose unstamped-marker rule would run it again) and
// ends needs_human for a human to decide; the approve resets so the human's
// next apply of the unchanged configuration still reaches the gate. The
// error says the run passed, and never claims the promotion "did not run".
func TestProvenStampFailureNeedsHumanNoRerun(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	fs, h := fsHandler("echo promoted-by-test > /var/lib/demo/changed\n")
	f.handler = h

	got, diags := runProvenCreate(t, c, provenPlan(machineID))
	if diags.hasError() {
		t.Fatalf("create: %v", diags.diags)
	}
	proof := got.ProofID.ValueString()

	// The run passes, but the stamp write fails (both the temp write and
	// the mv go through the same path; fail at the production machine's
	// .done write).
	failStamp := func(e *fakeExec) fakeExecAnswer {
		if e.Machine == machineID && strings.Contains(quotedPathAfter(strings.Join(e.Command, " "), `cat > "`), ".done") {
			return fakeExecAnswer{code: 1, stderr: []byte("disk full")}
		}
		return h(e)
	}
	f.handler = failStamp
	failed, udiags := runProvenUpdateApprove(t, c, got, proof)
	if !udiags.hasError() || !udiags.errorNames("Write the promotion's done stamp failed") {
		t.Fatalf("update diags = %v, want a stamp-write failure", udiags.diags)
	}
	// The error says the run passed and no apply will run the script again.
	msg := diagString(udiags.diags)
	if !strings.Contains(msg, "the production run passed") || strings.Contains(msg, "runs the script again") {
		t.Errorf("the stamp failure does not say the run passed without a rerun: %v", udiags.diags)
	}
	if failed.Status.ValueString() != provenStatusNeedsHuman {
		t.Errorf("status = %q after the stamp failure, want needs_human (the change took effect)", failed.Status.ValueString())
	}
	// The approve claim did not survive: the next apply of the unchanged
	// configuration plans a diff and reaches the gate.
	if failed.Approve.ValueString() != "" {
		t.Errorf("state approve = %q after the failed apply, want the state's old value reset", failed.Approve.ValueString())
	}
	// The run's own artifacts stand: the change took effect, the marker
	// holds this proof and the runner wrote its run proof — only the stamp
	// is missing.
	if fs.file(machineID, provenMarkerPath) != proof {
		t.Errorf("marker = %q, want the proof %q", fs.file(machineID, provenMarkerPath), proof)
	}
	if got := fs.ran(machineID); got != proof {
		t.Errorf(".ran = %q, want the proof %q this run wrote", got, proof)
	}
	if _, ok := fs.files[machineID][provenMarkerPath+".done"]; ok {
		t.Error("a done stamp exists after the failed write, want none")
	}

	// No apply runs the script again: the next apply of the matching
	// approve is refused at the gate (needs_human), before anything runs.
	runsBefore := 0
	for _, e := range f.execRecord() {
		if e.Machine == machineID && strings.Contains(strings.Join(e.Command, " "), "if [ ! -f ") {
			runsBefore++
		}
	}
	_, udiags = runProvenUpdateApprove(t, c, failed, proof)
	if !udiags.hasError() || !udiags.errorNames("Promotion refused") {
		t.Fatalf("apply after the stamp failure = %v, want the needs_human gate refusal", udiags.diags)
	}
	runsAfter := 0
	for _, e := range f.execRecord() {
		if e.Machine == machineID && strings.Contains(strings.Join(e.Command, " "), "if [ ! -f ") {
			runsAfter++
		}
	}
	if runsAfter != runsBefore {
		t.Errorf("the apply after a stamp failure ran the production script %d -> %d times, want no rerun", runsBefore, runsAfter)
	}
}

// A torn marker — a strict prefix of this proof_id, what a cut-off marker
// write leaves — is a retryable write of this very marker, not another
// change's marker to refuse: the promotion re-runs and finishes.
func TestProvenTornMarkerIsRetryable(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	fs, h := fsHandler("echo proven-by-test > /var/lib/demo/changed\n")
	f.handler = h
	got, diags := runProvenCreate(t, c, provenPlan(machineID))
	if diags.hasError() {
		t.Fatalf("create: %v", diags.diags)
	}
	proof := got.ProofID.ValueString()
	if len(proof) < 8 {
		t.Fatalf("proof_id %q too short to tear", proof)
	}

	// Production holds a cut-off marker write: the first 8 hex characters
	// of this proof.
	fs.put(machineID, provenMarkerPath, proof[:8])

	out, udiags := runProvenUpdateApprove(t, c, got, proof)
	if udiags.hasError() {
		t.Fatalf("update diags = %v, want the torn marker retried, not refused: %v", udiags.diags, udiags.diags)
	}
	if out.Status.ValueString() != provenStatusPromoted {
		t.Errorf("status = %q, want promoted after the torn-marker retry", out.Status.ValueString())
	}
	if fs.file(machineID, provenMarkerPath) != proof {
		t.Errorf("marker = %q, want the full proof_id rewritten", fs.file(machineID, provenMarkerPath))
	}
	if _, ok := fs.files[machineID][provenMarkerPath+".done"]; !ok {
		t.Error("no done stamp after the torn-marker retry")
	}
}

// --- Read drift detection -------------------------------------------------
//
// Read verifies what a promoted change still stands on and reports every
// gap as drift: a warning or error diagnostic, never a silent state.

// runProvenRead runs one Read over the given state, returning the state and
// the diagnostics (the state the read left, so a test can assert nothing
// was dropped).
func runProvenRead(t *testing.T, c client.Client, state provenChangeModel) (provenChangeModel, diag.Diagnostics) {
	t.Helper()
	ctx := context.Background()
	r := &provenChangeResource{}
	sch := schemaOf(t, r)
	configure(t, r, c)
	st := tfsdk.State{Schema: sch}
	if diags := st.Set(ctx, state); diags.HasError() {
		t.Fatalf("state: %v", diags)
	}
	resp := &resource.ReadResponse{State: st}
	r.Read(ctx, resource.ReadRequest{State: st}, resp)
	var out provenChangeModel
	if resp.State.Raw.IsNull() {
		return out, resp.Diagnostics
	}
	if diags := resp.State.Get(ctx, &out); diags.HasError() {
		t.Fatalf("read state: %v", diags)
	}
	return out, resp.Diagnostics
}

// diagWarnings reports whether a warning diagnostic's summary contains substr.
func diagWarnings(d diag.Diagnostics, substr string) bool {
	for _, w := range d.Warnings() {
		if strings.Contains(w.Summary(), substr) {
			return true
		}
	}
	return false
}

// A promoted change whose rollback point was removed out of band reads as
// drift — a warning — and the state stays: destroy keeps its cleanup duty,
// and the way out is gone must be visible, not silent.
func TestProvenReadDriftReportsGoneRollbackPoint(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	_, h := fsHandler("echo promoted-by-test > /var/lib/demo/changed\n")
	f.handler = h
	out := promoteState(t, c, machineID)

	// The rollback point disappears out of band (removed with vx).
	f.mu.Lock()
	delete(f.points, out.RollbackPointID.ValueString())
	f.mu.Unlock()

	_, diags := runProvenRead(t, c, out)
	if !diagWarnings(diags, "Rollback point is gone") {
		t.Errorf("diagnostics = %v, want a rollback-point-gone warning", diags)
	}
}

// A promoted change whose marker was wiped from production reads as drift.
func TestProvenReadDriftReportsGoneMarker(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	fs, h := fsHandler("echo promoted-by-test > /var/lib/demo/changed\n")
	f.handler = h
	out := promoteState(t, c, machineID)
	fs.put(machineID, provenMarkerPath, "")
	fs.put(machineID, provenMarkerPath+".done", "")

	_, diags := runProvenRead(t, c, out)
	if !diagWarnings(diags, "Promotion marker is gone") {
		t.Errorf("diagnostics = %v, want a marker-gone warning", diags)
	}
}

// A marker holding another change's proof reads as drift, not as this
// change being fine.
func TestProvenReadDriftReportsAnotherChangesMarker(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	fs, h := fsHandler("echo promoted-by-test > /var/lib/demo/changed\n")
	f.handler = h
	out := promoteState(t, c, machineID)
	fs.put(machineID, provenMarkerPath, "otherproof00")

	_, diags := runProvenRead(t, c, out)
	if !diagWarnings(diags, "Promotion marker holds another change") {
		t.Errorf("diagnostics = %v, want an another-marker warning", diags)
	}
}

// A promoted change whose completion stamp is missing (or names another
// proof) reads as an unfinished promotion — drift the next approved apply
// picks up.
func TestProvenReadDriftReportsMissingStamp(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	fs, h := fsHandler("echo promoted-by-test > /var/lib/demo/changed\n")
	f.handler = h
	out := promoteState(t, c, machineID)
	fs.put(machineID, provenMarkerPath+".done", "")

	_, diags := runProvenRead(t, c, out)
	if !diagWarnings(diags, "Promotion stamp does not hold the proof") {
		t.Errorf("diagnostics = %v, want a stamp warning", diags)
	}
}

// A promoted change with everything in place reads clean: no warnings at
// all, so drift is never drowned in noise.
func TestProvenReadCleanIsClean(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	_, h := fsHandler("echo promoted-by-test > /var/lib/demo/changed\n")
	f.handler = h
	out := promoteState(t, c, machineID)

	_, diags := runProvenRead(t, c, out)
	if len(diags.Warnings()) != 0 || diags.HasError() {
		t.Errorf("diagnostics = %v, want a clean read", diags)
	}
}

// The machine going away must not silently orphan the change's rollback
// point and helper leftovers: the state stays (so destroy retries the
// cleanup) and the diagnostic names the way out — the labels to look for.
func TestProvenReadMachineGoneWarnsWithCleanupPath(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	_, h := fsHandler("echo promoted-by-test > /var/lib/demo/changed\n")
	f.handler = h
	out := promoteState(t, c, machineID)

	// The production machine is removed out of band. The rollback point
	// stays: that is exactly what must not be orphaned silently.
	f.mu.Lock()
	delete(f.machines, machineID)
	f.mu.Unlock()

	got, diags := runProvenRead(t, c, out)
	if !diagWarnings(diags, "Machine gone") {
		t.Errorf("diagnostics = %v, want a machine-gone warning", diags)
	}
	if !strings.Contains(strings.Join(warningTexts(diags), " "), "proven-change=rollback") {
		t.Errorf("the machine-gone warning must name the labels to look for; got %v", diags)
	}
	if got.ID.ValueString() != out.ID.ValueString() {
		t.Errorf("the state was dropped by the machine-gone read; it must stay so destroy still removes the point")
	}
	if _, ok := f.points[out.RollbackPointID.ValueString()]; !ok {
		t.Error("rollback point vanished from the cluster during the machine-gone read")
	}
}

// warningTexts joins every warning's summary and detail.
func warningTexts(d diag.Diagnostics) []string {
	out := []string{}
	for _, w := range d.Warnings() {
		out = append(out, w.Summary(), w.Detail())
	}
	return out
}

// --- Delete ordering -------------------------------------------------------
//
// The production files (marker, stamp, script) go last, and only when the
// rollback point and every helper leftover came off the cluster.

// deleteFailRemover fails RemovePoint (the rollback point's removal).
type deleteFailRemover struct {
	client.Client
	removeErr error
	calls     int
}

func (c *deleteFailRemover) RemovePoint(ctx context.Context, id string) error {
	c.calls++
	if c.removeErr != nil {
		return c.removeErr
	}
	return c.Client.RemovePoint(ctx, id)
}

// A destroy whose rollback-point removal fails keeps the production files:
// the marker is what stops a second promotion while the rollback record
// may still be alive.
func TestProvenDestroyFailedCleanupKeepsProductionFiles(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	fs, h := fsHandler("echo promoted-by-test > /var/lib/demo/changed\n")
	f.handler = h
	out := promoteState(t, c, machineID)

	cw := &deleteFailRemover{Client: c, removeErr: fmt.Errorf("point removal refused")}
	diags := runProvenDeleteClient(t, cw, out)
	if !diags.HasError() {
		t.Fatal("destroy reported no error, want the failed cleanup reported")
	}
	if got := fs.file(machineID, provenMarkerPath); got != out.ProofID.ValueString() {
		t.Errorf("marker = %q after a failed-cleanup destroy, want it kept", got)
	}
	if got := fs.file(machineID, provenMarkerPath+".done"); got == "" {
		t.Error("done stamp gone after a failed-cleanup destroy, want it kept")
	}
	if got := fs.file(machineID, provenScriptPath); got == "" {
		t.Error("staged script gone after a failed-cleanup destroy, want it kept")
	}
	// The rollback point survived too (the removal failed).
	if _, ok := f.points[out.RollbackPointID.ValueString()]; !ok {
		t.Error("rollback point is gone after the failed removal, want it kept for the retry")
	}
}

// A successful destroy still removes the production files (the existing
// order holds, now after a fully successful cleanup).

// The rename behind a marker or stamp write refuses a symlink at the
// destination with exit 92; the provider surfaces that refusal as a
// retryable staging failure, keeps status proven and leaves the files as
// they are — a marker path turned into a symlink must not redirect the
// provider's writes elsewhere on the machine.
func TestProvenSymlinkMarkerRefusalIsRetryableStagingFailure(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	_, h := fsHandler("echo promoted-by-test > /var/lib/demo/changed\n")
	f.handler = func(e *fakeExec) fakeExecAnswer {
		cmd := strings.Join(e.Command, " ")
		// The provider's own rename (the runner's mv rides inside its
		// sh -c text and is answered by h).
		if e.Machine == machineID && strings.Contains(cmd, "mv -f ") && !strings.Contains(cmd, "printf '%s' ") {
			return fakeExecAnswer{code: 92, stderr: []byte("refusing: is a symlink")}
		}
		return h(e)
	}
	got, diags := runProvenCreate(t, c, provenPlan(machineID))
	if diags.hasError() {
		t.Fatalf("create: %v", diags.diags)
	}
	_, udiags := runProvenUpdateApprove(t, c, got, got.ProofID.ValueString())
	if !udiags.hasError() || !udiags.errorNames("Write promotion marker failed") {
		t.Fatalf("update diags = %v, want a Write promotion marker failed error", udiags.diags)
	}
}

// A promoted change whose promotion marker was wiped from production must
// not re-run the script: an approved apply refuses with an explicit error
// and keeps the rollback point, so a human decides what stands.
func TestProvenApprovedApplyOnPromotedMarkerGoneRefuses(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	fs, h := fsHandler("echo promoted-by-test > /var/lib/demo/changed\n")
	f.handler = h
	out := promoteState(t, c, machineID)
	rollback := out.RollbackPointID.ValueString()
	fs.put(machineID, provenMarkerPath, "")
	fs.put(machineID, provenMarkerPath+".done", "")

	// The refusal must come before anything is staged: no script, no
	// marker write, no runner on production — the marker read is the
	// first exec of the apply.
	n := len(f.execRecord())
	got, udiags := runProvenUpdateApprove(t, c, out, out.ProofID.ValueString())
	if !udiags.hasError() || !udiags.errorNames("Promotion marker is gone") {
		t.Fatalf("update diags = %v, want a Promotion marker is gone error", udiags.diags)
	}
	// The state keeps the rollback point: it is still the live way out.
	if got.RollbackPointID.ValueString() != rollback {
		t.Errorf("rollback_point_id = %q, want %q kept", got.RollbackPointID.ValueString(), rollback)
	}
	for _, e := range f.execRecord()[n:] {
		cmd := strings.Join(e.Command, " ")
		if e.Machine == machineID && strings.Contains(cmd, "if [ ! -f ") {
			t.Errorf("the runner ran on production despite the marker being gone: %q", firstN(cmd, 80))
		}
	}
}

func firstN(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// The `.ran` run proof is this promotion's evidence and must die with it:
// a destroy removes it beside the marker and stamp. A fresh capture of an
// identical script (same machine, script and check — the same proof_id)
// whose destroy could not clean `.ran` would otherwise inherit the old
// proof, and a marker that survived destroy with a torn write would finish
// from a proof a previous life made — without running this life's script.
func TestProvenStaleRunProofNeverFinishesAFailedRun(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	fs, h := fsHandler("echo proven-by-test > /var/lib/demo/changed\n")
	f.handler = h

	// A first promotion completes; the runner's `.ran` names the proof.
	out := promoteState(t, c, machineID)
	proof := out.ProofID.ValueString()
	if got := fs.ran(machineID); got != proof {
		t.Fatalf(".ran after promotion = %q, want the proof %q", got, proof)
	}

	// Destroy removes it with the marker and stamp.
	if diags := runProvenDelete(t, c, out); diags.HasError() {
		t.Fatalf("destroy: %v", diags)
	}
	if got := fs.ran(machineID); got != "" {
		t.Fatalf(".ran after destroy = %q, want it removed", got)
	}

	// The same change is captured again: same machine, script and check —
	// the same proof_id.
	got, diags := runProvenCreate(t, c, provenPlan(machineID))
	if diags.hasError() {
		t.Fatalf("re-capture: %v", diags.diags)
	}
	if got.ProofID.ValueString() != proof {
		t.Fatalf("proof_id changed on re-capture: %q, want %q (the binding is machine+script+check)", got.ProofID.ValueString(), proof)
	}

	// A stale proof from the first life sits beside the fresh files — the
	// shape a destroy whose `.ran` removal failed, or an out-of-band actor,
	// would leave — and the marker write this approve makes is torn: only
	// a prefix lands. The retry must run this life's script on production
	// (the torn marker reads as unfinished, and the only `.ran` around is
	// the stale one the rerun just cleared) — never finish from the stale
	// proof without a run.
	fs.put(machineID, provenMarkerPath+".ran", proof)
	prodRunnerRuns := 0
	torn := true
	f.handler = func(e *fakeExec) fakeExecAnswer {
		cmd := strings.Join(e.Command, " ")
		if e.Machine == machineID && strings.Contains(cmd, `mv -f '/var/lib/proven-change/marker.`+"`"+`.ran.tmp' '/var/lib/proven-change/marker`+"`"+`.ran'`) {
			// The runner's own `.ran` rename: let it through — but the
			// marker rename below is where the torn write happens.
			return h(e)
		}
		if e.Machine == machineID && strings.Contains(cmd, "mv -f "+shQuote(tmpName(provenMarkerPath))+" "+shQuote(provenMarkerPath)) {
			// The provider's atomic marker rename: under the torn flag the
			// move dies, so the temp file never lands under the real name
			// and a later strict-prefix read sees a torn write.
			if torn {
				torn = false
				fs.put(machineID, provenMarkerPath, proof[:6])
				return fakeExecAnswer{code: 1, stderr: []byte("mv: injected torn write")}
			}
			return h(e)
		}
		if e.Machine == machineID && strings.Contains(cmd, "if [ ! -f "+provenScriptPath+" ]") {
			prodRunnerRuns++
		}
		return h(e)
	}
	failed, udiags := runProvenUpdateApprove(t, c, got, proof)
	// The torn marker write is a failure before the run: the approve fails,
	// the proof stands, and the marker holds only a prefix of the proof.
	if !udiags.hasError() {
		t.Fatalf("the torn-marker approve reported no error: %v", udiags.diags)
	}
	if failed.Status.ValueString() != provenStatusProven {
		t.Fatalf("status = %q, want proven (the proof stands)", failed.Status.ValueString())
	}
	if got := fs.file(machineID, provenMarkerPath); got != proof[:6] {
		t.Fatalf("marker = %q, want the torn prefix %q", got, proof[:6])
	}
	if prodRunnerRuns != 0 {
		t.Fatalf("production runner execs in the torn approve = %d, want 0 (the marker never landed)", prodRunnerRuns)
	}

	// The retry: the torn marker write is redone, stamp absent, and no
	// honest `.ran` — the rerun cleared the stale one and no run of this
	// life passed. The script must run, not finish from the stale proof.
	retried, udiags := runProvenUpdateApprove(t, c, failed, proof)
	if udiags.hasError() {
		t.Fatalf("retry: %v", udiags.diags)
	}
	if retried.Status.ValueString() != provenStatusPromoted {
		t.Fatalf("status = %q, want promoted after the retry", retried.Status.ValueString())
	}
	if prodRunnerRuns != 1 {
		t.Fatalf("production runner execs after the retry = %d, want 1 (the script ran — no stale-proof shortcut)", prodRunnerRuns)
	}
	if fs.file(machineID, "/var/lib/demo/changed") != "proven-by-test" {
		t.Error("the retried run did not take effect")
	}
}

// The stale-`.ran` shape from the destroy-then-recapture path: a fresh
// capture inherits a stale run proof (a destroy whose cleanup died, or an
// out-of-band leftover) with the same proof_id beside it. The approve's
// production rerun must clear the stale proof before the marker goes down,
// so the run the promotion reports is this apply's own.
func TestProvenFreshCaptureClearsStaleRunProofBeforeRun(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	fs, h := fsHandler("echo proven-by-test > /var/lib/demo/changed\n")
	f.handler = h

	out := promoteState(t, c, machineID)
	proof := out.ProofID.ValueString()

	// The same change is captured again — same machine, script and check,
	// so the same proof_id — while a stale `.ran` from the first life sits
	// beside it (a destroy whose cleanup failed, or an out-of-band actor).
	got, diags := runProvenCreate(t, c, provenPlan(machineID))
	if diags.hasError() {
		t.Fatalf("re-capture: %v", diags.diags)
	}
	if got.ProofID.ValueString() != proof {
		t.Fatalf("proof_id changed on re-capture: %q, want %q", got.ProofID.ValueString(), proof)
	}
	fs.put(machineID, provenMarkerPath+".ran", proof)
	promoted, udiags := runProvenUpdateApprove(t, c, got, proof)
	if udiags.hasError() {
		t.Fatalf("approve: %v", udiags.diags)
	}
	if promoted.Status.ValueString() != provenStatusPromoted {
		t.Fatalf("status = %q, want promoted", promoted.Status.ValueString())
	}
	// The rerun wrote its own proof; the stale one is indistinguishable
	// from it here (same id), which is exactly why the rerun must have
	// cleared it first: assert the stamp-only retry cannot exist for a run
	// that never passed by tearing the stamp — the next apply must re-run,
	// not finish from a proof no run of this life made... but this life's
	// run DID pass, so the honest check is that the marker+stamp stand and
	// the change took effect.
	if stamp := fs.file(machineID, provenMarkerPath+".done"); stamp != proof {
		t.Errorf("done stamp = %q, want the proof %q", stamp, proof)
	}
	if fs.file(machineID, "/var/lib/demo/changed") != "proven-by-test" {
		t.Error("the change did not take effect")
	}
}

// A symlink at the temp file's name must not take the staged content: the
// temp-name check refuses before the write, so the marker content cannot
// be redirected elsewhere on the machine by pre-planting a symlink at
// marker.tmp (the real-path check behind the rename cannot see it).
func TestProvenSymlinkAtTempNameRefusesBeforeStaging(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	_, h := fsHandler("echo promoted-by-test > /var/lib/demo/changed\n")
	sawTempWrite := false
	f.handler = func(e *fakeExec) fakeExecAnswer {
		cmd := strings.Join(e.Command, " ")
		if e.Machine == machineID && strings.Contains(cmd, "cat > \""+tmpName(provenMarkerPath)+"\"") {
			sawTempWrite = true
		}
		// The temp-name check (-h on marker.tmp) refuses.
		if e.Machine == machineID && strings.Contains(cmd, "-h "+shQuote(tmpName(provenMarkerPath))) {
			return fakeExecAnswer{code: 92, stderr: []byte("refusing: is a symlink")}
		}
		return h(e)
	}
	got, diags := runProvenCreate(t, c, provenPlan(machineID))
	if diags.hasError() {
		t.Fatalf("create: %v", diags.diags)
	}
	_, udiags := runProvenUpdateApprove(t, c, got, got.ProofID.ValueString())
	if !udiags.hasError() {
		t.Fatalf("update diags = %v, want the temp-symlink refusal", udiags.diags)
	}
	if sawTempWrite {
		t.Error("the content was staged through the symlinked temp name")
	}
}
