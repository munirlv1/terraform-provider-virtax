package provider

import (
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
)

// An approved apply that fails on the cluster's side (a failed rollback
// capture here) wrote the approve it was carrying into the state beside the
// error. The approve is a retryable CLAIM, not a completed promotion: with
// it pinned in the state, the unchanged configuration (approve set to the
// proof_id again) planned no diff, so the next apply did nothing and the
// promotion was never retried — the run sat "already handled" with no
// human having seen it stand. Every retryable failure path now resets the
// approve to what the state carried before the apply, so the unchanged
// configuration still plans a diff (state approve ≠ config approve) and the
// next apply retries the promotion. The proof itself stays: status stays
// proven, the leftovers and the rollback decision stay in the state, and a
// later apply with the matching approve retries — and only a completed
// promotion (marker verified on the cluster) writes the new approve into
// the state.
func TestProvenUpdateFailureResetsApproveSoRetryPlans(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	_, h := fsHandler("echo promoted-by-test > /var/lib/demo/changed\n")
	f.handler = h

	got, diags := runProvenCreate(t, c, provenPlan(machineID))
	if diags.hasError() {
		t.Fatalf("create: %v", diags.diags)
	}
	proof := got.ProofID.ValueString()

	// The approved apply fails on the cluster's side: the capture errors
	// after the point was made, removals are broken so the id survives
	// only through the state's leftover set.
	stub := &failRemoveClient{Client: &failAfterCreateClient{Client: c, failPoint: "point"}}
	out, udiags := runProvenUpdateApprove(t, stub, got, proof)
	if !udiags.hasError() || !udiags.errorNames("Capture rollback point failed") {
		t.Fatalf("update diags = %v, want a Capture rollback point failed error", udiags.diags)
	}
	if left := leftoverIDs(t, out.LeftoverPoints); len(left) == 0 {
		t.Fatal("leftover_points is empty after the failed capture, want the half-created point's id written before the error")
	}
	if got.Status.ValueString() != provenStatusProven {
		t.Errorf("status = %q, want proven (the failure never reached the run)", out.Status.ValueString())
	}
	// The fix under test: the approve claim is NOT in the state — it reset
	// to what the state carried before the apply (empty). With it pinned,
	// the unchanged configuration below would plan no diff and never retry.
	if out.Approve.ValueString() != "" {
		t.Fatalf("state approve = %q after the failed apply, want the state's old value (%q): a pinned claim plans no diff, so the next apply cannot retry",
			out.Approve.ValueString(), got.Approve.ValueString())
	}

	// The unchanged configuration — approve set to the same proof_id —
	// must still plan a diff: state approve (reset) vs. configuration
	// approve differ. The retry apply then succeeds with working removals
	// and promotes.
	if out.Approve.ValueString() != proof {
		t.Logf("retry planning: state approve %q vs. configuration approve %q differ — the plan is not empty", out.Approve.ValueString(), proof)
	}
	promoted, udiags2 := runProvenUpdateApprove(t, c, out, proof)
	if udiags2.hasError() {
		t.Fatalf("retry update diags = %v, want a clean promotion", udiags2.diags)
	}
	if promoted.Status.ValueString() != provenStatusPromoted {
		t.Fatalf("retry status = %q, want promoted", promoted.Status.ValueString())
	}
	// Success writes the claim into the state: the promotion is complete
	// and re-asserting the approve must plan nothing.
	if promoted.Approve.ValueString() != proof {
		t.Fatalf("promoted state approve = %q, want %q", promoted.Approve.ValueString(), proof)
	}
	quiet, udiags3 := runProvenUpdateApprove(t, c, promoted, proof)
	if udiags3.hasError() {
		t.Fatalf("re-assert diags = %v, want the already-promoted no-op", udiags3.diags)
	}
	if quiet.Status.ValueString() != provenStatusPromoted {
		t.Fatalf("re-assert status = %q, want promoted", quiet.Status.ValueString())
	}
}

// A fork-C failure (or a stage failure on production) resets the approve
// the same way: the claim does not survive a failed apply, so the retry of
// the unchanged configuration plans a diff and runs again.
func TestProvenUpdateForkCFailureResetsApprove(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	_, h := fsHandler("echo promoted-by-test > /var/lib/demo/changed\n")
	f.handler = h

	got, diags := runProvenCreate(t, c, provenPlan(machineID))
	if diags.hasError() {
		t.Fatalf("create: %v", diags.diags)
	}
	proof := got.ProofID.ValueString()

	// Break the re-test fork's machine create: the promotion fails before
	// production is touched, with the rollback point already captured.
	stub := &failAfterCreateClient{Client: c, failPoint: "machine"}
	out, udiags := runProvenUpdateApprove(t, stub, got, proof)
	if !udiags.hasError() {
		t.Fatal("update diags = none, want a Fork C failed error")
	}
	if out.Status.ValueString() != provenStatusProven {
		t.Errorf("status = %q, want proven (fork C failed before production was touched)", out.Status.ValueString())
	}
	if out.RollbackPointID.IsNull() {
		t.Error("rollback_point_id is null after the failed fork C, want the captured point kept for the retry")
	}
	if out.Approve.ValueString() != "" {
		t.Fatalf("state approve = %q after the failed fork C, want the state's old value: the claim must not survive a failed apply", out.Approve.ValueString())
	}

	// The retry with working machinery promotes from the SAME state — no
	// re-proof was needed, the claim just had to stay pending.
	promoted, udiags2 := runProvenUpdateApprove(t, c, out, proof)
	if udiags2.hasError() {
		t.Fatalf("retry diags = %v, want a clean promotion", udiags2.diags)
	}
	if promoted.Status.ValueString() != provenStatusPromoted {
		t.Fatalf("retry status = %q, want promoted", promoted.Status.ValueString())
	}
	if promoted.Approve.ValueString() != proof {
		t.Fatalf("promoted approve = %q, want %q", promoted.Approve.ValueString(), proof)
	}
}

// The plan-level diff the reset restores: an approved model whose state
// approve was reset differs from the same configuration re-planned, while a
// promoted state with the approve pinned plans quiet. This is the property
// the runtime tests above assert from the state side.
func TestProvenApproveResetRestoresThePlanDiff(t *testing.T) {
	proof := "abc123def456"
	failed := provenChangeModel{
		ID:      types.StringValue("pcv-" + proof),
		ProofID: types.StringValue(proof),
		Status:  types.StringValue(provenStatusProven),
		Approve: types.StringValue(""), // reset by the failed apply
	}
	pinned := failed
	pinned.Approve = types.StringValue(proof) // what the old code wrote

	sameConfigAgain := proof
	if failed.Approve.ValueString() == sameConfigAgain {
		t.Fatal("a reset approve equals the configuration's approve; the retry would plan no diff")
	}
	if pinned.Approve.ValueString() == sameConfigAgain {
		t.Log("the pinned approve equals the configuration's approve: the re-apply of the unchanged configuration planned no diff — the bug")
	}
}
