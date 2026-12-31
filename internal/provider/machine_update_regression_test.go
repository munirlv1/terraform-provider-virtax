package provider

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

type forkCreateClient struct {
	recordingMachineClient
	point    *client.Point
	pointErr error
}

func (c *forkCreateClient) GetPoint(context.Context, string) (*client.Point, error) {
	if c.pointErr != nil {
		return nil, c.pointErr
	}
	if c.point != nil {
		return c.point, nil
	}
	return &client.Point{ID: "pnt_00000000000000000001", Kind: "oci", CPUs: 2, MemoryBytes: 2048}, nil
}

type machineUpdateClient struct {
	client.Client
	calls       []string
	updated     *client.Machine
	phaseErr    error
	resizeErr   error
	egressErr   error
	envErr      error
	envs        []client.MachineEnvironment
	transition  string
	restored    *client.Machine
	restoreErr  error
	resizeCalls int
	current     *client.Machine
	getErr      error
}

func (c *machineUpdateClient) record(call string) { c.calls = append(c.calls, call) }

func (c *machineUpdateClient) GetPoint(context.Context, string) (*client.Point, error) {
	return &client.Point{ID: "pnt_00000000000000000001", Kind: "oci", CPUs: 2, MemoryBytes: 2048}, nil
}

func (c *machineUpdateClient) UpdateMachine(context.Context, string, client.Described) (*client.Machine, error) {
	c.record("update")
	if c.current == nil {
		copy := *c.updated
		c.current = &copy
	}
	return c.current, nil
}

func (c *machineUpdateClient) GetMachine(context.Context, string) (*client.Machine, error) {
	c.record("get")
	if c.getErr != nil {
		return c.current, c.getErr
	}
	return c.current, nil
}

func (c *machineUpdateClient) WaitMachinePhase(_ context.Context, _ string, phase string) (*client.Machine, error) {
	c.record("wait:" + phase)
	m := *c.current
	m.Phase, m.WantedPhase = phase, phase
	c.current = &m
	return &m, nil
}

func (c *machineUpdateClient) phase(call string) (*client.Machine, error) {
	c.record(call)
	if call == c.transition && c.phaseErr != nil {
		return c.current, c.phaseErr
	}
	m := *c.current
	m.Phase, m.WantedPhase = "running", "running"
	c.current = &m
	return &m, nil
}

func (c *machineUpdateClient) StartMachine(context.Context, string) (*client.Machine, error) {
	return c.phase("start")
}
func (c *machineUpdateClient) ResumeMachine(context.Context, string) (*client.Machine, error) {
	return c.phase("resume")
}
func (c *machineUpdateClient) WakeMachine(context.Context, string) (*client.Machine, error) {
	return c.phase("wake")
}
func (c *machineUpdateClient) StopMachine(context.Context, string, bool) (*client.Machine, error) {
	c.record("stop")
	if c.restoreErr != nil {
		return c.restored, c.restoreErr
	}
	if c.restored != nil {
		c.current = c.restored
		return c.restored, nil
	}
	m := *c.current
	m.Phase, m.WantedPhase = "stopped", "stopped"
	c.current = &m
	return &m, nil
}
func (c *machineUpdateClient) PauseMachine(context.Context, string) (*client.Machine, error) {
	c.record("pause")
	if c.restoreErr != nil {
		return c.restored, c.restoreErr
	}
	if c.restored != nil {
		c.current = c.restored
		return c.restored, nil
	}
	m := *c.current
	m.Phase, m.WantedPhase = "paused", "paused"
	c.current = &m
	return &m, nil
}
func (c *machineUpdateClient) HibernateMachine(context.Context, string) (*client.Machine, error) {
	c.record("hibernate")
	if c.restoreErr != nil {
		return c.restored, c.restoreErr
	}
	if c.restored != nil {
		c.current = c.restored
		return c.restored, nil
	}
	m := *c.current
	m.Phase, m.WantedPhase = "hibernated", "hibernated"
	c.current = &m
	return &m, nil
}

func (c *machineUpdateClient) ResizeMachine(context.Context, string, uint32, uint64) (*client.Machine, error) {
	c.record("resize")
	c.resizeCalls++
	if c.resizeErr != nil {
		return nil, c.resizeErr
	}
	m := *c.current
	m.Phase, m.WantedPhase = "running", "running"
	m.CPUs, m.MemoryBytes = 2, 2048
	c.current = &m
	return &m, nil
}

func (c *machineUpdateClient) SetMachineEgress(context.Context, string, string, *client.Egress) (*client.Machine, error) {
	c.record("egress")
	return nil, c.egressErr
}

// SetMachineEnvironment records the call and the environment it sent, so the
// legacy-0644 convergence tests can assert what was re-landed.
func (c *machineUpdateClient) SetMachineEnvironment(_ context.Context, _ string, env client.MachineEnvironment) (*client.Machine, error) {
	c.record("environment")
	c.envs = append(c.envs, env)
	if c.envErr != nil {
		return nil, c.envErr
	}
	m := *c.current
	m.Inside = &client.Inside{}
	return &m, nil
}

func machineUpdateModels(ctx context.Context, phase string) (machineModel, machineModel) {
	all := true
	prior := machineState(ctx, &client.Machine{
		ID: "mch_1", Name: "old", Kind: "oci", Phase: phase, WantedPhase: phase,
		CPUs: 1, MemoryBytes: 1024, BootDiskID: "dsk_1", FromPoint: "pnt_10000000000000000001",
		Egress: &client.Egress{Everything: &all},
	}, nil, nil)
	plan := prior
	plan.Name = types.StringValue("new")
	return prior, plan
}

func TestMachineUpdateRejectsResizeAboveCeilingBeforeRPC(t *testing.T) {
	ctx := context.Background()
	prior, plan := machineUpdateModels(ctx, "running")
	plan.MaxCPUs = types.Int64Value(1)
	plan.CPUs = types.Int64Value(2)
	stub := &machineUpdateClient{updated: &client.Machine{ID: "mch_1", Phase: "running"}}
	got, resp := runPartialUpdate(t, &machineResource{}, stub, prior, plan)
	if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Summary(), "Invalid grow ceiling") {
		t.Fatalf("diagnostics = %v, want ceiling refusal", resp.Diagnostics)
	}
	if len(stub.calls) != 0 {
		t.Fatalf("RPCs after invalid resize: %v", stub.calls)
	}
	if got.Name.ValueString() != "old" {
		t.Fatalf("state name = %q, want prior state", got.Name.ValueString())
	}
}

func TestMachineUpdatePreservesSettledSuspendedPhase(t *testing.T) {
	ctx := context.Background()
	for _, phase := range []string{"paused", "hibernated"} {
		t.Run(phase, func(t *testing.T) {
			prior, plan := machineUpdateModels(ctx, phase)
			plan.Running = types.BoolValue(false)
			stub := &machineUpdateClient{updated: &client.Machine{
				ID: "mch_1", Name: "new", Kind: "oci", Phase: phase, WantedPhase: phase,
				CPUs: 1, MemoryBytes: 1024, BootDiskID: "dsk_1",
			}}
			got, resp := runPartialUpdate(t, &machineResource{}, stub, prior, plan)
			if resp.Diagnostics.HasError() {
				t.Fatalf("Update: %v", resp.Diagnostics)
			}
			if strings.Join(stub.calls, ",") != "update" {
				t.Fatalf("calls = %v, want metadata update only", stub.calls)
			}
			if got.Phase.ValueString() != phase {
				t.Fatalf("phase = %q, want %q", got.Phase.ValueString(), phase)
			}
		})
	}
}

func TestMachineUpdateResizeRestoresOriginalPhase(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		phase      string
		transition string
		restore    string
	}{
		{phase: "stopped", transition: "start", restore: "stop"},
		{phase: "paused", transition: "resume", restore: "pause"},
		{phase: "hibernated", transition: "wake", restore: "hibernate"},
	} {
		for _, failure := range []string{"success", "resize"} {
			t.Run(tt.phase+"/"+failure, func(t *testing.T) {
				prior, plan := machineUpdateModels(ctx, tt.phase)
				plan.Running = types.BoolValue(false)
				plan.CPUs = types.Int64Value(2)
				plan.MemoryBytes = types.Int64Value(2048)
				stub := &machineUpdateClient{
					updated: &client.Machine{
						ID: "mch_1", Name: "new", Kind: "oci", Phase: tt.phase, WantedPhase: tt.phase,
						CPUs: 1, MemoryBytes: 1024, BootDiskID: "dsk_1",
					},
					transition: tt.transition,
					restored: &client.Machine{
						ID: "mch_1", Name: "new", Kind: "oci", Phase: tt.phase, WantedPhase: tt.phase,
						CPUs: 2, MemoryBytes: 2048, BootDiskID: "dsk_1",
					},
				}
				if failure == "resize" {
					stub.resizeErr = errors.New("injected resize failure")
					stub.restored.CPUs, stub.restored.MemoryBytes = 1, 1024
				}
				got, resp := runPartialUpdate(t, &machineResource{}, stub, prior, plan)
				if failure == "success" && resp.Diagnostics.HasError() {
					t.Fatalf("Update: %v", resp.Diagnostics)
				}
				if failure == "resize" && !resp.Diagnostics.HasError() {
					t.Fatal("Update succeeded, want injected failure")
				}
				want := "update," + tt.transition + ",resize,get," + tt.restore
				if strings.Join(stub.calls, ",") != want {
					t.Fatalf("calls = %v, want %s", stub.calls, want)
				}
				if got.Phase.ValueString() != tt.phase {
					t.Fatalf("state phase = %q, want restored %q", got.Phase.ValueString(), tt.phase)
				}
			})
		}
	}
}

func TestMachineUpdateAmbiguousPhaseErrorDoesNotRollback(t *testing.T) {
	ctx := context.Background()
	prior, plan := machineUpdateModels(ctx, "paused")
	plan.Running = types.BoolValue(false)
	plan.CPUs = types.Int64Value(2)
	plan.MemoryBytes = types.Int64Value(2048)
	stub := &machineUpdateClient{
		updated:    &client.Machine{ID: "mch_1", Name: "new", Kind: "oci", Phase: "paused", WantedPhase: "paused", CPUs: 1, MemoryBytes: 1024},
		transition: "resume",
		phaseErr:   errors.New("injected ambiguous resume failure"),
	}
	got, resp := runPartialUpdate(t, &machineResource{}, stub, prior, plan)
	requirePartialUpdateError(t, resp, "Change machine phase failed")
	if strings.Join(stub.calls, ",") != "update,resume" {
		t.Fatalf("calls = %v, want no restoration RPC", stub.calls)
	}
	if got.Phase.ValueString() != "paused" || !strings.Contains(resp.Diagnostics.Errors()[0].Detail(), "unconfirmed") {
		t.Fatalf("phase/detail = %q/%q, want best-known paused and unconfirmed diagnostic", got.Phase.ValueString(), resp.Diagnostics.Errors()[0].Detail())
	}
}

func TestRestorePhaseConfirmsBeforeMutation(t *testing.T) {
	for _, tt := range []struct {
		name    string
		current *client.Machine
		getErr  error
		wantErr string
	}{
		{name: "already in original phase", current: &client.Machine{ID: "mch_1", Phase: "paused", WantedPhase: "paused"}},
		{name: "transition still in flight", current: &client.Machine{ID: "mch_1", Phase: "paused", WantedPhase: "running"}, wantErr: "no competing restoration RPC"},
		{name: "settled in another non-running phase", current: &client.Machine{ID: "mch_1", Phase: "stopped", WantedPhase: "stopped"}, wantErr: "no competing restoration RPC"},
		{name: "confirmation read failed", getErr: errors.New("injected read failure"), wantErr: "cannot confirm current phase"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			lastKnown := &client.Machine{ID: "mch_1", Phase: "running", WantedPhase: "running"}
			stub := &machineUpdateClient{current: tt.current, getErr: tt.getErr}
			r := &machineResource{baseResource: baseResource{client: stub}}
			got, err := r.restorePhase(context.Background(), "mch_1", "paused", lastKnown)
			if tt.wantErr == "" && err != nil {
				t.Fatalf("restorePhase: %v", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("error = %v, want containing %q", err, tt.wantErr)
			}
			if strings.Join(stub.calls, ",") != "get" {
				t.Fatalf("calls = %v, want confirmation read only", stub.calls)
			}
			if tt.getErr != nil && got != lastKnown {
				t.Fatal("read failure did not retain the last-known object")
			}
		})
	}
}

func TestRestorePhaseErrorRetainsFreshMachine(t *testing.T) {
	for _, tt := range []struct {
		phase string
		call  string
	}{
		{phase: "stopped", call: "stop"},
		{phase: "paused", call: "pause"},
		{phase: "hibernated", call: "hibernate"},
	} {
		t.Run(tt.phase, func(t *testing.T) {
			fresh := &client.Machine{
				ID: "mch_1", Name: "fresh", Phase: "running", WantedPhase: "running",
				CPUs: 4, MemoryBytes: 8192,
			}
			restoreErr := errors.New("injected restoration failure")
			stub := &machineUpdateClient{current: fresh, restoreErr: restoreErr}
			lastKnown := &client.Machine{
				ID: "mch_1", Name: "stale", Phase: "running", WantedPhase: "running",
				CPUs: 1, MemoryBytes: 1024,
			}
			r := &machineResource{baseResource: baseResource{client: stub}}
			got, err := r.restorePhase(context.Background(), "mch_1", tt.phase, lastKnown)
			if got != fresh {
				t.Fatalf("machine = %#v, want fresh confirmed object %#v", got, fresh)
			}
			if !errors.Is(err, restoreErr) {
				t.Fatalf("error = %v, want restoration error", err)
			}
			if got.CPUs != 4 || got.MemoryBytes != 8192 || got.Phase != "running" {
				t.Fatalf("fresh machine lost newer state: %#v", got)
			}
			if strings.Join(stub.calls, ",") != "get,"+tt.call {
				t.Fatalf("calls = %v, want confirmation read and one restoration RPC", stub.calls)
			}
		})
	}
}

func TestMachineUpdateInFlightResizeFailureRestoresOriginalPhase(t *testing.T) {
	stub := &machineUpdateClient{
		updated: &client.Machine{
			ID: "mch_1", Name: "new", Kind: "oci", Phase: "stopped", WantedPhase: "running",
			CPUs: 1, MemoryBytes: 1024, BootDiskID: "dsk_1",
		},
		resizeErr: errors.New("injected resize failure"),
		restored: &client.Machine{
			ID: "mch_1", Name: "new", Kind: "oci", Phase: "stopped", WantedPhase: "stopped",
			CPUs: 1, MemoryBytes: 1024, BootDiskID: "dsk_1",
		},
	}
	// The initial transition settles at running, but the original stopped phase
	// was captured before that wait and is restored after the resize failure.
	prior, plan := machineUpdateModels(context.Background(), "stopped")
	plan.Running = types.BoolValue(false)
	plan.CPUs = types.Int64Value(2)
	plan.MemoryBytes = types.Int64Value(2048)
	got, resp := runPartialUpdate(t, &machineResource{}, stub, prior, plan)
	requirePartialUpdateError(t, resp, "Resize machine failed")
	if strings.Join(stub.calls, ",") != "update,wait:running,resize,get,stop" {
		t.Fatalf("calls = %v, want wait, resize, confirmation, restoration", stub.calls)
	}
	if got.Phase.ValueString() != "stopped" {
		t.Fatalf("phase = %q, want restored stopped", got.Phase.ValueString())
	}
}

func TestForkCreateFailureRetainsIdentityButNotUnconfirmedEnvironment(t *testing.T) {
	ctx := context.Background()
	plan := machineState(ctx, &client.Machine{
		Kind: "oci", Phase: "running", WantedPhase: "running", CPUs: 2, MemoryBytes: 2048,
		BootDiskID: "dsk_copy", FromPoint: "pnt_00000000000000000001",
		Inside: &client.Inside{Env: map[string]client.EnvValue{"TOKEN": {Value: "unconfirmed"}}},
	}, nil, nil)
	plan.Running = types.BoolValue(false)
	stub := &forkCreateClient{recordingMachineClient: recordingMachineClient{
		created: &client.Machine{ID: "mch_created", Kind: "oci", Phase: "running", WantedPhase: "running", CPUs: 2, MemoryBytes: 2048},
		stopErr: errors.New("injected stop failure"),
	}}
	got, resp := runPartialCreate(t, &machineResource{}, stub, plan)
	requirePartialCreateError(t, resp, "Create machine failed")
	if got.ID.ValueString() != "mch_created" || got.PointID.ValueString() != "pnt_00000000000000000001" || got.DiskID.ValueString() != "dsk_copy" {
		t.Fatalf("identity = %q/%q/%q, want created ID and fork source", got.ID.ValueString(), got.PointID.ValueString(), got.DiskID.ValueString())
	}
	if !got.Env.IsNull() {
		t.Fatalf("env = %v, want unconfirmed environment omitted", got.Env)
	}
}

func TestMachineKindForkPlanKeepsExplicitValue(t *testing.T) {
	ctx := context.Background()
	cfg, object := machineConfigValue(t, ctx, map[string]tftypes.Value{
		"disk_id":  tftypes.NewValue(tftypes.String, "dsk_1"),
		"point_id": tftypes.NewValue(tftypes.String, "pnt_10000000000000000001"),
		"kind":     tftypes.NewValue(tftypes.String, "oci"),
	})
	resp := &planmodifier.StringResponse{PlanValue: types.StringValue("oci")}
	machineKindRequiresReplace{}.PlanModifyString(ctx, planmodifier.StringRequest{
		Config:      cfg,
		State:       tfsdk.State{Raw: tftypes.NewValue(object, nil), Schema: cfg.Schema},
		PlanValue:   types.StringValue("oci"),
		ConfigValue: types.StringValue("oci"),
	}, resp)
	if resp.Diagnostics.HasError() || !resp.PlanValue.Equal(types.StringValue("oci")) || resp.RequiresReplace {
		t.Fatalf("explicit fork kind plan = %v, replace %t, diags %v", resp.PlanValue, resp.RequiresReplace, resp.Diagnostics)
	}
}

func TestMachineKindExistingForkUnknownExplicitValueReplaces(t *testing.T) {
	ctx := context.Background()
	cfg, _ := machineConfigValue(t, ctx, map[string]tftypes.Value{
		"disk_id":  tftypes.NewValue(tftypes.String, "dsk_1"),
		"point_id": tftypes.NewValue(tftypes.String, "pnt_10000000000000000001"),
		"kind":     tftypes.NewValue(tftypes.String, tftypes.UnknownValue),
	})
	stateCfg, _ := machineConfigValue(t, ctx, map[string]tftypes.Value{
		"disk_id":  tftypes.NewValue(tftypes.String, "dsk_1"),
		"point_id": tftypes.NewValue(tftypes.String, "pnt_10000000000000000001"),
		"kind":     tftypes.NewValue(tftypes.String, "oci"),
	})
	resp := &planmodifier.StringResponse{PlanValue: types.StringUnknown()}
	machineKindRequiresReplace{}.PlanModifyString(ctx, planmodifier.StringRequest{
		Config:      cfg,
		State:       tfsdk.State{Raw: stateCfg.Raw, Schema: cfg.Schema},
		Plan:        tfsdk.Plan(cfg),
		StateValue:  types.StringValue("oci"),
		PlanValue:   types.StringUnknown(),
		ConfigValue: types.StringUnknown(),
	}, resp)
	if resp.Diagnostics.HasError() || !resp.PlanValue.IsUnknown() || !resp.RequiresReplace {
		t.Fatalf("unknown explicit fork kind plan = %v, replace %t, diags %v", resp.PlanValue, resp.RequiresReplace, resp.Diagnostics)
	}

	// An omitted kind is different: it continues to inherit prior state. Use a
	// non-null plan and a different sentinel so an early return cannot pass.
	omitted, _ := machineConfigValue(t, ctx, map[string]tftypes.Value{
		"disk_id":  tftypes.NewValue(tftypes.String, "dsk_1"),
		"point_id": tftypes.NewValue(tftypes.String, "pnt_10000000000000000001"),
	})
	resp = &planmodifier.StringResponse{PlanValue: types.StringValue("efi")}
	machineKindRequiresReplace{}.PlanModifyString(ctx, planmodifier.StringRequest{
		Config: omitted, State: tfsdk.State{Raw: stateCfg.Raw, Schema: cfg.Schema},
		Plan:       tfsdk.Plan{Raw: omitted.Raw, Schema: cfg.Schema},
		StateValue: types.StringValue("oci"), PlanValue: types.StringValue("efi"), ConfigValue: types.StringNull(),
	}, resp)
	if resp.Diagnostics.HasError() || !resp.PlanValue.Equal(types.StringValue("oci")) || resp.RequiresReplace {
		t.Fatalf("omitted fork kind plan = %v, replace %t, diags %v", resp.PlanValue, resp.RequiresReplace, resp.Diagnostics)
	}
}

func TestMachineKindRequiresReplaceSkipsCreateAndDestroy(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name        string
		attrs       map[string]tftypes.Value
		stateRaw    bool
		planRaw     bool
		stateValue  types.String
		planValue   types.String
		wantReplace bool
	}{
		{
			name: "direct OCI create", attrs: map[string]tftypes.Value{
				"disk_id": tftypes.NewValue(tftypes.String, "dsk_1"),
				"kind":    tftypes.NewValue(tftypes.String, "oci"),
			},
			planRaw: true, stateValue: types.StringNull(), planValue: types.StringValue("oci"),
		},
		{
			name: "direct EFI create", attrs: map[string]tftypes.Value{
				"disk_id": tftypes.NewValue(tftypes.String, "dsk_1"),
				"kind":    tftypes.NewValue(tftypes.String, "efi"),
			},
			planRaw: true, stateValue: types.StringNull(), planValue: types.StringValue("efi"),
		},
		{
			name: "unknown point create", attrs: map[string]tftypes.Value{
				"disk_id":  tftypes.NewValue(tftypes.String, "dsk_1"),
				"point_id": tftypes.NewValue(tftypes.String, tftypes.UnknownValue),
			},
			planRaw: true, stateValue: types.StringNull(), planValue: types.StringValue("oci"),
		},
		{
			name: "direct kind update", attrs: map[string]tftypes.Value{
				"disk_id": tftypes.NewValue(tftypes.String, "dsk_1"),
				"kind":    tftypes.NewValue(tftypes.String, "efi"),
			},
			stateRaw: true, planRaw: true, stateValue: types.StringValue("oci"), planValue: types.StringValue("efi"), wantReplace: true,
		},
		{
			name: "destroy", attrs: map[string]tftypes.Value{
				"disk_id": tftypes.NewValue(tftypes.String, "dsk_1"),
			},
			stateRaw: true, stateValue: types.StringValue("oci"), planValue: types.StringNull(),
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg, object := machineConfigValue(t, ctx, tt.attrs)
			stateRaw := tftypes.NewValue(object, nil)
			if tt.stateRaw {
				stateRaw = cfg.Raw
			}
			planRaw := tftypes.NewValue(object, nil)
			if tt.planRaw {
				planRaw = cfg.Raw
			}
			resp := &planmodifier.StringResponse{PlanValue: tt.planValue}
			machineKindRequiresReplace{}.PlanModifyString(ctx, planmodifier.StringRequest{
				Config:      cfg,
				State:       tfsdk.State{Raw: stateRaw, Schema: cfg.Schema},
				Plan:        tfsdk.Plan{Raw: planRaw, Schema: cfg.Schema},
				StateValue:  tt.stateValue,
				PlanValue:   tt.planValue,
				ConfigValue: tt.planValue,
			}, resp)
			if resp.Diagnostics.HasError() || resp.RequiresReplace != tt.wantReplace {
				t.Fatalf("replace = %t, want %t; diagnostics = %v", resp.RequiresReplace, tt.wantReplace, resp.Diagnostics)
			}
		})
	}
}

func TestMachineModifyPlanForkInheritance(t *testing.T) {
	ctx := context.Background()
	cfg, object := machineConfigValue(t, ctx, map[string]tftypes.Value{
		"disk_id":  tftypes.NewValue(tftypes.String, "dsk_1"),
		"point_id": tftypes.NewValue(tftypes.String, "pnt_10000000000000000001"),
	})
	// Build a complete proposed object with schema defaults represented as
	// known values; ModifyPlan changes only the inherited fields under test.
	values := map[string]tftypes.Value{}
	for name, typ := range object.AttributeTypes {
		values[name] = tftypes.NewValue(typ, nil)
	}
	values["disk_id"] = tftypes.NewValue(tftypes.String, "dsk_1")
	values["point_id"] = tftypes.NewValue(tftypes.String, "pnt_10000000000000000001")
	values["kind"] = tftypes.NewValue(tftypes.String, "oci")
	values["cpus"] = tftypes.NewValue(tftypes.Number, 1)
	values["memory_bytes"] = tftypes.NewValue(tftypes.Number, 1<<30)
	values["egress_all"] = tftypes.NewValue(tftypes.Bool, true)
	proposed := tftypes.NewValue(object, values)
	resp := &resource.ModifyPlanResponse{Plan: tfsdk.Plan{Schema: cfg.Schema, Raw: proposed}}
	(&machineResource{}).ModifyPlan(ctx, resource.ModifyPlanRequest{
		Config: cfg,
		Plan:   tfsdk.Plan{Schema: cfg.Schema, Raw: proposed},
		State:  tfsdk.State{Schema: cfg.Schema, Raw: tftypes.NewValue(object, nil)},
	}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("ModifyPlan: %v", resp.Diagnostics)
	}
	var plan machineModel
	resp.Diagnostics.Append(resp.Plan.Get(ctx, &plan)...)
	if !plan.Kind.IsUnknown() || !plan.CPUs.IsUnknown() || !plan.MemoryBytes.IsUnknown() {
		t.Fatalf("inherited kind/cpus/memory = %v/%v/%v, want unknown", plan.Kind, plan.CPUs, plan.MemoryBytes)
	}
}

// The restoration budget: restorePhase runs on a context detached from the
// request's (which may be cancelled the moment the update returns), with its
// own 30s bound. A read or mutation inside it must respect that bound, and a
// cancelled request context must not stop the restoration from running.
func TestRestorePhaseRunsOnDetachedBudget(t *testing.T) {
	fresh := &client.Machine{ID: "mch_1", Phase: "running", WantedPhase: "running"}
	stub := &machineUpdateClient{current: fresh, restored: &client.Machine{ID: "mch_1", Phase: "paused", WantedPhase: "paused"}}
	r := &machineResource{baseResource: baseResource{client: stub}}

	// A request context already cancelled: the restoration still runs, on
	// its own budget.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got, err := r.restorePhase(ctx, "mch_1", "paused", fresh)
	if err != nil {
		t.Fatalf("restorePhase on a cancelled request context: %v", err)
	}
	if got == nil || got.Phase != "paused" {
		t.Fatalf("machine = %#v, want the restored paused machine", got)
	}
	if strings.Join(stub.calls, ",") != "get,pause" {
		t.Fatalf("calls = %v, want the confirmation read and the pause on the detached budget", stub.calls)
	}

	// The restoration budget is bounded: a Get that stalls until its context
	// ends returns the last-known machine with the cannot-confirm error
	// rather than hanging. The 30s budget must actually cut it.
	slow := &slowRestoreGet{}
	r2 := &machineResource{baseResource: baseResource{client: slow}}
	start := time.Now()
	_, err = r2.restorePhase(context.Background(), "mch_1", "paused", fresh)
	elapsed := time.Since(start)
	if err == nil || !strings.Contains(err.Error(), "cannot confirm current phase") {
		t.Fatalf("error = %v, want the cannot-confirm error", err)
	}
	if elapsed > 35*time.Second {
		t.Fatalf("stalled confirmation read held the restoration for %s, want the 30s budget to cut it", elapsed)
	}
	if elapsed < 25*time.Second {
		t.Fatalf("stalled confirmation read returned after %s; the 30s budget must bound it, not an instant cancel", elapsed)
	}
}

// slowRestoreGet answers Get only once its call context ends: the budget is
// what cuts it.
type slowRestoreGet struct {
	machineUpdateClient
}

func (c *slowRestoreGet) GetMachine(ctx context.Context, id string) (*client.Machine, error) {
	c.record("get")
	<-ctx.Done()
	return nil, ctx.Err()
}
