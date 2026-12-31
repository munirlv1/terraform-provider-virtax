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
// shape — not this.
func emptyList() types.List {
	return types.ListValueMust(types.StringType, []attr.Value{})
}

// Update's allow-list trigger compares the plan with prior state. `from` is
// Optional without UseStateForUnknown, so a port whose state holds from = []
// and whose configuration omits from plans from = null — and the comparison
// null != [] fires AllowPort with the plan's list, which on the cluster is
// the same clear-and-open "everyone" the state already holds. The plan's
// null here is an omitted attribute, not a decided clear: allowing it through
// makes the apply an unintended no-op-with-RPC at best, and a config-vs-plan
// mix-up at worst. The trigger must treat an omitted (null) plan from as
// "no decision", and let an explicitly empty plan from still clear.
func TestPublicPortUpdateFromNullPlanDoesNotFireAllow(t *testing.T) {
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
		t.Fatalf("AllowPort ran %d times for a plan that makes no from decision; want none", stub.allowCalls)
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
		{"same set list stays quiet", []string{"10.0.0.0/8"}, listValue([]string{"10.0.0.0/8"}), 0},
		{"null plan over set state is an omission, not a clear", []string{"10.0.0.0/8"}, types.ListNull(types.StringType), 0},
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

func (c *publicPortAllowRecorder) AllowPort(context.Context, string, []string) (*client.PublicPort, error) {
	c.allowCalls++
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
