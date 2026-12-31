package provider

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

// reviewCallClient fails the test if a method under test reaches the client.
// The embedded interface supplies unrelated methods; each override records a
// forbidden mutating call rather than silently returning a zero value.
type reviewCallClient struct {
	client.Client
	t     *testing.T
	calls []string
}

func (c *reviewCallClient) forbid(name string) {
	c.calls = append(c.calls, name)
}

// GetDisk answers a disk the shrink check reads; the count of forbidden
// mutating calls stays separate from reads.
func (c *reviewCallClient) GetDisk(context.Context, string) (*client.Disk, error) {
	return &client.Disk{ID: "dsk_1", SizeBytes: 2, Ready: true}, nil
}

func (c *reviewCallClient) CreateNetwork(context.Context, string, client.Described) (*client.Network, error) {
	c.forbid("CreateNetwork")
	return nil, nil
}
func (c *reviewCallClient) AllocatePort(context.Context, client.PublicPortSpec) (*client.PublicPort, error) {
	c.forbid("AllocatePort")
	return nil, nil
}
func (c *reviewCallClient) AuthorizeSSHKey(context.Context, string, string, []string, client.Described) (*client.SSHKey, error) {
	c.forbid("AuthorizeSSHKey")
	return nil, nil
}
func (c *reviewCallClient) CreateHost(context.Context, client.HostSpec) (*client.Host, error) {
	c.forbid("CreateHost")
	return nil, nil
}
func (c *reviewCallClient) CapturePoint(context.Context, string, client.Described) (*client.Point, error) {
	c.forbid("CapturePoint")
	return nil, nil
}
func (c *reviewCallClient) CreateDisk(context.Context, client.DiskSource, client.Described) (*client.Disk, error) {
	c.forbid("CreateDisk")
	return nil, nil
}
func (c *reviewCallClient) UpdateDisk(context.Context, string, client.Described) (*client.Disk, error) {
	c.forbid("UpdateDisk")
	return nil, nil
}
func (c *reviewCallClient) CreateSecretStore(context.Context, client.Described, map[string][]byte) (*client.SecretStore, error) {
	c.forbid("CreateSecretStore")
	return nil, nil
}
func (c *reviewCallClient) UpdateSecretStore(context.Context, string, client.Described) (*client.SecretStore, error) {
	c.forbid("UpdateSecretStore")
	return nil, nil
}
func (c *reviewCallClient) SetAllSecrets(context.Context, string, map[string][]byte) (*client.SecretStore, error) {
	c.forbid("SetAllSecrets")
	return nil, nil
}
func (c *reviewCallClient) CreateMachine(context.Context, client.MachineSpec, bool) (*client.Machine, error) {
	c.forbid("CreateMachine")
	return nil, nil
}

func nullList(element tftypes.Type) tftypes.Value {
	return tftypes.NewValue(tftypes.List{ElementType: element}, []tftypes.Value{tftypes.NewValue(element, nil)})
}

func TestCreateConversionErrorsMakeNoRPC(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name  string
		new   func() resource.Resource
		attrs func(schema.Schema) map[string]any
	}{
		{
			name: "network tags", new: func() resource.Resource { return &networkResource{} },
			attrs: func(schema.Schema) map[string]any {
				return map[string]any{"tags": nullList(tftypes.String)}
			},
		},
		{
			name: "public port from", new: func() resource.Resource { return &publicPortResource{} },
			attrs: func(sch schema.Schema) map[string]any {
				return map[string]any{"range": "ports", "protocol": "tcp", "from": nullList(tftypes.String)}
			},
		},
		{
			name: "SSH users", new: func() resource.Resource { return &sshKeyResource{} },
			attrs: func(schema.Schema) map[string]any {
				return map[string]any{
					"gateway_id": "gtw_1", "public_key": "ssh-ed25519 AAAA test", "users": nullList(tftypes.String),
				}
			},
		},
		{
			name: "host labels", new: func() resource.Resource { return &hostResource{} },
			attrs: func(schema.Schema) map[string]any {
				return map[string]any{
					"hostname": "example.com", "mode": "http", "port": int64(80),
					"labels": tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, map[string]tftypes.Value{"bad": tftypes.NewValue(tftypes.String, nil)}),
				}
			},
		},
		{
			name: "point tags", new: func() resource.Resource { return &pointResource{} },
			attrs: func(schema.Schema) map[string]any {
				return map[string]any{"machine_id": "mch_1", "tags": nullList(tftypes.String)}
			},
		},
		{
			name: "disk labels", new: func() resource.Resource { return &diskResource{} },
			attrs: func(schema.Schema) map[string]any {
				return map[string]any{
					"size_bytes": int64(1), "pinned": false,
					"labels": tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, map[string]tftypes.Value{"bad": tftypes.NewValue(tftypes.String, nil)}),
				}
			},
		},
		{
			name: "secret store null map", new: func() resource.Resource { return &secretStoreResource{} },
			attrs: func(schema.Schema) map[string]any {
				return map[string]any{"secrets": tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, nil)}
			},
		},
		{
			name: "secret store unknown map", new: func() resource.Resource { return &secretStoreResource{} },
			attrs: func(schema.Schema) map[string]any {
				return map[string]any{"secrets": tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, tftypes.UnknownValue)}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := tt.new()
			sch := schemaOf(t, r)
			stub := &reviewCallClient{t: t}
			configure(t, r, stub)
			raw := objectWith(t, sch, tt.attrs(sch))
			resp := &resource.CreateResponse{State: tfsdk.State{Schema: sch, Raw: raw}}
			r.Create(ctx, resource.CreateRequest{
				Config: tfsdk.Config{Schema: sch, Raw: raw}, Plan: tfsdk.Plan{Schema: sch, Raw: raw},
			}, resp)
			if !resp.Diagnostics.HasError() {
				t.Fatal("invalid collection was accepted")
			}
			if len(stub.calls) != 0 {
				t.Fatalf("mutating RPCs after conversion error: %v", stub.calls)
			}
		})
	}
}

type forkReadCallClient struct {
	reviewCallClient
	pointCalls int
}

func (c *forkReadCallClient) GetPoint(context.Context, string) (*client.Point, error) {
	c.pointCalls++
	return &client.Point{ID: "pnt_1", Kind: "oci", CPUs: 1, MemoryBytes: 1 << 30}, nil
}

func TestMachineForkConversionErrorMakesNoRPCIncludingPointRead(t *testing.T) {
	ctx := context.Background()
	r := &machineResource{}
	sch := schemaOf(t, r)
	stub := &forkReadCallClient{reviewCallClient: reviewCallClient{t: t}}
	configure(t, r, stub)
	raw := objectWith(t, sch, map[string]any{
		"disk_id": "dsk_copy", "point_id": "pnt_1", "kind": "oci",
		"cpus": int64(1), "memory_bytes": int64(1 << 30), "running": true,
		"egress_all": true, "tags": nullList(tftypes.String),
	})
	resp := &resource.CreateResponse{State: tfsdk.State{Schema: sch, Raw: raw}}
	r.Create(ctx, resource.CreateRequest{
		Config: tfsdk.Config{Schema: sch, Raw: raw}, Plan: tfsdk.Plan{Schema: sch, Raw: raw},
	}, resp)
	if !resp.Diagnostics.HasError() {
		t.Fatal("invalid machine tags were accepted")
	}
	if stub.pointCalls != 0 || len(stub.calls) != 0 {
		t.Fatalf("RPCs after conversion error: point reads=%d calls=%v", stub.pointCalls, stub.calls)
	}
}

func TestDiskCreateRejectsResolvedInvalidSourcesWithoutRPC(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name  string
		attrs map[string]any
	}{
		{name: "none", attrs: map[string]any{"pinned": false}},
		{name: "empty", attrs: map[string]any{"image": "", "pinned": false}},
		{name: "collision", attrs: map[string]any{"size_bytes": int64(1), "image": "example/image", "pinned": false}},
		{name: "two copies", attrs: map[string]any{"image": "example/image", "copy_of": "dsk_source", "pinned": false}},
		{name: "unknown", attrs: map[string]any{"image": tftypes.NewValue(tftypes.String, tftypes.UnknownValue), "pinned": false}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := &diskResource{}
			sch := schemaOf(t, r)
			stub := &reviewCallClient{t: t}
			configure(t, r, stub)
			raw := objectWith(t, sch, tt.attrs)
			resp := &resource.CreateResponse{State: tfsdk.State{Schema: sch, Raw: raw}}
			r.Create(ctx, resource.CreateRequest{
				Config: tfsdk.Config{Schema: sch, Raw: raw}, Plan: tfsdk.Plan{Schema: sch, Raw: raw},
			}, resp)
			if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Summary(), "Invalid disk source") {
				t.Fatalf("diagnostics = %v, want invalid disk source", resp.Diagnostics)
			}
			if len(stub.calls) != 0 {
				t.Fatalf("mutating RPCs for invalid disk source: %v", stub.calls)
			}
		})
	}
}

func TestDiskShrinkMakesNoRPC(t *testing.T) {
	ctx := context.Background()
	r := &diskResource{}
	sch := schemaOf(t, r)
	stub := &reviewCallClient{t: t}
	configure(t, r, stub)
	stateRaw := objectWith(t, sch, map[string]any{"id": "dsk_1", "size_bytes": int64(2), "pinned": false})
	planRaw := objectWith(t, sch, map[string]any{"id": "dsk_1", "size_bytes": int64(1), "pinned": false})
	resp := &resource.UpdateResponse{State: tfsdk.State{Schema: sch, Raw: stateRaw}}
	r.Update(ctx, resource.UpdateRequest{
		Plan: tfsdk.Plan{Schema: sch, Raw: planRaw}, State: tfsdk.State{Schema: sch, Raw: stateRaw},
	}, resp)
	if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Summary(), "shrink") {
		t.Fatalf("diagnostics = %v, want shrink refusal", resp.Diagnostics)
	}
	if len(stub.calls) != 0 {
		t.Fatalf("mutating RPCs for invalid shrink: %v", stub.calls)
	}
}

type driftSecretStoreClient struct {
	client.Client
	store *client.SecretStore
}

func (c driftSecretStoreClient) GetSecretStore(context.Context, string) (*client.SecretStore, error) {
	return c.store, nil
}

func TestSecretStoreReadPreservesValuesAndRefreshesNamesOnDrift(t *testing.T) {
	ctx := context.Background()
	r := &secretStoreResource{}
	sch := schemaOf(t, r)
	configure(t, r, driftSecretStoreClient{store: &client.SecretStore{ID: "st_1", Secrets: []string{"OLD", "EXTRA"}}})
	prior := secretStoreTestModel(map[string]string{"OLD": "configured"}, []string{"OLD"})
	raw := secretStoreTestRaw(t, sch, prior)
	resp := &resource.ReadResponse{State: tfsdk.State{Schema: sch, Raw: raw}}
	r.Read(ctx, resource.ReadRequest{State: tfsdk.State{Schema: sch, Raw: raw}}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("Read: %v", resp.Diagnostics)
	}
	var got secretStoreModel
	if diags := resp.State.Get(ctx, &got); diags.HasError() {
		t.Fatalf("read state: %v", diags)
	}
	if got.Secrets.IsNull() || got.Secrets.IsUnknown() || !secretKeysEqual(got.Secrets, prior.Secrets) {
		t.Fatalf("secrets = %v, want preserved configured keys", got.Secrets)
	}
	if secretNamesEqual(got.Secrets, got.Names) {
		t.Fatalf("names = %v, want refreshed remote drift", got.Names)
	}

	// Changed names must produce a corrective plan carrying the configured
	// values, not a no-op or an unknown apply payload.
	cfgRaw := secretStoreTestValue(t, sch, secretStoreTestMap(map[string]string{"OLD": "configured"}), tftypes.NewValue(tftypes.List{ElementType: tftypes.String}, nil))
	proposed := got
	proposed.Secrets = prior.Secrets
	planRaw := secretStoreTestRaw(t, sch, proposed)
	planResp := &resource.ModifyPlanResponse{Plan: tfsdk.Plan{Schema: sch, Raw: planRaw}}
	r.ModifyPlan(ctx, resource.ModifyPlanRequest{
		Config: tfsdk.Config{Schema: sch, Raw: cfgRaw}, State: resp.State, Plan: tfsdk.Plan{Schema: sch, Raw: planRaw},
	}, planResp)
	if planResp.Diagnostics.HasError() {
		t.Fatalf("ModifyPlan: %v", planResp.Diagnostics)
	}
	var plan secretStoreModel
	if diags := planResp.Plan.Get(ctx, &plan); diags.HasError() {
		t.Fatalf("read plan: %v", diags)
	}
	if plan.Secrets.IsNull() || plan.Secrets.IsUnknown() || !plan.Names.IsUnknown() {
		t.Fatalf("corrective plan secrets/names = %v/%v", plan.Secrets, plan.Names)
	}
}
