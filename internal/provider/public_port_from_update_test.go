package provider

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

// emptyList is an explicitly empty from in the plan, as a configured
// `from = []` plans. listValue(nil) would be a NULL list — the omitted
// shape, which for this Optional-not-Computed attribute IS the empty list:
// the attribute's unset shape is the empty list, and the cluster reads
// empty and omitted alike as everyone.
func emptyList() types.List {
	return types.ListValueMust(types.StringType, []attr.Value{})
}

// Update's allow-list trigger compares the plan with prior state. `from` is
// Optional without Computed and without UseStateForUnknown, so a
// configuration that omits from plans from = null over a state that holds
// the old list — and that null is the decision: the unset shape is the
// empty list, and the cluster (verified against build d1c2a2fb, rules 16)
// reads an omitted wrapper, an explicit empty wrapper and an empty list
// alike as "everyone may reach this port", with AllowPort always sending
// the wrapper. Firing here sends exactly that clear. Skipping the null as
// "no decision" instead left a port whose state held a narrowed list and
// whose configuration omitted the attribute with a permanent plan diff —
// a state that never converged and could not be re-configured without
// naming the list again. The decided shapes and the quiet shape:
//
//   - empty plan over set state clears;
//   - an added block over any state changes the list;
//   - null (omitted) over set state clears too — the omitted attribute
//     means "unrestricted again";
//   - null (omitted) over an already-empty state compares equal and fires
//     nothing — the read-back of an allowed port lands as null in state,
//     so the refreshed port stays quiet.
func TestPublicPortUpdateFromNullPlanClearsTheList(t *testing.T) {
	oldRemote := &client.PublicPort{
		ID: "prt_1", Range: "ports", Protocol: "tcp", Address: "192.0.2.1", Port: 443,
		From: []string{"203.0.113.0/24"},
	}
	newRemote := *oldRemote

	prior := publicPortState(context.Background(), oldRemote, nil)
	plan := prior
	plan.From = types.ListNull(types.StringType) // config omitted from

	stub := &publicPortAllowRecorder{fresh: oldRemote, updated: &newRemote}
	_, resp := runPartialUpdate(t, &publicPortResource{}, stub, prior, plan)
	if resp.Diagnostics.HasError() {
		t.Fatalf("update failed: %v", diagString(resp.Diagnostics))
	}
	if stub.allowCalls != 1 {
		t.Fatalf("AllowPort ran %d times for a plan that omits from over a set state; want 1 (the clear to everyone)", stub.allowCalls)
	}
	// The clear is decided, so the RPC carries the empty list — what the
	// cluster reads as everyone.
	if got := stub.allowArg; len(got) != 0 {
		t.Fatalf("AllowPort got from=%v, want the empty list the clear sends", got)
	}
}

// A configuration that omits from over an already-empty state is quiet:
// the refreshed state (a read-back of an allowed port reports from=[]
// which lands as null) compares equal with the null the plan carries.
func TestPublicPortUpdateFromNullPlanOverEmptyStateIsQuiet(t *testing.T) {
	oldRemote := &client.PublicPort{
		ID: "prt_1", Range: "ports", Protocol: "tcp", Address: "192.0.2.1", Port: 443,
		From: []string{},
	}
	newRemote := *oldRemote

	prior := publicPortState(context.Background(), oldRemote, nil)
	plan := prior
	plan.From = types.ListNull(types.StringType) // config omitted from

	stub := &publicPortAllowRecorder{fresh: oldRemote, updated: &newRemote}
	_, resp := runPartialUpdate(t, &publicPortResource{}, stub, prior, plan)
	if resp.Diagnostics.HasError() {
		t.Fatalf("update failed: %v", diagString(resp.Diagnostics))
	}
	if stub.allowCalls != 0 {
		t.Fatalf("AllowPort ran %d times for a port already unrestricted; want none", stub.allowCalls)
	}
}

// An explicitly empty plan from is a decision to keep the list empty, and an
// added block is a decision to change it: both must fire AllowPort.
func TestPublicPortUpdateFromDecisionsStillFireAllow(t *testing.T) {
	remote := func(from ...string) *client.PublicPort {
		return &client.PublicPort{
			ID: "prt_1", Range: "ports", Protocol: "tcp", Address: "192.0.2.1", Port: 443,
			From: from,
		}
	}
	cases := []struct {
		name      string
		stateFrom []string
		planFrom  types.List
		wantCalls int
	}{
		{"empty plan over set state clears", []string{"10.0.0.0/8"}, emptyList(), 1},
		{"added block over empty state allows", nil, listValue([]string{"10.0.0.0/8"}), 1},
		{"added block over set state narrows", []string{"10.0.0.0/8"}, listValue([]string{"203.0.113.0/24"}), 1},
		{"same set list stays quiet", []string{"10.0.0.0/8"}, listValue([]string{"10.0.0.0/8"}), 0},
		{"null over empty state is quiet", nil, types.ListNull(types.StringType), 0},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			oldRemote := remote(tt.stateFrom...)
			newRemote := *oldRemote
			prior := publicPortState(context.Background(), oldRemote, nil)
			plan := prior
			plan.From = tt.planFrom
			stub := &publicPortAllowRecorder{fresh: oldRemote, updated: &newRemote}
			_, resp := runPartialUpdate(t, &publicPortResource{}, stub, prior, plan)
			if resp.Diagnostics.HasError() {
				t.Fatalf("update failed: %v", diagString(resp.Diagnostics))
			}
			if stub.allowCalls != tt.wantCalls {
				t.Fatalf("AllowPort ran %d times, want %d", stub.allowCalls, tt.wantCalls)
			}
		})
	}
}

type publicPortAllowRecorder struct {
	client.Client
	fresh      *client.PublicPort
	updated    *client.PublicPort
	allowCalls int
	allowArg   []string
	allowErr   error
}

func (c *publicPortAllowRecorder) GetPort(context.Context, string) (*client.PublicPort, error) {
	return c.fresh, nil
}

func (c *publicPortAllowRecorder) UpdatePort(_ context.Context, _ string, d client.Described) (*client.PublicPort, error) {
	out := *c.fresh
	out.Name = derefString(d.Name, out.Name)
	return &out, nil
}

func (c *publicPortAllowRecorder) AllowPort(_ context.Context, _ string, from []string) (*client.PublicPort, error) {
	c.allowCalls++
	c.allowArg = from
	if c.allowErr != nil {
		return nil, c.allowErr
	}
	return c.updated, nil
}

func derefString(p *string, fallback string) string {
	if p == nil {
		return fallback
	}
	return *p
}
