package provider

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

// When a create call errors after the cluster already assigned an id (a
// readiness or translation failure), the client returns the created object
// beside the error — and the provider must record that id in the cleanup
// record, so a failed apply leaves it in leftover_* and the next apply or
// destroy removes it. An id only an error message names is lost.

// failAfterCreateClient wraps a client: each hook fails the named call with
// an error that still carries the created object, the way the grpc client
// surfaces a post-create readiness or translation failure.
type failAfterCreateClient struct {
	client.Client
	failPoint string // "point" | "disk" | "machine"
}

func (c *failAfterCreateClient) CapturePoint(ctx context.Context, machineID string, d client.Described) (*client.Point, error) {
	p, err := c.Client.CapturePoint(ctx, machineID, d)
	if c.failPoint != "point" || err != nil {
		return p, err
	}
	return p, fmt.Errorf("point %s: a post-create failure the test injected", p.ID)
}

func (c *failAfterCreateClient) CreateDisk(ctx context.Context, src client.DiskSource, d client.Described) (*client.Disk, error) {
	dk, err := c.Client.CreateDisk(ctx, src, d)
	if c.failPoint != "disk" || err != nil {
		return dk, err
	}
	return dk, fmt.Errorf("wait for disk ready: a post-create failure the test injected")
}

func (c *failAfterCreateClient) CreateMachine(ctx context.Context, spec client.MachineSpec, wait bool) (*client.Machine, error) {
	m, err := c.Client.CreateMachine(ctx, spec, wait)
	if c.failPoint != "machine" || err != nil {
		return m, err
	}
	return m, fmt.Errorf("create machine: a post-create failure the test injected")
}

// A capture whose point is returned beside the error records the point's
// id in the cleanup record: failCreate's own cleanup removes it (state
// empty, cluster clean), and when removal fails the id lands in
// leftover_points for the next apply or destroy.
func TestProvenCapturePointErrorKeepsPointID(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	f.handler = agentHandler(t, "echo proven-by-test > /var/lib/demo/changed\n", nil)
	stub := &failAfterCreateClient{Client: c, failPoint: "point"}
	got, diags := runProvenCreateClient(t, stub, provenPlan(machineID))
	if !diags.hasError() || !diags.errorNames("Capture point failed") {
		t.Fatalf("create diags = %v, want a Capture point failed error", diags.diags)
	}
	// The id was in the record: the create's own cleanup removed the point.
	if left := len(f.points); left != 0 {
		t.Fatalf("%d points survived the failed create, want none (the cleanup record held the id)", left)
	}
	if got.ID.ValueString() != "" {
		t.Errorf("state holds id %q after a failed capture, want none", got.ID.ValueString())
	}

	// The same failure with removals broken: the id must land in
	// leftover_points, not vanish with the error message.
	f2, c2 := newFakeCluster(t)
	machineID2 := seedProvenMachine(f2)
	f2.handler = agentHandler(t, "echo proven-by-test > /var/lib/demo/changed\n", nil)
	stub2 := &failRemoveClient{Client: &failAfterCreateClient{Client: c2, failPoint: "point"}}
	got2, diags2 := runProvenCreateClient(t, stub2, provenPlan(machineID2))
	if !diags2.hasError() {
		t.Fatal("second create diags = none, want an error")
	}
	left := leftoverIDs(t, got2.LeftoverPoints)
	if len(left) == 0 {
		t.Fatal("leftover_points is empty, want the captured point's id (it survived in the record)")
	}
	if diags := runProvenDelete(t, c2, got2); diags.HasError() {
		t.Fatalf("destroy: %v", diags)
	}
	if left := len(f2.points); left != 0 {
		t.Errorf("%d points survived destroy, want none", left)
	}
}

// A disk copy whose disk is returned beside the error records the disk's
// id in the cleanup record (forkFromPoint returns early, so no fork exists
// yet): failCreate's cleanup removes it, and with removals broken its id
// lands in leftover_disks.
func TestProvenCreateDiskErrorKeepsDiskID(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	f.handler = agentHandler(t, "echo proven-by-test > /var/lib/demo/changed\n", nil)
	stub := &failAfterCreateClient{Client: c, failPoint: "disk"}
	_, diags := runProvenCreateClient(t, stub, provenPlan(machineID))
	if !diags.hasError() || !strings.Contains(diagString(diags.diags), "copy the boot disk for fork") {
		t.Fatalf("create diags = %v, want a disk-copy failure", diags.diags)
	}
	if left := len(f.disks); left != 0 {
		t.Fatalf("%d disks survived the failed create, want none (the cleanup record held the id)", left)
	}

	// Removals broken: the copied disk's id lands in leftover_disks.
	f2, c2 := newFakeCluster(t)
	machineID2 := seedProvenMachine(f2)
	f2.handler = agentHandler(t, "echo proven-by-test > /var/lib/demo/changed\n", nil)
	stub2 := &failRemoveClient{Client: &failAfterCreateClient{Client: c2, failPoint: "disk"}}
	got2, diags2 := runProvenCreateClient(t, stub2, provenPlan(machineID2))
	if !diags2.hasError() {
		t.Fatal("second create diags = none, want an error")
	}
	left := leftoverIDs(t, got2.LeftoverDisks)
	if len(left) == 0 {
		t.Fatal("leftover_disks is empty, want the copied disk's id (it survived in the record)")
	}
	if diags := runProvenDelete(t, c2, got2); diags.HasError() {
		t.Fatalf("destroy: %v", diags)
	}
	if left := len(f2.disks); left != 0 {
		t.Errorf("%d disks survived destroy, want none", left)
	}
}

// A fork machine returned beside the create error records the machine's id
// (and its copied disk's) in the cleanup record: with removals working the
// failed create cleans both; with removals broken both ids land in the
// leftover sets.
func TestProvenCreateMachineErrorKeepsForkID(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	f.handler = agentHandler(t, "echo proven-by-test > /var/lib/demo/changed\n", nil)
	stub := &failAfterCreateClient{Client: c, failPoint: "machine"}
	_, diags := runProvenCreateClient(t, stub, provenPlan(machineID))
	if !diags.hasError() || !diags.errorNames("Fork A failed") {
		t.Fatalf("create diags = %v, want a Fork A failed error", diags.diags)
	}
	if left := countMachines(f); left != 1 {
		t.Fatalf("%d machines survived the failed create, want only production (the cleanup record held the ids)", left)
	}

	// Removals broken: the fork's and disk's ids land in the leftover sets.
	f2, c2 := newFakeCluster(t)
	machineID2 := seedProvenMachine(f2)
	f2.handler = agentHandler(t, "echo proven-by-test > /var/lib/demo/changed\n", nil)
	stub2 := &failRemoveClient{Client: &failAfterCreateClient{Client: c2, failPoint: "machine"}}
	got2, diags2 := runProvenCreateClient(t, stub2, provenPlan(machineID2))
	if !diags2.hasError() {
		t.Fatal("second create diags = none, want an error")
	}
	forks := []string{}
	for _, id := range clusterMachineIDs(f2) {
		if id != machineID2 {
			forks = append(forks, id)
		}
	}
	if len(forks) == 0 {
		t.Fatal("no fork machine exists in the cluster, want the created one")
	}
	left := leftoverIDs(t, got2.LeftoverForks)
	if len(left) == 0 || !containsAll(left, forks) {
		t.Errorf("leftover_forks = %v, want the fork %v in it", left, forks)
	}
	if ids := leftoverIDs(t, got2.LeftoverDisks); len(ids) == 0 {
		t.Error("leftover_disks is empty, want the fork's copied boot disk in it")
	}
	if diags := runProvenDelete(t, c2, got2); diags.HasError() {
		t.Fatalf("destroy: %v", diags)
	}
	if left := countMachines(f2); left != 1 {
		t.Errorf("%d machines survived destroy, want only production", left)
	}
}

// clusterPointIDs lists the point ids the fake holds.
func clusterPointIDs(f *fakeCluster) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.points))
	for id := range f.points {
		out = append(out, id)
	}
	return out
}

// clusterDiskIDs lists the disk ids the fake holds.
func clusterDiskIDs(f *fakeCluster) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.disks))
	for id := range f.disks {
		out = append(out, id)
	}
	return out
}

// clusterMachineIDs lists the machine ids the fake holds.
func clusterMachineIDs(f *fakeCluster) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.machines))
	for id := range f.machines {
		out = append(out, id)
	}
	return out
}

// containsAll reports whether every id in want sits in got.
func containsAll(got, want []string) bool {
	for _, w := range want {
		if !strings.Contains("\x00"+strings.Join(got, "\x00")+"\x00", "\x00"+w+"\x00") {
			return false
		}
	}
	return true
}
