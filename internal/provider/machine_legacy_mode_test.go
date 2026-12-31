package provider

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

// The legacy-0644 convergence: a machine whose secret file was mounted by an
// older provider reports the old cluster default 0644 where the plan omits
// the mode. That pairing plans no replacement (the mode leg), and an update
// on the stopped machine re-sends the environment so the file converges to
// the provider's 0400 default — the promise the mode leg's comment makes.

func legacyModeMachine() *client.Machine {
	return &client.Machine{
		ID: "mch_0123456789abcdef0123", Name: "legacy", Kind: "oci",
		Phase: "stopped", WantedPhase: "stopped", CPUs: 2, MemoryBytes: 2048,
		BootDiskID: "dsk_boot", NetworkID: "net_1",
		Inside: &client.Inside{
			Env:   map[string]client.EnvValue{},
			Files: []client.SecretFile{{Path: "/run/secrets/db", Secret: client.SecretRef{Store: "sto_1", Name: "DB"}, Mode: "0644"}},
		},
	}
}

func filesList(t *testing.T, mode string, user types.String) types.List {
	t.Helper()
	files, diags := types.ListValueFrom(context.Background(), secretFileObjectType(), []secretFileModel{{
		Path:   types.StringValue("/run/secrets/db"),
		Secret: types.StringValue("sto_1/DB"),
		Mode:   optionalString(mode),
		User:   user,
	}})
	if diags.HasError() {
		t.Fatalf("files list: %v", diags)
	}
	return files
}

// legacyModePair returns the prior state and the plan of the legacy shape:
// the state's file reports the old default 0644 (what the older provider's
// apply recorded), the plan omits the mode (the configuration's shape since
// the 0400 default).
func legacyModePair(t *testing.T) (machineModel, machineModel) {
	t.Helper()
	prior := machineState(context.Background(), legacyModeMachine(), nil, nil)
	nullForkInside(&prior)
	prior.SecretFiles = filesList(t, "0644", types.StringNull())
	plan := prior
	plan.Name = types.StringValue("renamed") // an unrelated in-place change
	plan.SecretFiles = filesList(t, "", types.StringNull())
	return prior, plan
}

// An update on the stopped machine re-sends the environment: the mounted file
// converges to the omitted mode's 0400 default without a replacement.
func TestMachineUpdateResendsLegacy0644Environment(t *testing.T) {
	stub := &machineUpdateClient{
		updated: legacyModeMachine(),
	}
	prior, plan := legacyModePair(t)

	_, resp := runPartialUpdate(t, &machineResource{}, stub, prior, plan)
	if resp.Diagnostics.HasError() {
		t.Fatalf("update failed: %v", diagString(resp.Diagnostics))
	}
	if len(stub.calls) == 0 || stub.calls[len(stub.calls)-1] != "environment" {
		t.Fatalf("calls = %v, want the environment re-sent on the stopped machine", stub.calls)
	}
	env := stub.envs[len(stub.envs)-1]
	if len(env.Files) != 1 || env.Files[0].Mode != secretFileDefaultMode {
		t.Fatalf("re-sent files = %#v, want the file at mode %s", env.Files, secretFileDefaultMode)
	}
}

// A machine that is not settled at stopped sends nothing: the environment RPC
// refuses a running machine, and the next update that finds it stopped
// converges the file.
func TestMachineUpdateSkipsLegacy0644ResendUnlessStopped(t *testing.T) {
	up := legacyModeMachine()
	up.Phase, up.WantedPhase = "running", "running"
	stub := &machineUpdateClient{updated: up}
	prior, plan := legacyModePair(t)

	_, resp := runPartialUpdate(t, &machineResource{}, stub, prior, plan)
	if resp.Diagnostics.HasError() {
		t.Fatalf("update failed: %v", diagString(resp.Diagnostics))
	}
	for _, call := range stub.calls {
		if call == "environment" {
			t.Fatalf("calls = %v, want no environment RPC on a running machine", stub.calls)
		}
	}
}

// A genuinely configured 0644 on both sides is a real value, not the legacy
// shape: no re-send fires for it (the machine holds what was asked).
func TestMachineUpdateDoesNotResendConfigured0644(t *testing.T) {
	stub := &machineUpdateClient{updated: legacyModeMachine()}
	prior := machineState(context.Background(), legacyModeMachine(), nil, nil)
	nullForkInside(&prior)
	prior.SecretFiles = filesList(t, "0644", types.StringNull())
	plan := prior
	plan.Name = types.StringValue("renamed")

	_, resp := runPartialUpdate(t, &machineResource{}, stub, prior, plan)
	if resp.Diagnostics.HasError() {
		t.Fatalf("update failed: %v", diagString(resp.Diagnostics))
	}
	for _, call := range stub.calls {
		if call == "environment" {
			t.Fatalf("calls = %v, want no environment re-send for a configured 0644", stub.calls)
		}
	}
}
