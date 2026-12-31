package provider

import (
	"testing"
)

// An approved apply whose rollback-point capture fails after the cluster
// already created the point (a readiness failure the client surfaces beside
// the error) must still write the cleanup record out: the half-created
// point's id went into the record, and the state's leftover_* sets are the
// next apply's only map to it. Returning with the error alone — as this
// path once did, before writeState was in scope — strands the point: the
// next apply starts from a state that names no leftovers and never removes
// it. The same failure with removals broken pins the id in leftover_points;
// the following destroy then removes it.
func TestProvenUpdateRollbackCaptureErrorWritesLeftovers(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	_, h := fsHandler("echo promoted-by-test > /var/lib/demo/changed\n")
	f.handler = h

	got, diags := runProvenCreate(t, c, provenPlan(machineID))
	if diags.hasError() {
		t.Fatalf("create: %v", diags.diags)
	}

	// The approved apply's capture succeeds in the cluster but fails in the
	// client, the way a post-create readiness failure surfaces: the point
	// exists, the provider sees an error beside it. Removals are broken too,
	// so the id can only survive through the state's leftover set.
	stub := &failRemoveClient{Client: &failAfterCreateClient{Client: c, failPoint: "point"}}
	out, udiags := runProvenUpdateApprove(t, stub, got, got.ProofID.ValueString())
	if !udiags.hasError() || !udiags.errorNames("Capture rollback point failed") {
		t.Fatalf("update diags = %v, want a Capture rollback point failed error", udiags.diags)
	}
	left := leftoverIDs(t, out.LeftoverPoints)
	if len(left) == 0 {
		t.Fatal("leftover_points is empty after the failed capture, want the half-created point's id written to the state before the error")
	}
	// The half-created point is really the one in the state: the cluster
	// holds it (removals are broken) and its id is the leftover.
	if got := len(f.points); got != 1 {
		t.Fatalf("%d points in the cluster, want the one the failed capture left", got)
	}
	for id := range f.points {
		found := false
		for _, l := range left {
			if l == id {
				found = true
			}
		}
		if !found {
			t.Errorf("cluster point %s is not in leftover_points %v", id, left)
		}
	}

	// The state keeps the resource (the record of the proof) so the retry
	// can pick the cleanup up: status stays proven, approve carried.
	if out.Status.ValueString() != provenStatusProven {
		t.Errorf("status = %q, want proven (the failure never reached the run)", out.Status.ValueString())
	}

	// A later destroy with working removals clears what the failed apply
	// recorded: the leftover point goes, nothing survives.
	f2, c2 := newFakeCluster(t)
	machineID2 := seedProvenMachine(f2)
	_, h2 := fsHandler("echo promoted-by-test > /var/lib/demo/changed\n")
	f2.handler = h2
	got2, diags2 := runProvenCreate(t, c2, provenPlan(machineID2))
	if diags2.hasError() {
		t.Fatalf("create 2: %v", diags2.diags)
	}
	stub2 := &failRemoveClient{Client: &failAfterCreateClient{Client: c2, failPoint: "point"}}
	out2, udiags2 := runProvenUpdateApprove(t, stub2, got2, got2.ProofID.ValueString())
	if !udiags2.hasError() {
		t.Fatal("second update diags = none, want an error")
	}
	if diags := runProvenDelete(t, c2, out2); diags.HasError() {
		t.Fatalf("destroy: %v", diags)
	}
	if left := len(f2.points); left != 0 {
		t.Errorf("%d points survived destroy, want none (the leftover set carried the id)", left)
	}
}
