package provider

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

// machineConfigValue builds a resource-level config value for ValidateConfig:
// every attribute null except the ones given.
func machineConfigValue(t *testing.T, ctx context.Context, attrs map[string]tftypes.Value) (tfsdk.Config, tftypes.Object) {
	t.Helper()
	schemaResp := &resource.SchemaResponse{}
	(&machineResource{}).Schema(ctx, resource.SchemaRequest{}, schemaResp)
	sch := schemaResp.Schema
	object := sch.Type().TerraformType(ctx).(tftypes.Object)
	values := make(map[string]tftypes.Value, len(object.AttributeTypes))
	for name, attrType := range object.AttributeTypes {
		values[name] = tftypes.NewValue(attrType, nil)
	}
	for name, value := range attrs {
		values[name] = value
	}
	return tfsdk.Config{Raw: tftypes.NewValue(object, values), Schema: sch}, object
}

func validateMachineConfig(t *testing.T, attrs map[string]tftypes.Value) *resource.ValidateConfigResponse {
	t.Helper()
	ctx := context.Background()
	cfg, _ := machineConfigValue(t, ctx, attrs)
	resp := &resource.ValidateConfigResponse{}
	(&machineResource{}).ValidateConfig(ctx, resource.ValidateConfigRequest{Config: cfg}, resp)
	return resp
}

// A key set in both env and env_secret is contradictory: the secret reference
// overwrites the literal before any RPC.
func TestValidateConfigEnvEnvSecretOverlap(t *testing.T) {
	strMap := func(kv map[string]string) tftypes.Value {
		elem := make(map[string]tftypes.Value, len(kv))
		for k, v := range kv {
			elem[k] = tftypes.NewValue(tftypes.String, v)
		}
		return tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, elem)
	}

	// Overlapping key: rejected.
	resp := validateMachineConfig(t, map[string]tftypes.Value{
		"disk_id":    tftypes.NewValue(tftypes.String, "dsk_1"),
		"env":        strMap(map[string]string{"DB": "literal"}),
		"env_secret": strMap(map[string]string{"DB": "sto_1/DB"}),
	})
	if !resp.Diagnostics.HasError() {
		t.Fatal("env+env_secret with the same key was accepted")
	}
	if !strings.Contains(resp.Diagnostics.Errors()[0].Summary(), "Duplicate") {
		t.Fatalf("diagnostic = %q, want a duplicate-key error", resp.Diagnostics.Errors()[0].Summary())
	}

	// Disjoint keys: accepted.
	resp = validateMachineConfig(t, map[string]tftypes.Value{
		"disk_id":    tftypes.NewValue(tftypes.String, "dsk_1"),
		"env":        strMap(map[string]string{"A": "1"}),
		"env_secret": strMap(map[string]string{"B": "sto_1/B"}),
	})
	if resp.Diagnostics.HasError() {
		t.Fatalf("disjoint env/env_secret rejected: %v", resp.Diagnostics)
	}

	// Unknown maps are left alone (not yet resolved).
	resp = validateMachineConfig(t, map[string]tftypes.Value{
		"disk_id":    tftypes.NewValue(tftypes.String, "dsk_1"),
		"env":        tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, tftypes.UnknownValue),
		"env_secret": strMap(map[string]string{"B": "sto_1/B"}),
	})
	if resp.Diagnostics.HasError() {
		t.Fatalf("unknown env map rejected: %v", resp.Diagnostics)
	}

	// Map keys are known even when their values are not. The collision is
	// therefore already diagnosable and must not wait for apply.
	for _, tt := range []struct {
		name      string
		env       tftypes.Value
		envSecret tftypes.Value
	}{
		{
			name: "unknown literal value",
			env: tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, map[string]tftypes.Value{
				"DB": tftypes.NewValue(tftypes.String, tftypes.UnknownValue),
			}),
			envSecret: strMap(map[string]string{"DB": "sto_1/DB"}),
		},
		{
			name: "unknown secret value",
			env:  strMap(map[string]string{"DB": "literal"}),
			envSecret: tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, map[string]tftypes.Value{
				"DB": tftypes.NewValue(tftypes.String, tftypes.UnknownValue),
			}),
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			resp := validateMachineConfig(t, map[string]tftypes.Value{
				"disk_id": tftypes.NewValue(tftypes.String, "dsk_1"), "env": tt.env, "env_secret": tt.envSecret,
			})
			if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Summary(), "Duplicate environment variable") {
				t.Fatalf("diagnostics = %v, want duplicate-key error", resp.Diagnostics)
			}
		})
	}
}

func stringListValue(vals ...string) tftypes.Value {
	elem := make([]tftypes.Value, 0, len(vals))
	for _, v := range vals {
		elem = append(elem, tftypes.NewValue(tftypes.String, v))
	}
	return tftypes.NewValue(tftypes.List{ElementType: tftypes.String}, elem)
}

// command/args have no request field on an EFI boot or a point fork. General
// validation also runs for existing resources, so the create-only restriction
// is enforced immediately before Create's first RPC.
func TestCreateRejectsCommandArgsOnNonOCIWithoutRPC(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name  string
		attrs map[string]tftypes.Value
	}{
		{name: "EFI command", attrs: map[string]tftypes.Value{
			"disk_id": tftypes.NewValue(tftypes.String, "dsk_1"),
			"kind":    tftypes.NewValue(tftypes.String, "efi"),
			"command": stringListValue("/bin/sh"),
		}},
		{name: "fork args", attrs: map[string]tftypes.Value{
			"disk_id":  tftypes.NewValue(tftypes.String, "dsk_1"),
			"point_id": tftypes.NewValue(tftypes.String, "pnt_1"),
			"args":     stringListValue("-c", "echo hi"),
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg, _ := machineConfigValue(t, ctx, tt.attrs)
			stub := &reviewCallClient{t: t}
			r := &machineResource{}
			configure(t, r, stub)
			resp := &resource.CreateResponse{State: tfsdk.State{Schema: cfg.Schema, Raw: cfg.Raw}}
			r.Create(ctx, resource.CreateRequest{
				Config: cfg,
				Plan:   tfsdk.Plan{Schema: cfg.Schema, Raw: cfg.Raw},
			}, resp)
			if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Summary(), "Unsupported on a non-OCI create") {
				t.Fatalf("diagnostics = %v, want non-OCI create refusal", resp.Diagnostics)
			}
			if len(stub.calls) != 0 {
				t.Fatalf("RPCs after invalid non-OCI create: %v", stub.calls)
			}
		})
	}

	// ValidateConfig must not reject an existing EFI/fork resource during an
	// unrelated update merely because its create-only command/args are present.
	resp := validateMachineConfig(t, map[string]tftypes.Value{
		"disk_id": tftypes.NewValue(tftypes.String, "dsk_1"),
		"kind":    tftypes.NewValue(tftypes.String, "efi"),
		"command": stringListValue("/bin/sh"),
	})
	if resp.Diagnostics.HasError() {
		t.Fatalf("general validation rejected existing non-OCI configuration: %v", resp.Diagnostics)
	}
}

type recordingMachineClient struct {
	client.Client
	spec        client.MachineSpec
	wait        bool
	created     *client.Machine
	createErr   error
	stop        *client.Machine
	stopErr     error
	environment *client.Machine
	envErr      error
	started     *client.Machine
	startErr    error
	calls       []string
	waited      *client.Machine
	waitErr     error
}

func (c *recordingMachineClient) WaitMachinePhase(context.Context, string, string) (*client.Machine, error) {
	c.calls = append(c.calls, "wait")
	return c.waited, c.waitErr
}

func (c *recordingMachineClient) CreateMachine(_ context.Context, spec client.MachineSpec, wait bool) (*client.Machine, error) {
	c.calls = append(c.calls, "create")
	c.spec, c.wait = spec, wait
	return c.created, c.createErr
}
func (c *recordingMachineClient) StopMachine(context.Context, string, bool) (*client.Machine, error) {
	c.calls = append(c.calls, "stop")
	return c.stop, c.stopErr
}
func (c *recordingMachineClient) SetMachineEnvironment(context.Context, string, client.MachineEnvironment) (*client.Machine, error) {
	c.calls = append(c.calls, "environment")
	return c.environment, c.envErr
}
func (c *recordingMachineClient) StartMachine(context.Context, string) (*client.Machine, error) {
	c.calls = append(c.calls, "start")
	return c.started, c.startErr
}

func TestValidateResolvedMachineValuesServerComputedCreateUnknowns(t *testing.T) {
	base := createMachinePlan(context.Background(), &client.Machine{
		Kind: "oci", Phase: "running", WantedPhase: "running", CPUs: 1, MemoryBytes: 1024, BootDiskID: "dsk_1",
	})
	base.Name, base.Labels, base.Tags = types.StringUnknown(), types.MapUnknown(types.StringType), types.ListUnknown(types.StringType)
	base.MaxCPUs, base.MaxMemory = types.Int64Value(1), types.Int64Value(1024)
	cfg := base
	cfg.Name, cfg.Labels, cfg.Tags = types.StringNull(), types.MapNull(types.StringType), types.ListNull(types.StringType)
	cfg.MaxCPUs, cfg.MaxMemory = types.Int64Null(), types.Int64Null()
	var diags diag.Diagnostics
	validateResolvedMachineValues(base, cfg, true, &diags)
	if diags.HasError() {
		t.Fatalf("omitted direct server-computed values rejected: %v", diags)
	}

	for _, tt := range []struct {
		name   string
		mutate func(*machineModel, *machineModel)
	}{
		{name: "name", mutate: func(p, c *machineModel) { c.Name = types.StringUnknown() }},
		{name: "labels", mutate: func(p, c *machineModel) { c.Labels = types.MapUnknown(types.StringType) }},
		{name: "tags", mutate: func(p, c *machineModel) { c.Tags = types.ListUnknown(types.StringType) }},
		{name: "max cpus", mutate: func(p, c *machineModel) { p.MaxCPUs, c.MaxCPUs = types.Int64Unknown(), types.Int64Unknown() }},
		{name: "max memory", mutate: func(p, c *machineModel) { p.MaxMemory, c.MaxMemory = types.Int64Unknown(), types.Int64Unknown() }},
	} {
		t.Run("explicit "+tt.name, func(t *testing.T) {
			plan, explicit := base, cfg
			tt.mutate(&plan, &explicit)
			diags := diag.Diagnostics{}
			validateResolvedMachineValues(plan, explicit, true, &diags)
			if !diags.HasError() {
				t.Fatal("explicitly configured unknown was accepted")
			}
		})
	}

	fork := base
	fork.PointID = types.StringValue("pnt_1")
	fork.DiskID = types.StringValue("dsk_copy")
	fork.Kind, fork.CPUs, fork.MemoryBytes = types.StringUnknown(), types.Int64Unknown(), types.Int64Unknown()
	fork.MaxCPUs, fork.MaxMemory = types.Int64Unknown(), types.Int64Unknown()
	forkCfg := cfg
	forkCfg.PointID, forkCfg.DiskID = fork.PointID, fork.DiskID
	forkCfg.Kind, forkCfg.CPUs, forkCfg.MemoryBytes = types.StringNull(), types.Int64Null(), types.Int64Null()
	diags = diag.Diagnostics{}
	validateResolvedMachineValues(fork, forkCfg, true, &diags)
	if diags.HasError() {
		t.Fatalf("omitted fork inheritance rejected: %v", diags)
	}
}

// Boot source: disk_id alone boots; point_id forks and also needs disk_id.
func TestValidateConfigBootSource(t *testing.T) {
	// Neither disk_id nor point_id: rejected.
	resp := validateMachineConfig(t, map[string]tftypes.Value{})
	if !resp.Diagnostics.HasError() {
		t.Fatal("a machine with no boot source was accepted")
	}

	// point_id without disk_id: rejected (fork needs the copied boot disk).
	resp = validateMachineConfig(t, map[string]tftypes.Value{
		"point_id": tftypes.NewValue(tftypes.String, "pnt_1"),
	})
	if !resp.Diagnostics.HasError() {
		t.Fatal("a fork without disk_id was accepted")
	}

	// disk_id alone: accepted.
	resp = validateMachineConfig(t, map[string]tftypes.Value{
		"disk_id": tftypes.NewValue(tftypes.String, "dsk_1"),
	})
	if resp.Diagnostics.HasError() {
		t.Fatalf("a plain disk boot rejected: %v", resp.Diagnostics)
	}

	// point_id + disk_id: accepted.
	resp = validateMachineConfig(t, map[string]tftypes.Value{
		"disk_id":  tftypes.NewValue(tftypes.String, "dsk_1"),
		"point_id": tftypes.NewValue(tftypes.String, "pnt_1"),
	})
	if resp.Diagnostics.HasError() {
		t.Fatalf("a fork with disk_id rejected: %v", resp.Diagnostics)
	}

	// Unknown values are left for apply-time resolution.
	resp = validateMachineConfig(t, map[string]tftypes.Value{
		"disk_id": tftypes.NewValue(tftypes.String, tftypes.UnknownValue),
	})
	if resp.Diagnostics.HasError() {
		t.Fatalf("an unknown disk_id rejected at validate: %v", resp.Diagnostics)
	}
}
