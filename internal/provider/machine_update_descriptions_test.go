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

// The live acceptance suite's second scenario stops after a create that
// omitted labels and tags: its first update (running=false → true) was refused
// by "labels/tags must be known before update" before any RPC. Terraform plans
// those omitted optional+computed attributes unknown on every update after
// such a create (state holds null, and UseStateForUnknown keeps only a
// non-null value), so an in-place update must send them unnamed.
func TestMachineUpdateOmittedDescriptionsPassGateWithoutRPC(t *testing.T) {
	ctx := context.Background()
	prior := machineState(ctx, &client.Machine{
		ID: "mch_1", Name: "acc-stopped", Kind: "oci", Phase: "stopped", WantedPhase: "stopped",
		CPUs: 1, MemoryBytes: 1024, BootDiskID: "dsk_1",
	}, nil, nil)
	for _, tt := range []struct {
		name    string
		running bool
		phase   string
	}{
		{name: "start", running: true, phase: "running"},
		{name: "stop", running: false, phase: "stopped"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// The plan Terraform core proposes: state holds null for the
			// omitted descriptions, so they come back unknown on the update.
			plan := prior
			plan.Running = types.BoolValue(tt.running)
			plan.Labels = types.MapUnknown(types.StringType)
			plan.Tags = types.ListUnknown(types.StringType)
			// The configuration omits them: null, not unknown.
			cfg := prior
			cfg.Running = types.BoolValue(tt.running)
			remote := &client.Machine{
				ID: "mch_1", Name: "acc-stopped", Kind: "oci", Phase: tt.phase, WantedPhase: tt.phase,
				CPUs: 1, MemoryBytes: 1024, BootDiskID: "dsk_1",
			}
			stub := &machineUpdateClient{updated: remote}
			got, resp := runPartialUpdateConfig(t, &machineResource{}, stub, prior, plan, cfg)
			if resp.Diagnostics.HasError() {
				t.Fatalf("Update with unknown omitted labels/tags refused: %v", resp.Diagnostics)
			}
			if strings.Join(stub.calls, ",") != "update" {
				t.Fatalf("calls = %v, want the metadata update RPC", stub.calls)
			}
			if got.Phase.ValueString() != tt.phase {
				t.Fatalf("phase = %q, want %q", got.Phase.ValueString(), tt.phase)
			}
		})
	}
}

// The gate still guards unknown values that an RPC cannot represent: a
// command planned unknown (an unresolved reference) must be refused before
// any RPC, as must every other non-server-made attribute.
func TestMachineUpdateStillGuardsUnknownValuesBeforeRPC(t *testing.T) {
	ctx := context.Background()
	base := machineState(ctx, &client.Machine{
		ID: "mch_1", Name: "m", Kind: "oci", Phase: "stopped", WantedPhase: "stopped",
		CPUs: 1, MemoryBytes: 1024, BootDiskID: "dsk_1",
	}, nil, nil)
	for name, mutate := range map[string]func(*machineModel){
		"command":      func(p *machineModel) { p.Command = types.ListUnknown(types.StringType) },
		"args":         func(p *machineModel) { p.Args = types.ListUnknown(types.StringType) },
		"env":          func(p *machineModel) { p.Env = types.MapUnknown(types.StringType) },
		"env_secret":   func(p *machineModel) { p.EnvSecret = types.MapUnknown(types.StringType) },
		"env_from":     func(p *machineModel) { p.EnvFrom = types.ListUnknown(types.StringType) },
		"secret_files": func(p *machineModel) { p.SecretFiles = types.ListUnknown(secretFileObjectType()) },
		"network_id":   func(p *machineModel) { p.NetworkID = types.StringUnknown() },
		"running":      func(p *machineModel) { p.Running = types.BoolUnknown() },
		"egress_all":   func(p *machineModel) { p.EgressAll = types.BoolUnknown() },
		"egress_rules": func(p *machineModel) { p.EgressRules = types.ListUnknown(egressRuleObjectType()) },
	} {
		t.Run(name, func(t *testing.T) {
			plan := base
			plan.Running = types.BoolValue(true)
			// Egress is only validated when the machine has a net device;
			// without one a separate diagnostic fires before the gate.
			plan.NetworkID = types.StringValue("net_1")
			mutate(&plan)
			stub := &machineUpdateClient{updated: &client.Machine{
				ID: "mch_1", Name: "m", Kind: "oci", Phase: "running", WantedPhase: "running",
				CPUs: 1, MemoryBytes: 1024, BootDiskID: "dsk_1",
			}}
			_, resp := runPartialUpdate(t, &machineResource{}, stub, base, plan)
			if !resp.Diagnostics.HasError() {
				t.Fatal("Update accepted an unknown the RPC cannot represent")
			}
			if len(stub.calls) != 0 {
				t.Fatalf("RPCs after unresolved update: %v", stub.calls)
			}
			if !strings.Contains(resp.Diagnostics.Errors()[0].Detail(), "no machine RPC was sent") {
				t.Fatalf("diagnostic = %v, want the pre-RPC refusal", resp.Diagnostics)
			}
		})
	}
}

// A configured labels/tags expression that is still unknown at apply is also
// refused, so the exemption cannot smuggle one past the gate.
func TestMachineUpdateConfiguredUnknownDescriptionsStillRefused(t *testing.T) {
	ctx := context.Background()
	prior := machineState(ctx, &client.Machine{
		ID: "mch_1", Name: "m", Kind: "oci", Phase: "stopped", WantedPhase: "stopped",
		CPUs: 1, MemoryBytes: 1024, BootDiskID: "dsk_1",
	}, nil, nil)
	plan := prior
	plan.Running = types.BoolValue(true)
	plan.Labels = types.MapUnknown(types.StringType)
	cfg := prior
	cfg.Running = types.BoolValue(true)
	cfg.Labels = types.MapUnknown(types.StringType)
	stub := &machineUpdateClient{updated: &client.Machine{
		ID: "mch_1", Name: "m", Kind: "oci", Phase: "running", WantedPhase: "running",
		CPUs: 1, MemoryBytes: 1024, BootDiskID: "dsk_1",
	}}
	_, resp := runPartialUpdateConfig(t, &machineResource{}, stub, prior, plan, cfg)
	if !resp.Diagnostics.HasError() {
		t.Fatal("Update accepted a configured unknown labels expression")
	}
	if len(stub.calls) != 0 {
		t.Fatalf("RPCs after unresolved update: %v", stub.calls)
	}
}

// runPartialUpdateConfig is runPartialUpdate with a configuration distinct
// from the plan, for values the framework would not resolve identically.
func runPartialUpdateConfig[M any](t *testing.T, r partialUpdateResource, c client.Client, prior, plan, cfg M) (M, *resource.UpdateResponse) {
	t.Helper()
	ctx := context.Background()
	sch := schemaOf(t, r)
	configure(t, r, c)
	priorState := tfsdk.State{Schema: sch}
	if diags := priorState.Set(ctx, prior); diags.HasError() {
		t.Fatalf("prior state: %v", diags)
	}
	planned := tfsdk.Plan{Schema: sch}
	if diags := planned.Set(ctx, plan); diags.HasError() {
		t.Fatalf("plan: %v", diags)
	}
	configState := tfsdk.State{Schema: sch}
	if diags := configState.Set(ctx, cfg); diags.HasError() {
		t.Fatalf("config: %v", diags)
	}
	configured := tfsdk.Config{Schema: sch, Raw: configState.Raw}
	resp := &resource.UpdateResponse{State: tfsdk.State{Schema: sch, Raw: priorState.Raw}}
	r.Update(ctx, resource.UpdateRequest{
		Config: configured,
		Plan:   planned,
		State:  priorState,
	}, resp)
	var got M
	if diags := resp.State.Get(ctx, &got); diags.HasError() {
		t.Fatalf("resulting state: %v", diags)
	}
	return got, resp
}
