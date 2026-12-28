package provider

import (
	"context"
	"errors"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

type forkReadClient struct {
	client.Client
	machine    *client.Machine
	disk       *client.Disk
	point      *client.Point
	pointErr   error
	pointCalls []string
}

func (c *forkReadClient) GetMachine(context.Context, string) (*client.Machine, error) {
	return c.machine, nil
}

func (c *forkReadClient) GetDisk(context.Context, string) (*client.Disk, error) {
	return c.disk, nil
}

func (c *forkReadClient) GetPoint(_ context.Context, id string) (*client.Point, error) {
	c.pointCalls = append(c.pointCalls, id)
	return c.point, c.pointErr
}

func forkReadFixture() (*client.Machine, *client.Point) {
	machineInside := capturedInside()
	pointInside := capturedInside()
	machine := &client.Machine{
		ID: "mch_0123456789abcdef0123", Name: "fork", Kind: "oci",
		Phase: "stopped", WantedPhase: "stopped", CPUs: 2, MemoryBytes: 2048,
		BootDiskID: "dsk_copy", FromPoint: "pnt_00000000000000000001", Inside: machineInside,
	}
	point := &client.Point{
		ID: "pnt_00000000000000000001", Kind: "oci", CPUs: 2, MemoryBytes: 2048, Inside: pointInside,
	}
	return machine, point
}

func forkReadStub(machine *client.Machine, point *client.Point) *forkReadClient {
	return &forkReadClient{
		machine: machine,
		disk:    &client.Disk{ID: machine.BootDiskID, ImageSays: &client.ImageSays{}},
		point:   point,
	}
}

func nullForkInside(model *machineModel) {
	model.Command = types.ListNull(types.StringType)
	model.Args = types.ListNull(types.StringType)
	model.Env = types.MapNull(types.StringType)
	model.EnvSecret = types.MapNull(types.StringType)
	model.EnvFrom = types.ListNull(types.StringType)
	model.SecretFiles = types.ListNull(secretFileObjectType())
}

func requireNullForkInside(t *testing.T, model machineModel) {
	t.Helper()
	for name, value := range map[string]interface{ IsNull() bool }{
		"command": model.Command, "args": model.Args,
		"env": model.Env, "env_secret": model.EnvSecret,
		"env_from": model.EnvFrom, "secret_files": model.SecretFiles,
	} {
		if !value.IsNull() {
			t.Errorf("%s = %v, want null for omitted inherited configuration", name, value)
		}
	}
}

func readMachineModel(t *testing.T, c client.Client, prior machineModel) (machineModel, diag.Diagnostics) {
	t.Helper()
	ctx := context.Background()
	r := &machineResource{}
	sch := schemaOf(t, r)
	configure(t, r, c)
	state := tfsdk.State{Schema: sch}
	if diags := state.Set(ctx, prior); diags.HasError() {
		t.Fatalf("prior state: %v", diags)
	}
	resp := &resource.ReadResponse{State: state}
	r.Read(ctx, resource.ReadRequest{State: state}, resp)
	var got machineModel
	if diags := resp.State.Get(ctx, &got); diags.HasError() {
		t.Fatalf("read state: %v", diags)
	}
	return got, resp.Diagnostics
}

func TestMachineReadForkSuppressesOnlyInheritedInside(t *testing.T) {
	ctx := context.Background()
	machine, point := forkReadFixture()
	stub := forkReadStub(machine, point)
	prior := machineState(ctx, machine, nil, nil)
	nullForkInside(&prior)

	got, diags := readMachineModel(t, stub, prior)
	if diags.HasError() {
		t.Fatalf("Read: %v", diags)
	}
	requireNullForkInside(t, got)
	if len(stub.pointCalls) != 1 || stub.pointCalls[0] != "pnt_00000000000000000001" {
		t.Fatalf("point lookups = %v, want pnt_source", stub.pointCalls)
	}

	// The API clears from after the fork runs. The retained point_id must still
	// select the captured baseline on later refreshes.
	machine.FromPoint = ""
	got, diags = readMachineModel(t, stub, got)
	if diags.HasError() {
		t.Fatalf("second Read: %v", diags)
	}
	requireNullForkInside(t, got)
	if got.PointID.ValueString() != "pnt_00000000000000000001" {
		t.Fatalf("point_id = %q, want retained pnt_source", got.PointID.ValueString())
	}
	if len(stub.pointCalls) != 2 || stub.pointCalls[1] != "pnt_00000000000000000001" {
		t.Fatalf("point lookups = %v, want the retained origin on the second read", stub.pointCalls)
	}
}

func TestMachineReadForkRetainsConfiguredOverrides(t *testing.T) {
	ctx := context.Background()
	machine, point := forkReadFixture()
	machine.Inside = &client.Inside{
		Command: []string{"/configured"},
		Args:    []string{"--configured"},
		Env: map[string]client.EnvValue{
			"CAPTURED":        {Value: "configured"},
			"CAPTURED_SECRET": {Secret: &client.SecretRef{Store: "sto_1", Name: "OVERRIDE"}},
		},
		EnvFrom: []string{"sto_configured"},
		Files: []client.SecretFile{{
			Path: "/configured", Secret: client.SecretRef{Store: "sto_1", Name: "OVERRIDE"},
			Mode: "0400", User: "app",
		}},
	}
	stub := forkReadStub(machine, point)

	// Build prior state from a separate machine with stale inside values so a
	// no-op Read cannot satisfy the configured-value assertions below.
	priorMachine := *machine
	priorMachine.Inside = &client.Inside{
		Command: []string{"/stale"},
		Args:    []string{"--stale"},
		Env: map[string]client.EnvValue{
			"STALE":        {Value: "prior"},
			"STALE_SECRET": {Secret: &client.SecretRef{Store: "sto_old", Name: "STALE"}},
		},
		EnvFrom: []string{"sto_stale"},
		Files: []client.SecretFile{{
			Path: "/stale", Secret: client.SecretRef{Store: "sto_old", Name: "STALE"},
			Mode: "0600", User: "stale",
		}},
	}
	prior := machineState(ctx, &priorMachine, nil, nil)

	got, diags := readMachineModel(t, stub, prior)
	if diags.HasError() {
		t.Fatalf("Read: %v", diags)
	}
	if len(stub.pointCalls) != 1 || stub.pointCalls[0] != "pnt_00000000000000000001" {
		t.Fatalf("point lookups = %v, want pnt_source", stub.pointCalls)
	}
	secretFileType := secretFileObjectType().(types.ObjectType)
	for name, pair := range map[string][2]attr.Value{
		"command": {got.Command, types.ListValueMust(types.StringType, []attr.Value{
			types.StringValue("/configured"),
		})},
		"args": {got.Args, types.ListValueMust(types.StringType, []attr.Value{
			types.StringValue("--configured"),
		})},
		"env": {got.Env, types.MapValueMust(types.StringType, map[string]attr.Value{
			"CAPTURED": types.StringValue("configured"),
		})},
		"env_secret": {got.EnvSecret, types.MapValueMust(types.StringType, map[string]attr.Value{
			"CAPTURED_SECRET": types.StringValue("sto_1/OVERRIDE"),
		})},
		"env_from": {got.EnvFrom, types.ListValueMust(types.StringType, []attr.Value{
			types.StringValue("sto_configured"),
		})},
		"secret_files": {got.SecretFiles, types.ListValueMust(secretFileObjectType(), []attr.Value{
			types.ObjectValueMust(secretFileType.AttrTypes, map[string]attr.Value{
				"path":   types.StringValue("/configured"),
				"secret": types.StringValue("sto_1/OVERRIDE"),
				"mode":   types.StringValue("0400"),
				"user":   types.StringValue("app"),
			}),
		})},
	} {
		if !pair[0].Equal(pair[1]) {
			t.Errorf("%s = %v, want configured override %v", name, pair[0], pair[1])
		}
	}
}

func TestMachineReadForkShowsPartialInsideDrift(t *testing.T) {
	ctx := context.Background()
	machine, point := forkReadFixture()
	machine.Inside.Command[0] = "/drift"
	delete(machine.Inside.Env, "CAPTURED")
	machine.Inside.EnvFrom[0] = "sto_drift"
	machine.Inside.Files[0].Path = "/drift"
	stub := forkReadStub(machine, point)
	prior := machineState(ctx, machine, nil, nil)
	nullForkInside(&prior)

	got, diags := readMachineModel(t, stub, prior)
	if diags.HasError() {
		t.Fatalf("Read: %v", diags)
	}
	if want := types.ListValueMust(types.StringType, []attr.Value{types.StringValue("/drift")}); !got.Command.Equal(want) {
		t.Errorf("command = %v, want changed value %v", got.Command, want)
	}
	if !got.Args.IsNull() {
		t.Errorf("args = %v, want unchanged inherited args omitted", got.Args)
	}
	if _, ok := got.Env.Elements()["CAPTURED"]; ok {
		t.Errorf("env unexpectedly retains removed CAPTURED: %v", got.Env)
	}
	if got.EnvSecret.Elements()["CAPTURED_SECRET"].(types.String).ValueString() != "sto_1/CAPTURED" {
		t.Errorf("env_secret = %v, want the remaining partial environment visible", got.EnvSecret)
	}
	if want := types.ListValueMust(types.StringType, []attr.Value{types.StringValue("sto_drift")}); !got.EnvFrom.Equal(want) {
		t.Errorf("env_from = %v, want %v", got.EnvFrom, want)
	}
	if got.SecretFiles.IsNull() || got.SecretFiles.Elements()[0].(types.Object).Attributes()["path"].(types.String).ValueString() != "/drift" {
		t.Errorf("secret_files = %v, want changed file visible", got.SecretFiles)
	}
}

func TestMachineReadForkPointFailureRetainsPriorInside(t *testing.T) {
	ctx := context.Background()
	machine, point := forkReadFixture()
	stub := forkReadStub(machine, point)
	stub.pointErr = errors.New("injected point lookup failure")
	prior := machineState(ctx, machine, nil, nil)
	nullForkInside(&prior)
	prior.Command = types.ListValueMust(types.StringType, []attr.Value{types.StringValue("/configured")})
	prior.Env = types.MapValueMust(types.StringType, map[string]attr.Value{"TOKEN": types.StringValue("desired")})

	got, diags := readMachineModel(t, stub, prior)
	if diags.HasError() {
		t.Fatalf("Read returned an error, want warning and prior state: %v", diags)
	}
	if len(diags.Warnings()) != 1 || diags.Warnings()[0].Summary() != "Read fork point failed" {
		t.Fatalf("diagnostics = %v, want Read fork point failed warning", diags)
	}
	if !got.Command.Equal(prior.Command) || !got.Env.Equal(prior.Env) {
		t.Fatalf("inside state = %v/%v, want prior %v/%v", got.Command, got.Env, prior.Command, prior.Env)
	}
}

func TestMachineImportReadRecoversForkPointBaseline(t *testing.T) {
	ctx := context.Background()
	machine, point := forkReadFixture()
	stub := forkReadStub(machine, point)
	r := &machineResource{}
	sch := schemaOf(t, r)
	configure(t, r, stub)
	imported := runImport(t, r, sch, machine.ID)
	resp := &resource.ReadResponse{State: imported}
	r.Read(ctx, resource.ReadRequest{State: imported}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("Read after import: %v", resp.Diagnostics)
	}
	var got machineModel
	if diags := resp.State.Get(ctx, &got); diags.HasError() {
		t.Fatalf("imported read state: %v", diags)
	}
	if got.PointID.ValueString() != "pnt_00000000000000000001" || got.DiskID.ValueString() != "dsk_copy" {
		t.Fatalf("imported fork identity = %q/%q, want pnt_source/dsk_copy", got.PointID.ValueString(), got.DiskID.ValueString())
	}
	requireNullForkInside(t, got)
	if len(stub.pointCalls) != 1 || stub.pointCalls[0] != "pnt_00000000000000000001" {
		t.Fatalf("point lookups = %v, want the origin recovered from machine.from", stub.pointCalls)
	}
}

// The cluster sets machine.from to "<machine-id>.<snapshot>" while a machine
// is hibernated — provenance of its memory snapshot, not a fork origin. That
// value must never enter point_id: a plan that treats it as the origin would
// replace the machine, and a replacement is not what hibernation means.
func TestMachineReadIgnoresHibernationProvenanceAsOrigin(t *testing.T) {
	ctx := context.Background()
	machine, point := forkReadFixture()
	machine.FromPoint = machine.ID + ".18f5525cd26d4c90"
	stub := forkReadStub(machine, point)
	prior := machineState(ctx, machine, nil, nil)
	prior.PointID = types.StringNull()
	nullForkInside(&prior)

	got, diags := readMachineModel(t, stub, prior)
	if diags.HasError() {
		t.Fatalf("Read: %v", diags)
	}
	if !got.PointID.IsNull() {
		t.Fatalf("point_id = %q, want null: a snapshot id is not a fork origin", got.PointID.ValueString())
	}
	if len(stub.pointCalls) != 0 {
		t.Fatalf("point lookups = %v, want none for a snapshot id", stub.pointCalls)
	}
	_ = point
}
