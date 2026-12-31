package provider

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

// createCallClient records point lookups separately: fork validation may read
// the point, but a rejected fork must never reach CreateMachine.
type createCallClient struct {
	forkCreateClient
	pointCalls int
	env        client.MachineEnvironment
}

func (c *createCallClient) GetPoint(ctx context.Context, id string) (*client.Point, error) {
	c.pointCalls++
	return c.forkCreateClient.GetPoint(ctx, id)
}

func (c *createCallClient) SetMachineEnvironment(_ context.Context, _ string, env client.MachineEnvironment) (*client.Machine, error) {
	c.calls = append(c.calls, "environment")
	c.env = env
	return c.environment, c.envErr
}

// createReviewClient also records GetPoint, which reviewCallClient leaves to
// its embedded nil interface. No RPC is valid for these rejection cases.
type createReviewClient struct {
	reviewCallClient
}

func (c *createReviewClient) GetPoint(context.Context, string) (*client.Point, error) {
	c.calls = append(c.calls, "GetPoint")
	return nil, errors.New("unexpected GetPoint")
}

// runMachineCreate leaves the response state null initially and reports whether
// Create replaced it. In particular, it does not decode a null error state into
// machineModel or initialize state in a way that hides a missing partial write.
func runMachineCreate(t *testing.T, c client.Client, plan machineModel) (machineModel, *resource.CreateResponse, bool) {
	t.Helper()
	return runMachineCreateConfig(t, c, plan, plan)
}

func runMachineCreateConfig(t *testing.T, c client.Client, plan, cfg machineModel) (machineModel, *resource.CreateResponse, bool) {
	t.Helper()
	ctx := context.Background()
	r := &machineResource{}
	sch := schemaOf(t, r)
	configure(t, r, c)
	planned := tfsdk.Plan{Schema: sch}
	if diags := planned.Set(ctx, plan); diags.HasError() {
		t.Fatalf("plan: %v", diags)
	}
	configState := tfsdk.State{Schema: sch}
	if diags := configState.Set(ctx, cfg); diags.HasError() {
		t.Fatalf("config: %v", diags)
	}
	configured := tfsdk.Config{Schema: sch, Raw: configState.Raw}
	resp := &resource.CreateResponse{State: tfsdk.State{
		Schema: sch,
		Raw:    tftypes.NewValue(sch.Type().TerraformType(ctx), nil),
	}}
	r.Create(ctx, resource.CreateRequest{
		Config: configured,
		Plan:   planned,
	}, resp)
	var got machineModel
	if resp.State.Raw.IsNull() {
		return got, resp, false
	}
	if diags := resp.State.Get(ctx, &got); diags.HasError() {
		t.Fatalf("resulting state: %v", diags)
	}
	return got, resp, true
}

func createMachinePlan(ctx context.Context, m *client.Machine) machineModel {
	plan := machineState(ctx, m, nil, nil)
	plan.ID = types.StringNull()
	plan.Phase = types.StringNull()
	plan.On = types.StringNull()
	plan.IPAddress = types.StringNull()
	plan.Name = types.StringNull()
	plan.Labels = types.MapNull(types.StringType)
	plan.Tags = types.ListNull(types.StringType)
	plan.MaxCPUs = types.Int64Null()
	plan.MaxMemory = types.Int64Null()
	plan.EgressAll = types.BoolValue(true)
	plan.EgressRules = types.ListNull(egressRuleObjectType())
	return plan
}

// capturedInside models Inside inherited from the point by FromPoint. None of
// it is confirmed user configuration after an unconfirmed fork create failure.
func capturedInside() *client.Inside {
	return &client.Inside{
		Command: []string{"/captured"},
		Args:    []string{"--captured"},
		Env: map[string]client.EnvValue{
			"CAPTURED":        {Value: "from-point"},
			"CAPTURED_SECRET": {Secret: &client.SecretRef{Store: "sto_1", Name: "CAPTURED"}},
		},
		EnvFrom: []string{"sto_captured"},
		Files: []client.SecretFile{{
			Path: "/captured", Secret: client.SecretRef{Store: "sto_1", Name: "CAPTURED"},
		}},
	}
}

func createMachineStub() *createCallClient {
	return &createCallClient{forkCreateClient: forkCreateClient{recordingMachineClient: recordingMachineClient{
		created: &client.Machine{ID: "mch_created", Kind: "oci", Phase: "running", WantedPhase: "running", CPUs: 2, MemoryBytes: 2048, Inside: capturedInside()},
		waited:  &client.Machine{ID: "mch_created", Kind: "oci", Phase: "running", WantedPhase: "running", CPUs: 2, MemoryBytes: 2048, Inside: capturedInside()},
		stop:    &client.Machine{ID: "mch_created", Kind: "oci", Phase: "stopped", WantedPhase: "stopped", CPUs: 2, MemoryBytes: 2048, Inside: capturedInside()},
		environment: &client.Machine{
			ID: "mch_created", Kind: "oci", Phase: "stopped", WantedPhase: "stopped", CPUs: 2, MemoryBytes: 2048,
			Inside: &client.Inside{Env: map[string]client.EnvValue{
				"CAPTURED": {Value: "from-point"},
				"TOKEN":    {Value: "confirmed"},
			}},
		},
		started: &client.Machine{ID: "mch_created", Kind: "oci", Phase: "running", WantedPhase: "running", CPUs: 2, MemoryBytes: 2048, Inside: capturedInside()},
	}}}
}

// A failure after CreateMachine must retain the created ID and planned fork
// source. Before SetMachineEnvironment succeeds, all six inside attributes are
// null, including values inherited from the point or returned with an error.
func TestMachineCreatePostCreateFailuresRetainConfirmedState(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name        string
		running     bool
		configure   func(*createCallClient)
		wantCalls   string
		retainToken bool
		wantToken   string
	}{
		{
			name: "initial wait", running: false,
			configure: func(c *createCallClient) {
				c.created.Phase, c.created.WantedPhase = "stopped", "running"
				c.waited = nil
				c.waitErr = errors.New("injected wait failure")
			},
			wantCalls: "create,wait",
		},
		{
			name: "stop", running: false,
			configure: func(c *createCallClient) {
				c.stop = nil
				c.stopErr = errors.New("injected stop failure")
			},
			wantCalls: "create,stop",
		},
		{
			name:    "environment",
			running: true,
			configure: func(c *createCallClient) {
				c.environment = nil
				c.envErr = errors.New("injected environment failure")
			},
			wantCalls: "create,stop,environment",
		},
		{
			name:    "ambiguous environment error returns object",
			running: true,
			configure: func(c *createCallClient) {
				c.environment.Inside.Env["TOKEN"] = client.EnvValue{Value: "ambiguous"}
				c.envErr = errors.New("injected ambiguous environment failure")
			},
			wantCalls: "create,stop,environment",
		},
		{
			name:    "start",
			running: true,
			configure: func(c *createCallClient) {
				c.started = nil
				c.startErr = errors.New("injected start failure")
			},
			wantCalls: "create,stop,environment,start", retainToken: true, wantToken: "desired",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			plan := createMachinePlan(ctx, &client.Machine{
				Kind: "oci", Phase: "running", WantedPhase: "running", CPUs: 2, MemoryBytes: 2048,
				BootDiskID: "dsk_copy", FromPoint: "pnt_00000000000000000001",
				Inside: &client.Inside{Env: map[string]client.EnvValue{"TOKEN": {Value: "desired"}}},
			})
			plan.Running = types.BoolValue(tt.running)
			stub := createMachineStub()
			tt.configure(stub)
			got, resp, stateSet := runMachineCreate(t, stub, plan)
			requirePartialCreateError(t, resp, "Create machine failed")
			if !stateSet {
				t.Fatal("Create left null state, want the created machine ID retained")
			}
			if got.ID.ValueString() != "mch_created" {
				t.Fatalf("created ID = %q, want mch_created", got.ID.ValueString())
			}
			if got.PointID.ValueString() != "pnt_00000000000000000001" || got.DiskID.ValueString() != "dsk_copy" {
				t.Fatalf("fork identity = %q/%q, want pnt_source/dsk_copy", got.PointID.ValueString(), got.DiskID.ValueString())
			}
			if strings.Join(stub.calls, ",") != tt.wantCalls {
				t.Fatalf("calls = %v, want %s", stub.calls, tt.wantCalls)
			}
			token, tokenOK := got.Env.Elements()["TOKEN"]
			if tokenOK != tt.retainToken {
				t.Errorf("env TOKEN = %v (present %t), want present %t; unconfirmed desired environment must be omitted", token, tokenOK, tt.retainToken)
			} else if tokenOK && token.(types.String).ValueString() != tt.wantToken {
				t.Errorf("env TOKEN = %q, want confirmed desired value %q", token.(types.String).ValueString(), tt.wantToken)
			}
			if !tt.retainToken {
				for name, value := range map[string]interface{ IsNull() bool }{
					"command": got.Command, "args": got.Args,
					"env": got.Env, "env_secret": got.EnvSecret,
					"env_from": got.EnvFrom, "secret_files": got.SecretFiles,
				} {
					if !value.IsNull() {
						t.Errorf("%s = %v, want null before environment is confirmed", name, value)
					}
				}
			}
		})
	}
}

func TestDirectOCICreateSpecCarriesFullEnvironment(t *testing.T) {
	ctx := context.Background()
	plan := createMachinePlan(ctx, &client.Machine{Kind: "oci", Phase: "running", WantedPhase: "running", CPUs: 1, MemoryBytes: 1024, BootDiskID: "dsk_1"})
	plan.Env = types.MapValueMust(types.StringType, map[string]attr.Value{"LITERAL": types.StringValue("value")})
	plan.EnvSecret = types.MapValueMust(types.StringType, map[string]attr.Value{"SECRET": types.StringValue("sto_1/SECRET")})
	plan.EnvFrom = types.ListValueMust(types.StringType, []attr.Value{types.StringValue("sto_2")})
	plan.SecretFiles = types.ListValueMust(secretFileObjectType(), []attr.Value{types.ObjectValueMust(secretFileObjectType().(types.ObjectType).AttrTypes, map[string]attr.Value{
		"path": types.StringValue("/run/secret"), "secret": types.StringValue("sto_1/FILE"),
		"mode": types.StringValue("0400"), "user": types.StringValue("app"),
	})})
	stub := createMachineStub()
	got, resp, stateSet := runMachineCreate(t, stub, plan)
	if resp.Diagnostics.HasError() {
		t.Fatalf("Create: %v", resp.Diagnostics)
	}
	if !stateSet || got.ID.ValueString() != "mch_created" {
		t.Fatalf("state set/ID = %t/%q, want created machine", stateSet, got.ID.ValueString())
	}
	want := client.MachineEnvironment{
		Env: map[string]client.EnvValue{
			"LITERAL": {Value: "value"},
			"SECRET":  {Secret: &client.SecretRef{Store: "sto_1", Name: "SECRET"}},
		},
		EnvFrom: []string{"sto_2"},
		Files: []client.SecretFile{{
			Path: "/run/secret", Secret: client.SecretRef{Store: "sto_1", Name: "FILE"}, Mode: "0400", User: "app",
		}},
	}
	if stub.spec.Environment == nil || !reflect.DeepEqual(*stub.spec.Environment, want) {
		t.Fatalf("create environment = %#v, want %#v", stub.spec.Environment, want)
	}
	if strings.Join(stub.calls, ",") != "create" {
		t.Fatalf("calls = %v, want direct OCI create only", stub.calls)
	}
}

func TestDirectOCICreateRunningFalseStopsAfterCreate(t *testing.T) {
	ctx := context.Background()
	plan := createMachinePlan(ctx, &client.Machine{Kind: "oci", Phase: "running", WantedPhase: "running", CPUs: 1, MemoryBytes: 1024, BootDiskID: "dsk_1"})
	plan.Running = types.BoolValue(false)
	stub := createMachineStub()
	stub.created.Phase, stub.created.WantedPhase = "stopped", "running"
	got, resp, stateSet := runMachineCreate(t, stub, plan)
	if resp.Diagnostics.HasError() {
		t.Fatalf("Create: %v", resp.Diagnostics)
	}
	if stub.wait || strings.Join(stub.calls, ",") != "create,wait,stop" {
		t.Fatalf("wait/calls = %t/%v, want create without wait, settle, then stop", stub.wait, stub.calls)
	}
	if !stateSet || got.ID.ValueString() != "mch_created" || got.Running.ValueBool() {
		t.Fatalf("state set/ID/running = %t/%q/%v, want created stopped machine", stateSet, got.ID.ValueString(), got.Running.ValueBool())
	}
}

// Resolved create-time validation happens before the first RPC, including the
// collisions that ValidateConfig could not see while values were unknown.
func TestMachineCreateResolvedValidationMakesNoRPC(t *testing.T) {
	ctx := context.Background()
	stringMap := func(values map[string]string) types.Map {
		elements := make(map[string]attr.Value, len(values))
		for key, value := range values {
			elements[key] = types.StringValue(value)
		}
		return types.MapValueMust(types.StringType, elements)
	}
	for _, tt := range []struct {
		name    string
		mutate  func(*machineModel)
		summary string
	}{
		{name: "missing boot source", mutate: func(p *machineModel) {
			p.DiskID, p.PointID = types.StringNull(), types.StringNull()
		}, summary: "Missing boot source"},
		{name: "conflicting boot source", mutate: func(p *machineModel) {
			p.PointID, p.DiskID = types.StringValue("pnt_00000000000000000001"), types.StringNull()
		}, summary: "Fork needs a copied boot disk"},
		{name: "environment collision", mutate: func(p *machineModel) {
			p.Env = stringMap(map[string]string{"TOKEN": "literal"})
			p.EnvSecret = stringMap(map[string]string{"TOKEN": "sto_1/TOKEN"})
		}, summary: "Duplicate environment variable"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			plan := createMachinePlan(ctx, &client.Machine{Kind: "oci", Phase: "running", WantedPhase: "running", CPUs: 1, MemoryBytes: 1024, BootDiskID: "dsk_1"})
			tt.mutate(&plan)
			stub := &createReviewClient{reviewCallClient: reviewCallClient{t: t}}
			_, resp, stateSet := runMachineCreate(t, stub, plan)
			if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Summary(), tt.summary) {
				t.Errorf("diagnostics = %v, want %q", resp.Diagnostics, tt.summary)
			}
			if len(stub.calls) != 0 {
				t.Errorf("RPCs after invalid resolved create: %v", stub.calls)
			}
			if stateSet {
				t.Error("rejected create wrote state")
			}
		})
	}
}

func TestMachineCreateValidatesResolvedPlanNotConfig(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name    string
		mutate  func(*machineModel)
		summary string
	}{
		{name: "non-OCI command", mutate: func(p *machineModel) {
			p.Kind = types.StringValue("efi")
			p.Command = types.ListValueMust(types.StringType, []attr.Value{types.StringValue("/bin/sh")})
		}, summary: "Unsupported on a non-OCI create"},
		{name: "environment collision", mutate: func(p *machineModel) {
			p.Env = types.MapValueMust(types.StringType, map[string]attr.Value{"TOKEN": types.StringValue("literal")})
			p.EnvSecret = types.MapValueMust(types.StringType, map[string]attr.Value{"TOKEN": types.StringValue("sto_1/TOKEN")})
		}, summary: "Duplicate environment variable"},
		{name: "unknown egress does not become allow all", mutate: func(p *machineModel) {
			p.EgressAll = types.BoolUnknown()
		}, summary: "Unresolved create value"},
		{name: "unknown network", mutate: func(p *machineModel) {
			p.NetworkID = types.StringUnknown()
		}, summary: "Unresolved create value"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			plan := createMachinePlan(ctx, &client.Machine{Kind: "oci", Phase: "running", WantedPhase: "running", CPUs: 1, MemoryBytes: 1024, BootDiskID: "dsk_1"})
			cfg := plan
			tt.mutate(&plan)
			stub := &createReviewClient{reviewCallClient: reviewCallClient{t: t}}
			_, resp, stateSet := runMachineCreateConfig(t, stub, plan, cfg)
			if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Summary(), tt.summary) {
				t.Fatalf("diagnostics = %v, want %q", resp.Diagnostics, tt.summary)
			}
			if len(stub.calls) != 0 {
				t.Fatalf("RPCs after invalid resolved plan: %v", stub.calls)
			}
			if stateSet {
				t.Fatal("rejected create wrote state")
			}
		})
	}
}

// Create must not turn an unresolved boot source into an empty-string RPC.
// ValidateConfig defers unknown values; apply must reject them if still unknown.
func TestMachineCreateRejectsUnknownBootSourceBeforeRPC(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name   string
		mutate func(*machineModel)
	}{
		{name: "unknown disk_id", mutate: func(p *machineModel) {
			p.DiskID = types.StringUnknown()
		}},
		{name: "unknown point_id", mutate: func(p *machineModel) {
			p.PointID = types.StringUnknown()
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			plan := createMachinePlan(ctx, &client.Machine{Kind: "oci", Phase: "running", WantedPhase: "running", CPUs: 1, MemoryBytes: 1024, BootDiskID: "dsk_1"})
			tt.mutate(&plan)
			stub := &createReviewClient{reviewCallClient: reviewCallClient{t: t}}
			_, resp, stateSet := runMachineCreate(t, stub, plan)
			if !resp.Diagnostics.HasError() || resp.Diagnostics.Errors()[0].Summary() != "Unresolved boot source" {
				t.Errorf("diagnostics = %v, want Unresolved boot source", resp.Diagnostics)
			}
			if len(stub.calls) != 0 {
				t.Errorf("RPCs for unresolved boot source: %v", stub.calls)
			}
			if stateSet {
				t.Error("create with unresolved boot source wrote state")
			}
		})
	}
}

func TestForkCreateValidatesExplicitInheritanceBeforeMutation(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name            string
		point           *client.Point
		mutate          func(*machineModel)
		mutateConfig    func(*machineModel)
		wantSummary     string
		wantPoints      int
		wantCreate      bool
		omitInheritance bool
	}{
		{
			name: "matching explicit values", point: &client.Point{ID: "pnt_00000000000000000001", Kind: "oci", CPUs: 2, MemoryBytes: 2048},
			mutate: func(p *machineModel) {
				p.Kind, p.CPUs, p.MemoryBytes = types.StringValue("oci"), types.Int64Value(2), types.Int64Value(2048)
			},
			wantPoints: 1, wantCreate: true,
		},
		{
			name: "kind mismatch", point: &client.Point{ID: "pnt_00000000000000000001", Kind: "oci", CPUs: 2, MemoryBytes: 2048},
			mutate:      func(p *machineModel) { p.Kind = types.StringValue("efi") },
			wantSummary: "Fork kind mismatch", wantPoints: 1,
		},
		{
			name: "cpus mismatch", point: &client.Point{ID: "pnt_00000000000000000001", Kind: "oci", CPUs: 2, MemoryBytes: 2048},
			mutate:      func(p *machineModel) { p.CPUs = types.Int64Value(1) },
			wantSummary: "Fork size mismatch", wantPoints: 1,
		},
		{
			name: "memory mismatch", point: &client.Point{ID: "pnt_00000000000000000001", Kind: "oci", CPUs: 2, MemoryBytes: 2048},
			mutate:      func(p *machineModel) { p.MemoryBytes = types.Int64Value(1024) },
			wantSummary: "Fork size mismatch", wantPoints: 1,
		},
		{
			name: "unknown config kind with known plan mismatch", point: &client.Point{ID: "pnt_00000000000000000001", Kind: "oci", CPUs: 2, MemoryBytes: 2048},
			mutate:       func(p *machineModel) { p.Kind = types.StringValue("efi") },
			mutateConfig: func(p *machineModel) { p.Kind = types.StringUnknown() },
			wantSummary:  "Fork kind mismatch", wantPoints: 1,
		},
		{
			name: "unknown config cpus with known plan mismatch", point: &client.Point{ID: "pnt_00000000000000000001", Kind: "oci", CPUs: 2, MemoryBytes: 2048},
			mutate:       func(p *machineModel) { p.CPUs = types.Int64Value(1) },
			mutateConfig: func(p *machineModel) { p.CPUs = types.Int64Unknown() },
			wantSummary:  "Fork size mismatch", wantPoints: 1,
		},
		{
			name: "unknown config memory with known plan mismatch", point: &client.Point{ID: "pnt_00000000000000000001", Kind: "oci", CPUs: 2, MemoryBytes: 2048},
			mutate:       func(p *machineModel) { p.MemoryBytes = types.Int64Value(1024) },
			mutateConfig: func(p *machineModel) { p.MemoryBytes = types.Int64Unknown() },
			wantSummary:  "Fork size mismatch", wantPoints: 1,
		},
		{
			name: "omitted values inherit without point lookup",
			mutate: func(p *machineModel) {
				p.Kind, p.CPUs, p.MemoryBytes = types.StringUnknown(), types.Int64Unknown(), types.Int64Unknown()
			},
			wantCreate:      true,
			omitInheritance: true,
		},
		{
			name: "EFI fork environment", point: &client.Point{ID: "pnt_00000000000000000001", Kind: "efi", CPUs: 2, MemoryBytes: 2048},
			mutate: func(p *machineModel) {
				p.Env = types.MapValueMust(types.StringType, map[string]attr.Value{"TOKEN": types.StringValue("desired")})
			},
			wantSummary: "Unsupported on an EFI fork create", wantPoints: 1, omitInheritance: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			plan := createMachinePlan(ctx, &client.Machine{
				Kind: "oci", Phase: "running", WantedPhase: "running", CPUs: 2, MemoryBytes: 2048,
				BootDiskID: "dsk_copy", FromPoint: "pnt_00000000000000000001",
			})
			cfg := plan
			tt.mutate(&cfg)
			if tt.mutateConfig != nil {
				tt.mutateConfig(&cfg)
			}
			if tt.omitInheritance {
				cfg.Kind, cfg.CPUs, cfg.MemoryBytes = types.StringNull(), types.Int64Null(), types.Int64Null()
			}
			tt.mutate(&plan)
			stub := createMachineStub()
			stub.point = tt.point
			got, resp, stateSet := runMachineCreateConfig(t, stub, plan, cfg)
			if stub.pointCalls != tt.wantPoints {
				t.Fatalf("GetPoint calls = %d, want %d", stub.pointCalls, tt.wantPoints)
			}
			created := len(stub.calls) > 0 && stub.calls[0] == "create"
			if created != tt.wantCreate {
				t.Fatalf("calls = %v, diagnostics = %v; CreateMachine reached = %t, want %t", stub.calls, resp.Diagnostics, created, tt.wantCreate)
			}
			if tt.wantSummary != "" {
				if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Summary(), tt.wantSummary) {
					t.Fatalf("diagnostics = %v, want %q", resp.Diagnostics, tt.wantSummary)
				}
				if stateSet {
					t.Error("rejected fork wrote state")
				}
				return
			}
			if resp.Diagnostics.HasError() {
				t.Fatalf("Create: %v", resp.Diagnostics)
			}
			if !stateSet || got.ID.ValueString() != "mch_created" {
				t.Fatalf("state set/ID = %t/%q, want created machine", stateSet, got.ID.ValueString())
			}
		})
	}
}

// A fork whose configuration sets env = {} explicitly (an empty, known map)
// is not an omission: the fork must run the clearing environment RPC, not
// inherit the point's captured variables silently. Omitted stays inheritance.
func TestMachineCreateForkExplicitEmptyEnvSendsClearingRPC(t *testing.T) {
	ctx := context.Background()
	base := func() (machineModel, machineModel) {
		plan := createMachinePlan(ctx, &client.Machine{
			Kind: "oci", Phase: "running", WantedPhase: "running", CPUs: 2, MemoryBytes: 2048,
			BootDiskID: "dsk_copy", FromPoint: "pnt_00000000000000000001",
		})
		return plan, plan
	}

	// Explicit empty: the environment RPC runs (stop, environment, start —
	// running defaults true).
	plan, cfg := base()
	plan.Env = types.MapValueMust(types.StringType, map[string]attr.Value{})
	cfg.Env = plan.Env
	stub := createMachineStub()
	got, resp, stateSet := runMachineCreateConfig(t, stub, plan, cfg)
	if resp.Diagnostics.HasError() {
		t.Fatalf("create with env = {}: %v", resp.Diagnostics)
	}
	if !stateSet || got.ID.ValueString() != "mch_created" {
		t.Fatalf("state set/ID = %t/%q, want created machine", stateSet, got.ID.ValueString())
	}
	if strings.Join(stub.calls, ",") != "create,stop,environment,start" {
		t.Fatalf("calls = %v, want the clearing environment applied (create,stop,environment,start)", stub.calls)
	}
	if len(stub.env.Env) != 0 {
		t.Errorf("environment RPC carried %v, want an explicit clearing (empty set)", stub.env.Env)
	}

	// Omitted: inheritance, no environment RPC.
	plan, cfg = base()
	cfg.Env = types.MapNull(types.StringType)
	stub = createMachineStub()
	if _, resp, _ := runMachineCreateConfig(t, stub, plan, cfg); resp.Diagnostics.HasError() {
		t.Fatalf("create with env omitted: %v", resp.Diagnostics)
	}
	if strings.Contains(strings.Join(stub.calls, ","), "environment") {
		t.Errorf("calls = %v, want no environment RPC when env is omitted (the fork inherits)", stub.calls)
	}

	// Explicit empty with running = true must NOT boot the fork running
	// first: the create request says start=false, so the fork never runs
	// with the point's captured variables before the clearing RPC lands.
	// A snapshot or an event watcher watching between create and stop would
	// otherwise see the machine running on the inherited environment the
	// configuration explicitly asked to clear.
	plan, cfg = base()
	plan.Env = types.MapValueMust(types.StringType, map[string]attr.Value{})
	cfg.Env = plan.Env
	plan.Running = types.BoolValue(true)
	cfg.Running = types.BoolValue(true)
	stub = createMachineStub()
	got, resp, stateSet = runMachineCreateConfig(t, stub, plan, cfg)
	if resp.Diagnostics.HasError() {
		t.Fatalf("create with env = {} and running = true: %v", resp.Diagnostics)
	}
	if !stateSet || got.ID.ValueString() != "mch_created" {
		t.Fatalf("state set/ID = %t/%q, want created machine", stateSet, got.ID.ValueString())
	}
	if strings.Join(stub.calls, ",") != "create,stop,environment,start" {
		t.Fatalf("calls = %v, want the fork created stopped and cleared before its start", stub.calls)
	}
}

// A fork whose configuration sets env = {} (forkClearsEnv) that fails after
// CreateMachine returned — an injected stop or environment failure — must not
// record the empty env in state: the clearing RPC never confirmed, so the
// state must not claim the point's captured variables were cleared (or that
// the fork holds its inherited Inside). The unconfirmed failure path nulls
// every inside attribute; this pins env among them.
func TestMachineCreateForkExplicitEmptyEnvFailureRecordsNullEnv(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name      string
		configure func(*createCallClient)
		wantCalls string
	}{
		{
			name: "stop",
			configure: func(c *createCallClient) {
				c.stop = nil
				c.stopErr = errors.New("injected stop failure")
			},
			wantCalls: "create,stop",
		},
		{
			name: "environment",
			configure: func(c *createCallClient) {
				c.environment = nil
				c.envErr = errors.New("injected environment failure")
			},
			wantCalls: "create,stop,environment",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			plan := createMachinePlan(ctx, &client.Machine{
				Kind: "oci", Phase: "running", WantedPhase: "running", CPUs: 2, MemoryBytes: 2048,
				BootDiskID: "dsk_copy", FromPoint: "pnt_00000000000000000001",
			})
			plan.Env = types.MapValueMust(types.StringType, map[string]attr.Value{})
			stub := createMachineStub()
			tt.configure(stub)
			got, resp, stateSet := runMachineCreateConfig(t, stub, plan, plan)
			requirePartialCreateError(t, resp, "Create machine failed")
			if !stateSet {
				t.Fatal("Create left null state, want the created machine ID retained")
			}
			if got.ID.ValueString() != "mch_created" {
				t.Fatalf("created ID = %q, want mch_created", got.ID.ValueString())
			}
			if strings.Join(stub.calls, ",") != tt.wantCalls {
				t.Fatalf("calls = %v, want %s", stub.calls, tt.wantCalls)
			}
			if !got.Env.IsNull() {
				t.Errorf("env = %v, want null: the clearing RPC never ran, so the failure must not record the configured empty env", got.Env)
			}
			if !got.EnvSecret.IsNull() || !got.EnvFrom.IsNull() || !got.SecretFiles.IsNull() {
				t.Errorf("env_secret/env_from/secret_files = %v/%v/%v, want all null on the unconfirmed failure", got.EnvSecret, got.EnvFrom, got.SecretFiles)
			}
		})
	}
}
