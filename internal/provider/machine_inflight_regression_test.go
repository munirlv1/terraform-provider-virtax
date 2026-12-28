package provider

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

func TestMachineUpdateInFlightResizeRestoresPhase(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name          string
		originalPhase string
		inFlightPhase string
		settledPhase  string
		finalPhase    string
		wantCalls     string
	}{
		{
			name: "paused_to_running", originalPhase: "paused", inFlightPhase: "paused", settledPhase: "running", finalPhase: "paused",
			wantCalls: "update,wait:running,resize,get,pause",
		},
		{
			name: "hibernated_to_running", originalPhase: "hibernated", inFlightPhase: "hibernated", settledPhase: "running", finalPhase: "hibernated",
			wantCalls: "update,wait:running,resize,get,hibernate",
		},
		{
			name: "running_to_stopped", originalPhase: "running", inFlightPhase: "running", settledPhase: "stopped", finalPhase: "stopped",
			wantCalls: "update,wait:stopped,start,resize,get,stop",
		},
		{
			name: "running_to_paused", originalPhase: "running", inFlightPhase: "running", settledPhase: "paused", finalPhase: "paused",
			wantCalls: "update,wait:paused,resume,resize,get,pause",
		},
		{
			name: "running_to_hibernated", originalPhase: "running", inFlightPhase: "running", settledPhase: "hibernated", finalPhase: "hibernated",
			wantCalls: "update,wait:hibernated,wake,resize,get,hibernate",
		},
		{
			name: "paused_to_stopped", originalPhase: "paused", inFlightPhase: "paused", settledPhase: "stopped", finalPhase: "stopped",
			wantCalls: "update,wait:stopped,start,resize,get,stop",
		},
		{
			name: "hibernated_to_paused", originalPhase: "hibernated", inFlightPhase: "hibernated", settledPhase: "paused", finalPhase: "paused",
			wantCalls: "update,wait:paused,resume,resize,get,pause",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			prior, plan := machineUpdateModels(ctx, tt.originalPhase)
			plan.Running = types.BoolValue(false)
			plan.CPUs = types.Int64Value(2)
			plan.MemoryBytes = types.Int64Value(2048)
			stub := &machineUpdateClient{
				updated: &client.Machine{
					ID: "mch_1", Name: "new", Kind: "oci", Phase: tt.inFlightPhase, WantedPhase: tt.settledPhase,
					CPUs: 1, MemoryBytes: 1024, BootDiskID: "dsk_1",
				},
				restored: &client.Machine{
					ID: "mch_1", Name: "new", Kind: "oci", Phase: tt.finalPhase, WantedPhase: tt.finalPhase,
					CPUs: 2, MemoryBytes: 2048, BootDiskID: "dsk_1",
				},
			}

			got, resp := runPartialUpdate(t, &machineResource{}, stub, prior, plan)
			if len(resp.Diagnostics) != 0 {
				t.Fatalf("diagnostics = %v, want success without diagnostics", resp.Diagnostics)
			}
			if strings.Join(stub.calls, ",") != tt.wantCalls {
				t.Fatalf("calls = %v, want %s", stub.calls, tt.wantCalls)
			}
			if got.Phase.ValueString() != tt.finalPhase || got.Running.ValueBool() {
				t.Fatalf("phase/running = %q/%t, want %q/false", got.Phase.ValueString(), got.Running.ValueBool(), tt.finalPhase)
			}
			if got.CPUs.ValueInt64() != 2 || got.MemoryBytes.ValueInt64() != 2048 {
				t.Fatalf("size = %d/%d, want resized 2/2048", got.CPUs.ValueInt64(), got.MemoryBytes.ValueInt64())
			}
		})
	}
}

func TestMachineUpdateInFlightResizeFailureRestoresSettledPhase(t *testing.T) {
	prior, plan := machineUpdateModels(context.Background(), "running")
	plan.Running = types.BoolValue(false)
	plan.CPUs = types.Int64Value(2)
	plan.MemoryBytes = types.Int64Value(2048)
	stub := &machineUpdateClient{
		updated: &client.Machine{
			ID: "mch_1", Name: "new", Kind: "oci", Phase: "running", WantedPhase: "paused",
			CPUs: 1, MemoryBytes: 1024, BootDiskID: "dsk_1",
		},
		resizeErr: errors.New("injected resize failure"),
		restored: &client.Machine{
			ID: "mch_1", Name: "new", Kind: "oci", Phase: "paused", WantedPhase: "paused",
			CPUs: 1, MemoryBytes: 1024, BootDiskID: "dsk_1",
		},
	}

	got, resp := runPartialUpdate(t, &machineResource{}, stub, prior, plan)
	requirePartialUpdateError(t, resp, "Resize machine failed")
	if !strings.Contains(resp.Diagnostics.Errors()[0].Detail(), "injected resize failure") {
		t.Fatalf("diagnostic detail = %q, want injected resize failure", resp.Diagnostics.Errors()[0].Detail())
	}
	if strings.Join(stub.calls, ",") != "update,wait:paused,resume,resize,get,pause" {
		t.Fatalf("calls = %v, want temporary resume, failed resize, confirmation, and pause", stub.calls)
	}
	if got.Phase.ValueString() != "paused" || got.Running.ValueBool() {
		t.Fatalf("phase/running = %q/%t, want paused/false", got.Phase.ValueString(), got.Running.ValueBool())
	}
	if got.CPUs.ValueInt64() != 1 || got.MemoryBytes.ValueInt64() != 1024 {
		t.Fatalf("size = %d/%d, want original 1/1024", got.CPUs.ValueInt64(), got.MemoryBytes.ValueInt64())
	}
}
