package provider

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

// sshKeyDeleteState is the state a Delete receives: an authorized key whose
// stored ID is authoritative. Variants rewrite the identity fields.
func sshKeyDeleteState(id, gateway, key string) sshKeyModel {
	return sshKeyModel{
		ID:          stringOrNull(id),
		GatewayID:   stringOrNull(gateway),
		PublicKey:   stringOrNull(key),
		Fingerprint: types.StringValue("SHA256:abc"),
		Users:       types.ListValueMust(types.StringType, []attr.Value{}),
		Name:        types.StringValue("deploy"),
	}
}

func stringOrNull(v string) types.String {
	if v == "" {
		return types.StringNull()
	}
	return types.StringValue(v)
}

// A Delete revokes from state alone: the stored ID is authoritative and the
// lookup RPC that used to precede the revoke is gone. A key already revoked
// out of band (gone) is a successful delete.
func TestSSHKeyDeleteRevokesFromStateWithoutLookup(t *testing.T) {
	stub := &secretEdgeSSHClient{held: []*client.SSHKey{{ID: "shk_1", Gateway: "gtw_a", Key: "ssh-ed25519 AAAA deploy"}}}
	r := &sshKeyResource{baseResource: baseResource{client: stub}}
	sch := schemaOf(t, r)
	raw := tfsdk.State{Schema: sch}
	if diags := raw.Set(context.Background(), sshKeyDeleteState("shk_1", "gtw_a", "ssh-ed25519 AAAA deploy")); diags.HasError() {
		t.Fatalf("state: %v", diags)
	}
	resp := &resource.DeleteResponse{State: raw}
	r.Delete(context.Background(), resource.DeleteRequest{State: raw}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("Delete: %v", resp.Diagnostics)
	}
	if strings.Join(stub.calls, ",") != "revoke:gtw_a:shk_1" {
		t.Fatalf("RPCs = %v, want the revoke of the stored ID only", stub.calls)
	}
}

// An import from before the key's stored ID (public_key text carrying shk_…)
// still revokes that id: the ID travels in public_key, not only in id.
func TestSSHKeyDeleteRevokesIDFromPublicKeyText(t *testing.T) {
	stub := &secretEdgeSSHClient{}
	r := &sshKeyResource{baseResource: baseResource{client: stub}}
	sch := schemaOf(t, r)
	raw := tfsdk.State{Schema: sch}
	if diags := raw.Set(context.Background(), sshKeyDeleteState("", "gtw_a", "shk_9")); diags.HasError() {
		t.Fatalf("state: %v", diags)
	}
	resp := &resource.DeleteResponse{State: raw}
	r.Delete(context.Background(), resource.DeleteRequest{State: raw}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("Delete: %v", resp.Diagnostics)
	}
	if strings.Join(stub.calls, ",") != "revoke:gtw_a:shk_9" {
		t.Fatalf("RPCs = %v, want revoke:gtw_a:shk_9 from the key text's shk_ id", stub.calls)
	}
}

// A state that names no key (all identity fields blank) cannot revoke
// anything: the error says the key may still sign in and how to revoke it,
// with no lookup to paper over the gap.
func TestSSHKeyDeleteWithoutIdentityFailsWithoutRPC(t *testing.T) {
	stub := &secretEdgeSSHClient{}
	r := &sshKeyResource{baseResource: baseResource{client: stub}}
	sch := schemaOf(t, r)
	raw := tfsdk.State{Schema: sch}
	if diags := raw.Set(context.Background(), sshKeyDeleteState("", "", "")); diags.HasError() {
		t.Fatalf("state: %v", diags)
	}
	resp := &resource.DeleteResponse{State: raw}
	r.Delete(context.Background(), resource.DeleteRequest{State: raw}, resp)
	if !resp.Diagnostics.HasError() {
		t.Fatal("Delete without identity succeeded, want an error naming the manual revoke")
	}
	if !strings.Contains(resp.Diagnostics.Errors()[0].Detail(), "may still sign in") {
		t.Fatalf("detail = %q, want the may-still-sign-in guidance", resp.Diagnostics.Errors()[0].Detail())
	}
	if len(stub.calls) != 0 {
		t.Fatalf("RPCs = %v, want none", stub.calls)
	}
}

// A revoke that answers not-found is a deleted resource, not an error.
func TestSSHKeyDeleteToleratesGone(t *testing.T) {
	stub := &secretEdgeSSHClient{revokeErr: client.ErrNotFound}
	r := &sshKeyResource{baseResource: baseResource{client: stub}}
	sch := schemaOf(t, r)
	raw := tfsdk.State{Schema: sch}
	if diags := raw.Set(context.Background(), sshKeyDeleteState("shk_1", "gtw_a", "ssh-ed25519 AAAA deploy")); diags.HasError() {
		t.Fatalf("state: %v", diags)
	}
	resp := &resource.DeleteResponse{State: raw}
	r.Delete(context.Background(), resource.DeleteRequest{State: raw}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("Delete of a revoked key errored: %v", resp.Diagnostics)
	}
}

// ImportState runs noPrivateKey: private key material in the import ID is
// refused before any read sends it to the cluster.
func TestSSHKeyImportRunsNoPrivateKey(t *testing.T) {
	stub := &secretEdgeSSHClient{}
	r := &sshKeyResource{baseResource: baseResource{client: stub}}
	sch := schemaOf(t, r)
	resp := &resource.ImportStateResponse{State: tfsdk.State{
		Schema: sch,
		Raw:    tftypes.NewValue(sch.Type().TerraformType(context.Background()), nil),
	}}
	r.ImportState(context.Background(), resource.ImportStateRequest{
		ID: "gtw_a|-----BEGIN OPENSSH PRIVATE KEY-----\nabc\n-----END OPENSSH PRIVATE KEY-----",
	}, resp)
	if !resp.Diagnostics.HasError() {
		t.Fatal("ImportState of private key material succeeded, want a refusal")
	}
	if len(stub.calls) != 0 {
		t.Fatalf("RPCs = %v, want none", stub.calls)
	}
	// The refusal names the file mix-up, never the key text.
	for _, e := range resp.Diagnostics.Errors() {
		if strings.Contains(e.Detail(), "BEGIN OPENSSH") {
			t.Fatalf("error echoed the key text: %q", e.Detail())
		}
	}
}

// A public key still imports unchanged.
func TestSSHKeyImportAcceptsPublicKey(t *testing.T) {
	r := &sshKeyResource{}
	sch := schemaOf(t, r)
	resp := &resource.ImportStateResponse{State: tfsdk.State{
		Schema: sch,
		Raw:    tftypes.NewValue(sch.Type().TerraformType(context.Background()), nil),
	}}
	r.ImportState(context.Background(), resource.ImportStateRequest{
		ID: "gtw_a|ssh-ed25519 AAAA deploy@host",
	}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("ImportState: %v", resp.Diagnostics)
	}
	var got sshKeyModel
	if diags := resp.State.Get(context.Background(), &got); diags.HasError() {
		t.Fatalf("state: %v", diags)
	}
	if got.PublicKey.ValueString() != "ssh-ed25519 AAAA deploy@host" || got.GatewayID.ValueString() != "gtw_a" {
		t.Fatalf("import = %s at %s, want the key at gtw_a", got.PublicKey.ValueString(), got.GatewayID.ValueString())
	}
}

// TestSecretFileValidators covers the plan-time guards: absolute paths,
// non-empty path and secret, STORE/SECRET shape, sane user, no duplicate
// paths.
func TestSecretFileValidators(t *testing.T) {
	str := types.StringValue
	resp := &validator.StringResponse{}
	absolutePath{}.ValidateString(context.Background(), validator.StringRequest{ConfigValue: str("run/secrets/k")}, resp)
	if !resp.Diagnostics.HasError() {
		t.Error("relative path accepted")
	}
	resp = &validator.StringResponse{}
	absolutePath{}.ValidateString(context.Background(), validator.StringRequest{ConfigValue: str("/run/secrets/k")}, resp)
	if resp.Diagnostics.HasError() {
		t.Errorf("absolute path rejected: %v", resp.Diagnostics)
	}
	resp = &validator.StringResponse{}
	secretRefFormat{}.ValidateString(context.Background(), validator.StringRequest{ConfigValue: str("sto_1/K")}, resp)
	if resp.Diagnostics.HasError() {
		t.Errorf("STORE/SECRET rejected: %v", resp.Diagnostics)
	}
	resp = &validator.StringResponse{}
	secretRefFormat{}.ValidateString(context.Background(), validator.StringRequest{ConfigValue: str("sto_1")}, resp)
	if !resp.Diagnostics.HasError() {
		t.Error("secret without /SECRET accepted")
	}
	resp = &validator.StringResponse{}
	secretFileUser{}.ValidateString(context.Background(), validator.StringRequest{ConfigValue: str(" app")}, resp)
	if !resp.Diagnostics.HasError() {
		t.Error("user with a leading space accepted")
	}
	resp = &validator.StringResponse{}
	secretFileUser{}.ValidateString(context.Background(), validator.StringRequest{ConfigValue: str("")}, resp)
	if resp.Diagnostics.HasError() {
		t.Errorf("empty user rejected: %v", resp.Diagnostics)
	}
	// Duplicate paths fail; distinct ones pass; unknown paths are apply's.
	listOf := func(paths ...types.String) types.List {
		fileType := secretFileObjectType().(types.ObjectType).AttrTypes
		values := make([]attr.Value, 0, len(paths))
		for _, p := range paths {
			values = append(values, types.ObjectValueMust(fileType, map[string]attr.Value{
				"path": p, "secret": str("sto_1/K"), "mode": types.StringNull(), "user": types.StringNull(),
			}))
		}
		return types.ListValueMust(secretFileObjectType(), values)
	}
	respList := &validator.ListResponse{}
	secretFilesList{}.ValidateList(context.Background(), validator.ListRequest{
		ConfigValue: listOf(str("/a"), str("/a")),
	}, respList)
	if !respList.Diagnostics.HasError() {
		t.Error("duplicate secret file paths accepted")
	}
	respList = &validator.ListResponse{}
	secretFilesList{}.ValidateList(context.Background(), validator.ListRequest{
		ConfigValue: listOf(str("/a"), str("/b")),
	}, respList)
	if respList.Diagnostics.HasError() {
		t.Errorf("distinct paths rejected: %v", respList.Diagnostics)
	}
	respList = &validator.ListResponse{}
	secretFilesList{}.ValidateList(context.Background(), validator.ListRequest{
		ConfigValue: listOf(types.StringUnknown(), str("/a")),
	}, respList)
	if respList.Diagnostics.HasError() {
		t.Errorf("unknown path rejected at validate: %v", respList.Diagnostics)
	}
}

// An omitted mode sends the provider's 0400 default to the cluster, not the
// cluster's 0644: the mounted file holds a secret.
func TestSecretFilesOmittedModeSends0400(t *testing.T) {
	env := machineEnvironmentFromPlan(context.Background(), machineModel{
		DiskID: types.StringValue("dsk_1"),
		SecretFiles: types.ListValueMust(secretFileObjectType(), []attr.Value{
			types.ObjectValueMust(secretFileObjectType().(types.ObjectType).AttrTypes, map[string]attr.Value{
				"path": types.StringValue("/run/secrets/k"), "secret": types.StringValue("sto_1/K"),
				"mode": types.StringNull(), "user": types.StringNull(),
			}),
		}),
	}, &diag.Diagnostics{})
	if len(env.Files) != 1 || env.Files[0].Mode != "0400" {
		t.Fatalf("files = %#v, want one file with the 0400 default mode", env.Files)
	}
	// An explicit mode is sent as written.
	env = machineEnvironmentFromPlan(context.Background(), machineModel{
		DiskID: types.StringValue("dsk_1"),
		SecretFiles: types.ListValueMust(secretFileObjectType(), []attr.Value{
			types.ObjectValueMust(secretFileObjectType().(types.ObjectType).AttrTypes, map[string]attr.Value{
				"path": types.StringValue("/run/secrets/k"), "secret": types.StringValue("sto_1/K"),
				"mode": types.StringValue("0644"), "user": types.StringNull(),
			}),
		}),
	}, &diag.Diagnostics{})
	if len(env.Files) != 1 || env.Files[0].Mode != "0644" {
		t.Fatalf("files = %#v, want the explicit 0644 sent as written", env.Files)
	}
}

// modifyPlanReplacement builds a full machine plan/state/config triple around
// the attribute values given, the way a real plan of an existing machine
// arrives: every attribute known, prior state equal to the plan except where
// the test changes it.
func modifyPlanReplacement(t *testing.T, ctx context.Context,
	mutatePlan func(*machineModel), mutateState func(*machineModel), mutateConfig func(*machineModel),
) (*resource.ModifyPlanResponse, machineModel) {
	t.Helper()
	sch := schemaOf(t, &machineResource{})
	base := func() machineModel {
		return machineModel{
			ID:          types.StringValue("mch_1"),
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
			Running:     types.BoolValue(true),
			Phase:       types.StringValue("running"),
			On:          types.StringValue("on"),
			IPAddress:   types.StringValue("10.0.0.1"),
			EgressAll:   types.BoolValue(true),
			EgressRules: types.ListNull(egressRuleObjectType()),
			describedModel: describedModel{
				Name:   types.StringValue("m"),
				Labels: types.MapNull(types.StringType),
				Tags:   types.ListNull(types.StringType),
			},
		}
	}
	cfg, plan, state := base(), base(), base()
	if mutateConfig != nil {
		mutateConfig(&cfg)
	}
	if mutatePlan != nil {
		mutatePlan(&plan)
	}
	if mutateState != nil {
		mutateState(&state)
	}
	encode := func(name string, m machineModel) tftypes.Value {
		t.Helper()
		objType := sch.Type().TerraformType(ctx).(tftypes.Object)
		values := map[string]tftypes.Value{}
		str := func(v types.String) tftypes.Value {
			out, err := v.ToTerraformValue(ctx)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			return out
		}
		num := func(v types.Int64) tftypes.Value {
			out, err := v.ToTerraformValue(ctx)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			return out
		}
		boolean := func(v types.Bool) tftypes.Value {
			out, err := v.ToTerraformValue(ctx)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			return out
		}
		coll := func(v interface {
			ToTerraformValue(context.Context) (tftypes.Value, error)
		}) tftypes.Value {
			out, err := v.ToTerraformValue(ctx)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			return out
		}
		values["id"] = str(m.ID)
		values["disk_id"] = str(m.DiskID)
		values["point_id"] = str(m.PointID)
		values["kind"] = str(m.Kind)
		values["cpus"] = num(m.CPUs)
		values["memory_bytes"] = num(m.MemoryBytes)
		values["max_cpus"] = num(m.MaxCPUs)
		values["max_memory_bytes"] = num(m.MaxMemory)
		values["command"] = coll(m.Command)
		values["args"] = coll(m.Args)
		values["env"] = coll(m.Env)
		values["env_secret"] = coll(m.EnvSecret)
		values["env_from"] = coll(m.EnvFrom)
		values["secret_files"] = coll(m.SecretFiles)
		values["network_id"] = str(m.NetworkID)
		values["running"] = boolean(m.Running)
		values["phase"] = str(m.Phase)
		values["on"] = str(m.On)
		values["ip_address"] = str(m.IPAddress)
		values["egress_all"] = boolean(m.EgressAll)
		values["egress_rules"] = coll(m.EgressRules)
		values["name"] = str(m.Name)
		values["labels"] = coll(m.Labels)
		values["tags"] = coll(m.Tags)
		return tftypes.NewValue(objType, values)
	}
	cfgRaw := encode("config", cfg)
	planRaw := encode("plan", plan)
	stateRaw := encode("state", state)
	req := resource.ModifyPlanRequest{
		Config: tfsdk.Config{Schema: sch, Raw: cfgRaw},
		Plan:   tfsdk.Plan{Schema: sch, Raw: planRaw},
		State:  tfsdk.State{Schema: sch, Raw: stateRaw},
	}
	resp := &resource.ModifyPlanResponse{Plan: tfsdk.Plan{Schema: sch, Raw: planRaw}}
	(&machineResource{baseResource: baseResource{client: &machineUpdateClient{}}}).ModifyPlan(ctx, req, resp)
	return resp, plan
}

// A replacement whose create-side settings cannot work fails at plan, while
// the replaced machine is still intact: no RPC has been sent and the error
// names the create-only problem.
func TestModifyPlanReplacementFailsBeforeDestroy(t *testing.T) {
	ctx := context.Background()
	t.Run("EFI create with environment", func(t *testing.T) {
		resp, _ := modifyPlanReplacement(t, ctx,
			func(p *machineModel) {
				p.Kind = types.StringValue("efi")
				p.Env = types.MapValueMust(types.StringType, map[string]attr.Value{"A": types.StringValue("b")})
			},
			nil, nil)
		if !resp.Diagnostics.HasError() {
			t.Fatal("replacement to an EFI create with env planned cleanly, want a create-side refusal")
		}
		if !strings.Contains(resp.Diagnostics.Errors()[0].Summary(), "Unsupported on") {
			t.Fatalf("summary = %q, want the EFI-create refusal", resp.Diagnostics.Errors()[0].Summary())
		}
	})
	t.Run("fork ceilings", func(t *testing.T) {
		resp, _ := modifyPlanReplacement(t, ctx,
			func(p *machineModel) {
				p.PointID, p.DiskID = types.StringValue("pnt_00000000000000000001"), types.StringValue("dsk_1")
				p.MaxCPUs = types.Int64Value(4)
			},
			nil, nil)
		if !resp.Diagnostics.HasError() {
			t.Fatal("replacement fork with ceilings planned cleanly, want a create-side refusal")
		}
		if !strings.Contains(resp.Diagnostics.Errors()[0].Summary(), "Unsupported fork ceiling") {
			t.Fatalf("summary = %q, want the fork-ceiling refusal", resp.Diagnostics.Errors()[0].Summary())
		}
	})
	t.Run("fork size mismatch", func(t *testing.T) {
		// machineUpdateClient.GetPoint answers cpus=2; an explicit cpus=1
		// cannot create the replacement. A point_id added over an absent one
		// is an in-place adoption, so the plan also changes disk_id — a real
		// replacement — for the create-side check to gate. The ceilings come
		// off the plan (a fork cannot carry any) and the memory stays at the
		// base value so the explicit 1 GiB matches nothing inherited either —
		// the cpus mismatch is the one under test.
		resp, _ := modifyPlanReplacement(t, ctx,
			func(p *machineModel) {
				p.PointID, p.DiskID = types.StringValue("pnt_00000000000000000001"), types.StringValue("dsk_2")
				p.CPUs, p.MemoryBytes = types.Int64Value(1), types.Int64Null()
				p.MaxCPUs, p.MaxMemory = types.Int64Null(), types.Int64Null()
			},
			nil,
			func(c *machineModel) { c.CPUs = types.Int64Value(1) })
		if !resp.Diagnostics.HasError() {
			t.Fatal("replacement fork with a mismatched explicit size planned cleanly")
		}
		if !strings.Contains(resp.Diagnostics.Errors()[0].Summary(), "Fork size mismatch") {
			t.Fatalf("summary = %q, want the fork-size refusal", resp.Diagnostics.Errors()[0].Summary())
		}
	})
}

// An in-place update of the same machine still plans cleanly: the create-side
// validations run only when the plan actually replaces.
func TestModifyPlanInPlaceUpdateStaysClean(t *testing.T) {
	ctx := context.Background()
	resp, _ := modifyPlanReplacement(t, ctx,
		func(p *machineModel) { p.CPUs = types.Int64Value(2); p.MemoryBytes = types.Int64Value(2 << 30) },
		nil, nil)
	if resp.Diagnostics.HasError() {
		t.Fatalf("in-place resize errored: %v", resp.Diagnostics)
	}
}

// machinePlansReplacement agrees with the replace-time plan modifiers on the
// ordinary replacement triggers and on the convergences that must not count
// as one.
func TestMachinePlansReplacementTriggers(t *testing.T) {
	ctx := context.Background()
	base := func() machineModel {
		_, m := modifyPlanReplacement(t, ctx, nil, nil, nil)
		return m
	}
	replaces := func(name string, mutate func(*machineModel, *machineModel)) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			plan, state := base(), base()
			mutate(&plan, &state)
			cfg := plan
			if machinePlansReplacement(cfg, plan, state) != true {
				t.Fatalf("machinePlansReplacement = false, want true")
			}
		})
	}
	stays := func(name string, mutate func(*machineModel, *machineModel)) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			plan, state := base(), base()
			mutate(&plan, &state)
			cfg := plan
			if machinePlansReplacement(cfg, plan, state) != false {
				t.Fatalf("machinePlansReplacement = true, want false")
			}
		})
	}
	replaces("disk_id change", func(p, s *machineModel) { p.DiskID = types.StringValue("dsk_2") })
	replaces("max ceiling change", func(p, s *machineModel) { p.MaxCPUs = types.Int64Value(8) })
	replaces("kind change", func(p, s *machineModel) { p.Kind = types.StringValue("efi") })
	replaces("network_id change", func(p, s *machineModel) { p.NetworkID = types.StringValue("net_1") })
	replaces("network_id cleared to empty with a network in state", func(p, s *machineModel) {
		s.NetworkID = types.StringValue("net_1")
		p.NetworkID = types.StringValue("")
	})
	stays("network_id empty in config with no network in state", func(p, s *machineModel) {
		s.NetworkID = types.StringNull()
		p.NetworkID = types.StringValue("")
	})
	replaces("command change", func(p, s *machineModel) {
		p.Command = types.ListValueMust(types.StringType, []attr.Value{types.StringValue("/bin/sh")})
	})
	replaces("env change", func(p, s *machineModel) {
		p.Env = types.MapValueMust(types.StringType, map[string]attr.Value{"A": types.StringValue("b")})
	})
	replaces("env_secret change", func(p, s *machineModel) {
		p.EnvSecret = types.MapValueMust(types.StringType, map[string]attr.Value{"A": types.StringValue("sto_1/A")})
	})
	replaces("env_from change", func(p, s *machineModel) {
		p.EnvFrom = types.ListValueMust(types.StringType, []attr.Value{types.StringValue("sto_1")})
	})
	replaces("secret_files change", func(p, s *machineModel) {
		p.SecretFiles = types.ListValueMust(secretFileObjectType(), []attr.Value{
			types.ObjectValueMust(secretFileObjectType().(types.ObjectType).AttrTypes, map[string]attr.Value{
				"path": types.StringValue("/a"), "secret": types.StringValue("sto_1/A"),
				"mode": types.StringNull(), "user": types.StringNull(),
			}),
		})
	})
	replaces("unknown env_from plans replacement", func(p, s *machineModel) {
		p.EnvFrom = types.ListUnknown(types.StringType)
	})
	stays("identical", func(p, s *machineModel) {})
	stays("in-place resize", func(p, s *machineModel) { p.CPUs = types.Int64Value(2) })
	stays("empty user converges", func(p, s *machineModel) {
		s.SecretFiles = types.ListValueMust(secretFileObjectType(), []attr.Value{
			types.ObjectValueMust(secretFileObjectType().(types.ObjectType).AttrTypes, map[string]attr.Value{
				"path": types.StringValue("/a"), "secret": types.StringValue("sto_1/A"),
				"mode": types.StringNull(), "user": types.StringValue(""),
			}),
		})
		p.SecretFiles = types.ListValueMust(secretFileObjectType(), []attr.Value{
			types.ObjectValueMust(secretFileObjectType().(types.ObjectType).AttrTypes, map[string]attr.Value{
				"path": types.StringValue("/a"), "secret": types.StringValue("sto_1/A"),
				"mode": types.StringNull(), "user": types.StringNull(),
			}),
		})
	})
	stays("omitted mode converges with the sent default", func(p, s *machineModel) {
		s.SecretFiles = types.ListValueMust(secretFileObjectType(), []attr.Value{
			types.ObjectValueMust(secretFileObjectType().(types.ObjectType).AttrTypes, map[string]attr.Value{
				"path": types.StringValue("/a"), "secret": types.StringValue("sto_1/A"),
				"mode": types.StringValue("0400"), "user": types.StringNull(),
			}),
		})
		p.SecretFiles = types.ListValueMust(secretFileObjectType(), []attr.Value{
			types.ObjectValueMust(secretFileObjectType().(types.ObjectType).AttrTypes, map[string]attr.Value{
				"path": types.StringValue("/a"), "secret": types.StringValue("sto_1/A"),
				"mode": types.StringNull(), "user": types.StringNull(),
			}),
		})
	})
	stays("explicitly empty env_from stays", func(p, s *machineModel) {
		p.EnvFrom = types.ListValueMust(types.StringType, []attr.Value{})
	})
}

// A delete whose state names no ID must refuse before any RPC: a removal
// keyed by the empty id is answered not-found, which gone() turns into a
// successful delete that drops the state and silently orphans the real
// object (a point, disk, host, port, secret store or registry credential —
// every trackedDelete caller).
func TestTrackedDeleteBlankIDRefusesWithoutRPC(t *testing.T) {
	stub := &orphanTrackingClient{}
	diags := &diag.Diagnostics{}
	trackedDelete(context.Background(), "  ", stub.RemovePoint, "Delete point failed", diags)
	if !diags.HasError() {
		t.Fatal("blank-ID delete reported no error, want a refusal naming the orphan")
	}
	if !strings.Contains(diags.Errors()[0].Detail(), "may still exist") {
		t.Fatalf("detail = %q, want the may-still-exist guidance", diags.Errors()[0].Detail())
	}
	if len(stub.calls) != 0 {
		t.Fatalf("RPCs = %v, want none", stub.calls)
	}
}

type orphanTrackingClient struct {
	client.Client
	calls []string
}

func (c *orphanTrackingClient) RemovePoint(_ context.Context, id string) error {
	c.calls = append(c.calls, "remove:"+id)
	return nil
}
