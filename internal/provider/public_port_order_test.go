package provider

import (
	"context"
	"errors"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

// orderRecorder records the RPC order. Update's allow-list and re-point both
// run on this; the order tests below assert which ran first.
type orderRecorder struct {
	client.Client
	fresh    *client.PublicPort
	updated  *client.PublicPort
	order    []string
	allowErr error
}

func (c *orderRecorder) GetPort(context.Context, string) (*client.PublicPort, error) {
	return c.fresh, nil
}

func (c *orderRecorder) UpdatePort(_ context.Context, _ string, d client.Described) (*client.PublicPort, error) {
	out := *c.fresh
	out.Name = derefString(d.Name, out.Name)
	return &out, nil
}

func (c *orderRecorder) AllowPort(_ context.Context, _ string, from []string) (*client.PublicPort, error) {
	c.order = append(c.order, "allow")
	if c.allowErr != nil {
		return nil, c.allowErr
	}
	out := c.current()
	out.From = from
	c.updated = &out
	return c.updated, nil
}

func (c *orderRecorder) PointPort(_ context.Context, _ string, t *client.PortTarget) (*client.PublicPort, error) {
	c.order = append(c.order, "point")
	out := c.current()
	out.Target = t
	c.updated = &out
	return c.updated, nil
}

// current is the state the RPCs have confirmed so far, fresh when none has.
func (c *orderRecorder) current() client.PublicPort {
	if c.updated != nil {
		return *c.updated
	}
	return *c.fresh
}

// A NARROWING from change riding a re-point must land BEFORE the re-point:
// the plan drops blocks the state holds, so applied after, the old (wider)
// list would front the new target for the window between the RPCs.
func TestPublicPortNarrowingLandsBeforeRepoint(t *testing.T) {
	oldRemote := &client.PublicPort{
		ID: "prt_1", Range: "ports", Protocol: "tcp", Address: "192.0.2.1", Port: 443,
		Target: &client.PortTarget{MachineID: "mch_old", Net: "net0", Port: 80},
		From:   []string{"10.0.0.0/8", "203.0.113.0/24"},
	}
	prior := publicPortState(context.Background(), oldRemote, nil)
	plan := prior
	plan.MachineID = types.StringValue("mch_new")
	plan.From = listValue([]string{"203.0.113.0/24"}) // narrows: drops 10/8

	stub := &orderRecorder{fresh: oldRemote}
	_, resp := runPartialUpdate(t, &publicPortResource{}, stub, prior, plan)
	if resp.Diagnostics.HasError() {
		t.Fatalf("update failed: %v", diagString(resp.Diagnostics))
	}
	if len(stub.order) != 2 || stub.order[0] != "allow" || stub.order[1] != "point" {
		t.Fatalf("RPC order = %v, want [allow point]: the narrowing must front the old target", stub.order)
	}
}

// A WIDENING from change riding a re-point must land AFTER the re-point. The
// REVIEW99 clear (a configuration that omits from over a set list) is the
// widening in its clearest shape: the list goes back to everyone, and applied
// before the re-point it would grant everyone on the OLD machine for the
// window — the pre-REVIEW100 order did exactly that.
func TestPublicPortWideningClearLandsAfterRepoint(t *testing.T) {
	oldRemote := &client.PublicPort{
		ID: "prt_1", Range: "ports", Protocol: "tcp", Address: "192.0.2.1", Port: 443,
		Target: &client.PortTarget{MachineID: "mch_old", Net: "net0", Port: 80},
		From:   []string{"10.0.0.0/8"},
	}
	prior := publicPortState(context.Background(), oldRemote, nil)
	plan := prior
	plan.MachineID = types.StringValue("mch_new")
	plan.From = types.ListNull(types.StringType) // config omits from: the clear, a widening

	stub := &orderRecorder{fresh: oldRemote}
	_, resp := runPartialUpdate(t, &publicPortResource{}, stub, prior, plan)
	if resp.Diagnostics.HasError() {
		t.Fatalf("update failed: %v", diagString(resp.Diagnostics))
	}
	if len(stub.order) != 2 || stub.order[0] != "point" || stub.order[1] != "allow" {
		t.Fatalf("RPC order = %v, want [point allow]: the clear widens, and a widening must not front the old target", stub.order)
	}
}

// A list-over-empty state is a narrowing (everyone to a list): it lands
// before the re-point, so the new target is never reachable by everyone.
func TestPublicPortListOverEmptyLandsBeforeRepoint(t *testing.T) {
	oldRemote := &client.PublicPort{
		ID: "prt_1", Range: "ports", Protocol: "tcp", Address: "192.0.2.1", Port: 443,
		Target: &client.PortTarget{MachineID: "mch_old", Net: "net0", Port: 80},
		From:   []string{},
	}
	prior := publicPortState(context.Background(), oldRemote, nil)
	plan := prior
	plan.MachineID = types.StringValue("mch_new")
	plan.From = listValue([]string{"10.0.0.0/8"})

	stub := &orderRecorder{fresh: oldRemote}
	_, resp := runPartialUpdate(t, &publicPortResource{}, stub, prior, plan)
	if resp.Diagnostics.HasError() {
		t.Fatalf("update failed: %v", diagString(resp.Diagnostics))
	}
	if len(stub.order) != 2 || stub.order[0] != "allow" || stub.order[1] != "point" {
		t.Fatalf("RPC order = %v, want [allow point]: a list over everyone is a narrowing", stub.order)
	}
}

// A widening that adds blocks to a kept list lands after the re-point too.
func TestPublicPortAddedBlocksLandsAfterRepoint(t *testing.T) {
	oldRemote := &client.PublicPort{
		ID: "prt_1", Range: "ports", Protocol: "tcp", Address: "192.0.2.1", Port: 443,
		Target: &client.PortTarget{MachineID: "mch_old", Net: "net0", Port: 80},
		From:   []string{"10.0.0.0/8"},
	}
	prior := publicPortState(context.Background(), oldRemote, nil)
	plan := prior
	plan.MachineID = types.StringValue("mch_new")
	plan.From = listValue([]string{"10.0.0.0/8", "203.0.113.0/24"})

	stub := &orderRecorder{fresh: oldRemote}
	_, resp := runPartialUpdate(t, &publicPortResource{}, stub, prior, plan)
	if resp.Diagnostics.HasError() {
		t.Fatalf("update failed: %v", diagString(resp.Diagnostics))
	}
	if len(stub.order) != 2 || stub.order[0] != "point" || stub.order[1] != "allow" {
		t.Fatalf("RPC order = %v, want [point allow]: added blocks widen", stub.order)
	}
}

// A detach (machine_id set to "") with a clear rides the same rule: the clear
// is a widening, so the route drops first and the list clears after. The
// cluster-side result is the same either way for the final state, but the
// widened list must never front the still-routed port.
func TestPublicPortDetachWithClearRunsPointBeforeAllow(t *testing.T) {
	oldRemote := &client.PublicPort{
		ID: "prt_1", Range: "ports", Protocol: "tcp", Address: "192.0.2.1", Port: 443,
		Target: &client.PortTarget{MachineID: "mch_old", Net: "net0", Port: 80},
		From:   []string{"10.0.0.0/8"},
	}
	prior := publicPortState(context.Background(), oldRemote, nil)
	plan := prior
	plan.MachineID = types.StringNull() // the detach
	plan.From = types.ListNull(types.StringType)

	stub := &orderRecorder{fresh: oldRemote}
	_, resp := runPartialUpdate(t, &publicPortResource{}, stub, prior, plan)
	if resp.Diagnostics.HasError() {
		t.Fatalf("update failed: %v", diagString(resp.Diagnostics))
	}
	if len(stub.order) != 2 || stub.order[0] != "point" || stub.order[1] != "allow" {
		t.Fatalf("RPC order = %v, want [point allow]: the clear is a widening even on a detach", stub.order)
	}
	if stub.updated.Target != nil {
		t.Fatalf("detach did not clear the target: %+v", stub.updated.Target)
	}
}

// A failing AllowPort on the allow-first path leaves the old route intact:
// nothing new confirmed, the state reports the route the port still has.
func TestPublicPortNarrowingAllowFailureKeepsRoute(t *testing.T) {
	oldRemote := &client.PublicPort{
		ID: "prt_1", Range: "ports", Protocol: "tcp", Address: "192.0.2.1", Port: 443,
		Target: &client.PortTarget{MachineID: "mch_old", Net: "net0", Port: 80},
		From:   []string{"10.0.0.0/8"},
	}
	prior := publicPortState(context.Background(), oldRemote, nil)
	plan := prior
	plan.MachineID = types.StringValue("mch_new")
	plan.From = listValue([]string{"203.0.113.0/24"}) // narrowing: allow first

	stub := &orderRecorder{fresh: oldRemote, allowErr: errors.New("injected allow failure")}
	_, resp := runPartialUpdate(t, &publicPortResource{}, stub, prior, plan)
	if !resp.Diagnostics.HasError() {
		t.Fatal("the failing allow was not reported")
	}
	if got := resp.Diagnostics.Errors()[0].Summary(); got != "Allow public port failed" {
		t.Fatalf("summary = %q, want the allow failure", got)
	}
	for _, call := range stub.order {
		if call == "point" {
			t.Fatalf("the re-point ran despite the failed allow: %v", stub.order)
		}
	}
}
