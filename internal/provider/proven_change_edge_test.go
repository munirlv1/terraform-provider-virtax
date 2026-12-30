package provider

import (
	"context"
	"strings"
	"testing"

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
//   - a done-stamp failure with the private run-passed record finishes the
//     promotion without re-running the script, and its error no longer
//     says the promotion "did not run",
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

// A stamp-write failure after a passing run leaves the private run-passed
// record; the retry writes the stamp without running the script again, and
// its error never claims the promotion "did not run".
func TestProvenStampFailureRetryWritesStampWithoutRerun(t *testing.T) {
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
	// The error no longer says the promotion did not run: it ran, and the
	// record of it is kept.
	if strings.Contains(diagString(udiags.diags), "did not run") {
		t.Errorf("the stamp failure still claims the promotion did not run: %v", udiags.diags)
	}
	if failed.Status.ValueString() != provenStatusProven {
		t.Errorf("status = %q after the stamp failure, want proven (retryable)", failed.Status.ValueString())
	}

	// The retry: the script must not run again in production; only the
	// stamp is written. Count the production runs between the two applies.
	runsBefore := 0
	for _, e := range f.execRecord() {
		if e.Machine == machineID && strings.Contains(strings.Join(e.Command, " "), "if [ ! -f ") {
			runsBefore++
		}
	}
	f.handler = h
	out, udiags := runProvenUpdateApprove(t, c, failed, proof)
	if udiags.hasError() {
		t.Fatalf("retry after the stamp failure: %v", udiags.diags)
	}
	if out.Status.ValueString() != provenStatusPromoted {
		t.Errorf("status = %q after the retry, want promoted", out.Status.ValueString())
	}
	runsAfter := 0
	for _, e := range f.execRecord() {
		if e.Machine == machineID && strings.Contains(strings.Join(e.Command, " "), "if [ ! -f ") {
			runsAfter++
		}
	}
	if runsAfter != runsBefore {
		t.Errorf("the retry re-ran the production script (%d -> %d runs), want stamp-only", runsBefore, runsAfter)
	}
	if stamp := fs.file(machineID, provenMarkerPath+".done"); stamp != proof {
		t.Errorf("done stamp = %q, want the proof_id %q", stamp, proof)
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
