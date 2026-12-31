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

// A delete whose state names no ID refuses before any RPC, on network and
// machine like on every trackedDelete caller: a removal keyed by the empty
// id is answered not-found, gone() reads it as a successful delete, the
// state is dropped, and the real object is orphaned silently.

type deleteGuardClient struct {
	client.Client
	calls []string
}

func (c *deleteGuardClient) RemoveNetwork(_ context.Context, id string) error {
	c.calls = append(c.calls, "network:"+id)
	return nil
}

func (c *deleteGuardClient) GetMachine(_ context.Context, _ string) (*client.Machine, error) {
	c.calls = append(c.calls, "get:machine")
	return nil, nil
}

func (c *deleteGuardClient) RemoveMachine(_ context.Context, id string) error {
	c.calls = append(c.calls, "machine:"+id)
	return nil
}

func deleteGuardRun(t *testing.T, r resource.Resource, state any) *resource.DeleteResponse {
	t.Helper()
	sch := schemaOf(t, r)
	raw := tfsdk.State{Schema: sch}
	if diags := raw.Set(context.Background(), state); diags.HasError() {
		t.Fatalf("state: %v", diags)
	}
	resp := &resource.DeleteResponse{State: raw}
	r.Delete(context.Background(), resource.DeleteRequest{State: raw}, resp)
	return resp
}

func networkDeleteState(id string) networkModel {
	return networkModel{
		ID: stringOrNull(id),
		describedModel: describedModel{
			Name:   types.StringValue("acc-net"),
			Labels: types.MapNull(types.StringType),
			Tags:   types.ListNull(types.StringType),
		},
		Range: types.StringNull(),
	}
}

func machineDeleteState(id string) machineModel {
	return machineModel{
		ID:          stringOrNull(id),
		DiskID:      types.StringValue("dsk_1"),
		Kind:        types.StringValue("oci"),
		CPUs:        types.Int64Value(1),
		MemoryBytes: types.Int64Value(1 << 30),
		MaxCPUs:     types.Int64Value(1),
		MaxMemory:   types.Int64Value(1 << 30),
		Env:         types.MapNull(types.StringType),
		EnvSecret:   types.MapNull(types.StringType),
		EnvFrom:     types.ListNull(types.StringType),
		SecretFiles: types.ListNull(secretFileObjectType()),
		Command:     types.ListNull(types.StringType),
		Args:        types.ListNull(types.StringType),
		NetworkID:   types.StringNull(),
		Running:     types.BoolValue(false),
		Phase:       types.StringValue("stopped"),
		On:          types.StringValue("off"),
		IPAddress:   types.StringNull(),
		EgressAll:   types.BoolValue(true),
		EgressRules: types.ListNull(egressRuleObjectType()),
		describedModel: describedModel{
			Name:   types.StringValue("acc-machine"),
			Labels: types.MapNull(types.StringType),
			Tags:   types.ListNull(types.StringType),
		},
	}
}

func TestBlankIDDeleteRefusesWithoutRPC(t *testing.T) {
	t.Run("network", func(t *testing.T) {
		stub := &deleteGuardClient{}
		r := &networkResource{baseResource: baseResource{client: stub}}
		resp := deleteGuardRun(t, r, networkDeleteState(""))
		if !resp.Diagnostics.HasError() {
			t.Fatal("blank-ID network delete reported no error, want a refusal naming the orphan")
		}
		if !strings.Contains(resp.Diagnostics.Errors()[0].Detail(), "may still exist") {
			t.Fatalf("detail = %q, want the may-still-exist guidance", resp.Diagnostics.Errors()[0].Detail())
		}
		if len(stub.calls) != 0 {
			t.Fatalf("RPCs = %v, want none", stub.calls)
		}
	})
	t.Run("machine", func(t *testing.T) {
		stub := &deleteGuardClient{}
		r := &machineResource{baseResource: baseResource{client: stub}}
		resp := deleteGuardRun(t, r, machineDeleteState(""))
		if !resp.Diagnostics.HasError() {
			t.Fatal("blank-ID machine delete reported no error, want a refusal naming the orphan")
		}
		if !strings.Contains(resp.Diagnostics.Errors()[0].Detail(), "may still exist") {
			t.Fatalf("detail = %q, want the may-still-exist guidance", resp.Diagnostics.Errors()[0].Detail())
		}
		if len(stub.calls) != 0 {
			t.Fatalf("RPCs = %v, want none — not even the pre-delete Get", stub.calls)
		}
	})
}
