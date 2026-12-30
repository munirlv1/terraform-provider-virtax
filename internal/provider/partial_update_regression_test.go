package provider

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

type partialUpdateResource interface {
	resource.Resource
	Update(context.Context, resource.UpdateRequest, *resource.UpdateResponse)
}

type partialCreateResource interface {
	resource.Resource
	Create(context.Context, resource.CreateRequest, *resource.CreateResponse)
}

// runPartialCreate drives Create directly with an injected client. The plan has
// no ID, so only writing the returned object can put its ID in the response.
func runPartialCreate[M any](t *testing.T, r partialCreateResource, c client.Client, plan M) (M, *resource.CreateResponse) {
	t.Helper()
	ctx := context.Background()
	sch := schemaOf(t, r)
	configure(t, r, c)
	planned := tfsdk.Plan{Schema: sch}
	if diags := planned.Set(ctx, plan); diags.HasError() {
		t.Fatalf("plan: %v", diags)
	}
	resp := &resource.CreateResponse{State: tfsdk.State{Schema: sch, Raw: tftypes.NewValue(sch.Type().TerraformType(ctx), nil)}}
	r.Create(ctx, resource.CreateRequest{
		Config: tfsdk.Config{Schema: sch, Raw: planned.Raw},
		Plan:   planned,
	}, resp)
	var got M
	if !resp.State.Raw.IsNull() {
		if diags := resp.State.Get(ctx, &got); diags.HasError() {
			t.Fatalf("resulting state: %v", diags)
		}
	}
	return got, resp
}

// runPartialUpdate drives Update directly with an injected client. Like the
// framework server, the response starts from prior state; a resource must write
// its best-known state before returning an error after a partial mutation.
func runPartialUpdate[M any](t *testing.T, r partialUpdateResource, c client.Client, prior, plan M) (M, *resource.UpdateResponse) {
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
	resp := &resource.UpdateResponse{State: tfsdk.State{Schema: sch, Raw: priorState.Raw}}
	r.Update(ctx, resource.UpdateRequest{
		Config: tfsdk.Config{Schema: sch, Raw: planned.Raw},
		Plan:   planned,
		State:  priorState,
	}, resp)
	var got M
	if diags := resp.State.Get(ctx, &got); diags.HasError() {
		t.Fatalf("resulting state: %v", diags)
	}
	return got, resp
}

func requirePartialUpdateError(t *testing.T, resp *resource.UpdateResponse, summary string) {
	t.Helper()
	if !resp.Diagnostics.HasError() {
		t.Fatal("Update succeeded, want injected RPC error")
	}
	if got := resp.Diagnostics.Errors()[0].Summary(); got != summary {
		t.Fatalf("diagnostic summary = %q, want %q (all diagnostics: %v)", got, summary, resp.Diagnostics)
	}
}

func requirePartialCreateError(t *testing.T, resp *resource.CreateResponse, summary string) {
	t.Helper()
	if !resp.Diagnostics.HasError() {
		t.Fatal("Create succeeded, want injected readiness/wait error")
	}
	if got := resp.Diagnostics.Errors()[0].Summary(); got != summary {
		t.Fatalf("diagnostic summary = %q, want %q (all diagnostics: %v)", got, summary, resp.Diagnostics)
	}
}

type partialHostClient struct {
	client.Client
	created   *client.Host
	createErr error
	fresh     *client.Host
	updated   *client.Host
	pointed   *client.Host
	pointErr  error
	detached  *client.Host
	detachErr error
	detach    bool
}

func (c *partialHostClient) GetHost(context.Context, string) (*client.Host, error) {
	return c.fresh, nil
}

func (c *partialHostClient) CreateHost(context.Context, client.HostSpec) (*client.Host, error) {
	return c.created, c.createErr
}

func (c *partialHostClient) UpdateHost(context.Context, string, client.Described) (*client.Host, error) {
	return c.updated, nil
}

// updateCapture is a wrapping client that records the described an Update
// actually sent, for merge assertions.
type updateCapture struct {
	client.Client
	sent *client.Described
}

func (c updateCapture) UpdateHost(ctx context.Context, id string, d client.Described) (*client.Host, error) {
	*c.sent = d
	return c.Client.UpdateHost(ctx, id, d)
}

func (c *partialHostClient) PointHost(context.Context, string, string, uint32) (*client.Host, error) {
	return c.pointed, c.pointErr
}

func (c *partialHostClient) DetachHost(context.Context, string) (*client.Host, error) {
	c.detach = true
	return c.detached, c.detachErr
}

func TestHostUpdatePointErrorWritesBestKnownState(t *testing.T) {
	ctx := context.Background()
	prior := hostState(ctx, &client.Host{
		ID: "hst_1", Hostname: "example.com", Mode: "http", Name: "old",
		MachineID: "mch_old", Port: 80, Ready: true, Resolves: true,
	}, nil)
	plan := prior
	plan.Name = types.StringValue("new")
	plan.MachineID = types.StringValue("mch_new")
	plan.Port = types.Int64Value(8080)
	stub := &partialHostClient{
		updated: &client.Host{
			ID: "hst_1", Hostname: "example.com", Mode: "http", Name: "new",
			MachineID: "mch_old", Port: 80, Ready: true, Resolves: true,
		},
		fresh: &client.Host{
			ID: "hst_1", Hostname: "example.com", Mode: "http", Name: "old",
			MachineID: "mch_old", Port: 80, Ready: true, Resolves: true,
		},
		pointErr: errors.New("injected point failure"),
	}
	got, resp := runPartialUpdate(t, &hostResource{}, stub, prior, plan)
	requirePartialUpdateError(t, resp, "Point host failed")
	if got.Name.ValueString() != "new" {
		t.Fatalf("name = %q, want confirmed metadata update", got.Name.ValueString())
	}
	if got.MachineID.ValueString() != "mch_old" || got.Port.ValueInt64() != 80 {
		t.Fatalf("route = %q/%d, want prior unapplied route mch_old/80", got.MachineID.ValueString(), got.Port.ValueInt64())
	}
}

func TestHostUpdateDetachErrorWritesBestKnownState(t *testing.T) {
	ctx := context.Background()
	prior := hostState(ctx, &client.Host{
		ID: "hst_1", Hostname: "example.com", Mode: "http", Name: "old",
		MachineID: "mch_old", Port: 80, Ready: true, Resolves: true,
	}, nil)
	plan := prior
	plan.Name = types.StringValue("new")
	plan.MachineID = types.StringNull()
	stub := &partialHostClient{
		updated: &client.Host{
			ID: "hst_1", Hostname: "example.com", Mode: "http", Name: "new",
			MachineID: "mch_old", Port: 80, Ready: true, Resolves: true,
		},
		fresh: &client.Host{
			ID: "hst_1", Hostname: "example.com", Mode: "http", Name: "old",
			MachineID: "mch_old", Port: 80, Ready: true, Resolves: true,
		},
		detachErr: errors.New("injected detach failure"),
	}
	got, resp := runPartialUpdate(t, &hostResource{}, stub, prior, plan)
	requirePartialUpdateError(t, resp, "Point host failed")
	if !stub.detach {
		t.Fatal("Update did not call DetachHost for a cleared machine_id")
	}
	if got.Name.ValueString() != "new" || got.MachineID.ValueString() != "mch_old" {
		t.Fatalf("name/machine = %q/%q, want confirmed name new and prior route mch_old", got.Name.ValueString(), got.MachineID.ValueString())
	}
}

type partialPointClient struct {
	client.Client
	created   *client.Point
	createErr error
	updated   *client.Point
	pinned    *client.Point
	pinErr    error
	unpinned  *client.Point
	unpinErr  error
	unpin     bool
}

func (c *partialPointClient) CapturePoint(context.Context, string, client.Described) (*client.Point, error) {
	return c.created, c.createErr
}

func (c *partialPointClient) UpdatePoint(context.Context, string, client.Described) (*client.Point, error) {
	return c.updated, nil
}

func (c *partialPointClient) PinPoint(context.Context, string, []string) (*client.Point, error) {
	return c.pinned, c.pinErr
}

func (c *partialPointClient) UnpinPoint(context.Context, string) (*client.Point, error) {
	c.unpin = true
	return c.unpinned, c.unpinErr
}

func TestPointUpdatePinErrorWritesBestKnownState(t *testing.T) {
	ctx := context.Background()
	prior := pointState(ctx, &client.Point{
		ID: "pnt_1", Of: "mch_1", Name: "old", Ready: true,
		Disks: map[string]string{"boot": "dsk_1"},
	}, nil)
	plan := prior
	plan.Name = types.StringValue("new")
	plan.Pinned = types.BoolValue(true)
	stub := &partialPointClient{
		updated: &client.Point{
			ID: "pnt_1", Of: "mch_1", Name: "new", Ready: true,
			Disks: map[string]string{"boot": "dsk_1"},
		},
		pinErr: errors.New("injected pin failure"),
	}
	got, resp := runPartialUpdate(t, &pointResource{}, stub, prior, plan)
	requirePartialUpdateError(t, resp, "Change point pin failed")
	if got.Name.ValueString() != "new" || got.Pinned.ValueBool() {
		t.Fatalf("name/pinned = %q/%t, want confirmed name new and unapplied pin false", got.Name.ValueString(), got.Pinned.ValueBool())
	}
	if got.MachineID.ValueString() != "mch_1" || got.BootDisk.ValueString() != "dsk_1" {
		t.Fatalf("machine/boot disk = %q/%q, want retained prior values", got.MachineID.ValueString(), got.BootDisk.ValueString())
	}
}

func TestPointUpdateUnpinErrorWritesBestKnownState(t *testing.T) {
	ctx := context.Background()
	prior := pointState(ctx, &client.Point{
		ID: "pnt_1", Of: "mch_1", Name: "old", Ready: true, Pinned: true,
		Disks: map[string]string{"boot": "dsk_1"},
	}, nil)
	plan := prior
	plan.Name = types.StringValue("new")
	plan.Pinned = types.BoolValue(false)
	stub := &partialPointClient{
		updated: &client.Point{
			ID: "pnt_1", Of: "mch_1", Name: "new", Ready: true, Pinned: true,
			Disks: map[string]string{"boot": "dsk_1"},
		},
		unpinErr: errors.New("injected unpin failure"),
	}
	got, resp := runPartialUpdate(t, &pointResource{}, stub, prior, plan)
	requirePartialUpdateError(t, resp, "Change point pin failed")
	if !stub.unpin {
		t.Fatal("Update did not call UnpinPoint for pinned true to false")
	}
	if got.Name.ValueString() != "new" || !got.Pinned.ValueBool() {
		t.Fatalf("name/pinned = %q/%t, want confirmed name new and prior pin true", got.Name.ValueString(), got.Pinned.ValueBool())
	}
}

type partialDiskClient struct {
	client.Client
	created   *client.Disk
	createErr error
	fresh     *client.Disk
	updated   *client.Disk
	grown     *client.Disk
	growErr   error
	pinned    *client.Disk
	pinErr    error
	unpinned  *client.Disk
	unpinErr  error
	unpin     bool
}

func (c *partialDiskClient) GetDisk(context.Context, string) (*client.Disk, error) {
	return c.fresh, nil
}

func (c *partialDiskClient) CreateDisk(context.Context, client.DiskSource, client.Described) (*client.Disk, error) {
	return c.created, c.createErr
}

func (c *partialDiskClient) UpdateDisk(context.Context, string, client.Described) (*client.Disk, error) {
	return c.updated, nil
}

func (c *partialDiskClient) GrowDisk(context.Context, string, uint64) (*client.Disk, error) {
	return c.grown, c.growErr
}

func (c *partialDiskClient) PinDisk(context.Context, string, []string) (*client.Disk, error) {
	return c.pinned, c.pinErr
}

func (c *partialDiskClient) UnpinDisk(context.Context, string) (*client.Disk, error) {
	c.unpin = true
	return c.unpinned, c.unpinErr
}

func diskPartialUpdateModels(ctx context.Context) (diskModel, diskModel) {
	prior := diskState(ctx, &client.Disk{
		ID: "dsk_1", Name: "old", SizeBytes: 100, Ready: true, Architecture: "x86_64",
	}, nil)
	plan := prior
	plan.Name = types.StringValue("new")
	plan.SizeBytes = types.Int64Value(200)
	return prior, plan
}

func TestDiskUpdateGrowErrorWritesBestKnownState(t *testing.T) {
	prior, plan := diskPartialUpdateModels(context.Background())
	stub := &partialDiskClient{
		fresh:   &client.Disk{ID: "dsk_1", Name: "old", SizeBytes: 100, Ready: true, Architecture: "x86_64"},
		updated: &client.Disk{ID: "dsk_1", Name: "new", SizeBytes: 100, Ready: true, Architecture: "x86_64"},
		growErr: errors.New("injected grow failure"),
	}
	got, resp := runPartialUpdate(t, &diskResource{}, stub, prior, plan)
	requirePartialUpdateError(t, resp, "Grow disk failed")
	if got.Name.ValueString() != "new" || got.SizeBytes.ValueInt64() != 100 {
		t.Fatalf("name/size = %q/%d, want confirmed name new and prior unapplied size 100", got.Name.ValueString(), got.SizeBytes.ValueInt64())
	}
}

func TestDiskUpdatePinErrorRetainsConfirmedGrowth(t *testing.T) {
	prior, plan := diskPartialUpdateModels(context.Background())
	plan.Pinned = types.BoolValue(true)
	stub := &partialDiskClient{
		fresh:   &client.Disk{ID: "dsk_1", Name: "old", SizeBytes: 100, Ready: true, Architecture: "x86_64"},
		updated: &client.Disk{ID: "dsk_1", Name: "new", SizeBytes: 100, Ready: true, Architecture: "x86_64"},
		grown:   &client.Disk{ID: "dsk_1", Name: "new", SizeBytes: 200, Ready: true, Architecture: "x86_64"},
		pinErr:  errors.New("injected pin failure"),
	}
	got, resp := runPartialUpdate(t, &diskResource{}, stub, prior, plan)
	requirePartialUpdateError(t, resp, "Change disk pin failed")
	if got.Name.ValueString() != "new" || got.SizeBytes.ValueInt64() != 200 || got.Pinned.ValueBool() {
		t.Fatalf("name/size/pinned = %q/%d/%t, want new/200/false", got.Name.ValueString(), got.SizeBytes.ValueInt64(), got.Pinned.ValueBool())
	}
}

func TestDiskUpdateUnpinErrorWritesBestKnownState(t *testing.T) {
	ctx := context.Background()
	prior := diskState(ctx, &client.Disk{
		ID: "dsk_1", Name: "old", SizeBytes: 100, Ready: true, Architecture: "x86_64", Pinned: true,
	}, nil)
	plan := prior
	plan.Name = types.StringValue("new")
	plan.Pinned = types.BoolValue(false)
	stub := &partialDiskClient{
		fresh:    &client.Disk{ID: "dsk_1", Name: "old", SizeBytes: 100, Ready: true, Architecture: "x86_64", Pinned: true},
		updated:  &client.Disk{ID: "dsk_1", Name: "new", SizeBytes: 100, Ready: true, Architecture: "x86_64", Pinned: true},
		unpinErr: errors.New("injected unpin failure"),
	}
	got, resp := runPartialUpdate(t, &diskResource{}, stub, prior, plan)
	requirePartialUpdateError(t, resp, "Change disk pin failed")
	if !stub.unpin {
		t.Fatal("Update did not call UnpinDisk for pinned true to false")
	}
	if got.Name.ValueString() != "new" || !got.Pinned.ValueBool() {
		t.Fatalf("name/pinned = %q/%t, want confirmed name new and prior pin true", got.Name.ValueString(), got.Pinned.ValueBool())
	}
}

type partialPublicPortClient struct {
	client.Client
	fresh    *client.PublicPort
	updated  *client.PublicPort
	routed   *client.PublicPort
	routeErr error
	allowed  *client.PublicPort
	allowErr error
}

func (c *partialPublicPortClient) GetPort(context.Context, string) (*client.PublicPort, error) {
	return c.fresh, nil
}

func (c *partialPublicPortClient) UpdatePort(context.Context, string, client.Described) (*client.PublicPort, error) {
	return c.updated, nil
}

func (c *partialPublicPortClient) PointPort(context.Context, string, *client.PortTarget) (*client.PublicPort, error) {
	return c.routed, c.routeErr
}

func (c *partialPublicPortClient) AllowPort(context.Context, string, []string) (*client.PublicPort, error) {
	return c.allowed, c.allowErr
}

func publicPortPartialUpdateModels(ctx context.Context) (publicPortModel, publicPortModel, *client.PublicPort, *client.PublicPort) {
	oldRemote := &client.PublicPort{
		ID: "prt_1", Range: "ports", Protocol: "tcp", Address: "192.0.2.1", Port: 443,
		Name: "old", Target: &client.PortTarget{MachineID: "mch_old", Net: "net0", Port: 80},
		From: []string{"10.0.0.0/8"},
	}
	newRemote := &client.PublicPort{
		ID: "prt_1", Range: "ports", Protocol: "tcp", Address: "192.0.2.1", Port: 443,
		Name: "new", Target: &client.PortTarget{MachineID: "mch_new", Net: "net0", Port: 8080},
		From: []string{"10.0.0.0/8"},
	}
	prior := publicPortState(ctx, oldRemote, nil)
	plan := prior
	plan.Name = types.StringValue("new")
	plan.MachineID = types.StringValue("mch_new")
	plan.TargetPort = types.Int64Value(8080)
	plan.From = listValue([]string{"192.168.0.0/16"})
	return prior, plan, oldRemote, newRemote
}

func TestPublicPortUpdateRouteErrorWritesBestKnownState(t *testing.T) {
	ctx := context.Background()
	prior, plan, oldRemote, _ := publicPortPartialUpdateModels(ctx)
	updated := *oldRemote
	updated.Name = "new"
	stub := &partialPublicPortClient{fresh: oldRemote, updated: &updated, routeErr: errors.New("injected route failure")}
	got, resp := runPartialUpdate(t, &publicPortResource{}, stub, prior, plan)
	requirePartialUpdateError(t, resp, "Route public port failed")
	if got.Name.ValueString() != "new" || got.MachineID.ValueString() != "mch_old" || got.TargetPort.ValueInt64() != 80 {
		t.Fatalf("name/route = %q/%q/%d, want new/mch_old/80", got.Name.ValueString(), got.MachineID.ValueString(), got.TargetPort.ValueInt64())
	}
}

// The allow-list is now confirmed before the re-point (a narrowing must land
// while the port still points at the old machine), so a failed Allow leaves
// the old route untouched and nothing new confirmed.
func TestPublicPortUpdateAllowErrorRetainsConfirmedRoute(t *testing.T) {
	ctx := context.Background()
	prior, plan, oldRemote, _ := publicPortPartialUpdateModels(ctx)
	updated := *oldRemote
	updated.Name = "new"
	stub := &partialPublicPortClient{
		fresh:    oldRemote,
		updated:  &updated,
		allowErr: errors.New("injected allow failure"),
	}
	got, resp := runPartialUpdate(t, &publicPortResource{}, stub, prior, plan)
	requirePartialUpdateError(t, resp, "Allow public port failed")
	if got.Name.ValueString() != "new" || got.MachineID.ValueString() != "mch_old" || got.TargetPort.ValueInt64() != 80 {
		t.Fatalf("name/route = %q/%q/%d, want confirmed name only, old route mch_old/80", got.Name.ValueString(), got.MachineID.ValueString(), got.TargetPort.ValueInt64())
	}
	wantFrom := listValue([]string{"10.0.0.0/8"})
	if !got.From.Equal(wantFrom) {
		t.Fatalf("from = %v, want the still-applied old list %v", got.From, wantFrom)
	}
}

func TestDiskCreateReadinessErrorWritesReturnedID(t *testing.T) {
	ctx := context.Background()
	plan := diskState(ctx, &client.Disk{SizeBytes: 100, Ready: false, Architecture: "x86_64"}, nil)
	plan.ID = types.StringNull()
	plan.Pinned = types.BoolValue(false)
	stub := &partialDiskClient{
		created:   &client.Disk{ID: "dsk_created", SizeBytes: 100, Ready: false, Architecture: "x86_64"},
		createErr: errors.New("injected readiness wait failure"),
	}
	got, resp := runPartialCreate(t, &diskResource{}, stub, plan)
	requirePartialCreateError(t, resp, "Create disk failed")
	if got.ID.ValueString() != "dsk_created" {
		t.Fatalf("state ID = %q, want returned object ID dsk_created", got.ID.ValueString())
	}
}

func TestHostCreateReadinessErrorWritesReturnedID(t *testing.T) {
	ctx := context.Background()
	plan := hostState(ctx, &client.Host{
		Hostname: "example.com", Mode: "http", MachineID: "mch_1", Port: 80,
	}, nil)
	plan.ID = types.StringNull()
	plan.Wakes = types.BoolValue(false)
	plan.ProxyProtocol = types.BoolValue(false)
	stub := &partialHostClient{
		created: &client.Host{
			ID: "hst_created", Hostname: "example.com", Mode: "http", MachineID: "mch_1", Port: 80,
		},
		createErr: errors.New("injected readiness wait failure"),
	}
	got, resp := runPartialCreate(t, &hostResource{}, stub, plan)
	requirePartialCreateError(t, resp, "Create host failed")
	if got.ID.ValueString() != "hst_created" {
		t.Fatalf("state ID = %q, want returned object ID hst_created", got.ID.ValueString())
	}
}

func TestPointCreateReadinessErrorWritesReturnedID(t *testing.T) {
	ctx := context.Background()
	plan := pointState(ctx, &client.Point{
		Of: "mch_1", Ready: false, Disks: map[string]string{"boot": "dsk_1"},
	}, nil)
	plan.ID = types.StringNull()
	plan.Pinned = types.BoolValue(false)
	stub := &partialPointClient{
		created: &client.Point{
			ID: "pnt_created", Of: "mch_1", Ready: false, Disks: map[string]string{"boot": "dsk_1"},
		},
		createErr: errors.New("injected readiness wait failure"),
	}
	got, resp := runPartialCreate(t, &pointResource{}, stub, plan)
	requirePartialCreateError(t, resp, "Capture point failed")
	if got.ID.ValueString() != "pnt_created" {
		t.Fatalf("state ID = %q, want returned object ID pnt_created", got.ID.ValueString())
	}
}

// A described update merges onto the FRESH object from the CONFIG: a rename
// made out of band between plan and apply survives (the config's name wins
// only when the user wrote one), and a label edited out of band is not
// resurrected from stale state when the configuration did not touch labels.
func TestHostUpdateMergesDescribedOntoFreshObject(t *testing.T) {
	ctx := context.Background()
	prior := hostState(ctx, &client.Host{
		ID: "hst_1", Hostname: "example.com", Mode: "http", Name: "old",
		MachineID: "mch_1", Port: 80, Ready: true, Resolves: true,
	}, nil)
	plan := prior
	plan.Labels = labelsValue(ctx, map[string]string{"team": "edge"})
	cfg := plan // the user's config: name not written, labels set
	cfg.Name = types.StringNull()
	stub := &partialHostClient{
		// Someone renamed the host and dropped its labels after the plan.
		fresh:   &client.Host{ID: "hst_1", Hostname: "example.com", Mode: "http", Name: "renamed-out-of-band", MachineID: "mch_1", Port: 80},
		updated: &client.Host{ID: "hst_1", Hostname: "example.com", Mode: "http", Name: "renamed-out-of-band", MachineID: "mch_1", Port: 80},
	}
	sch := schemaOf(t, &hostResource{})
	configure(t, &hostResource{}, stub)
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
	resp := &resource.UpdateResponse{State: tfsdk.State{Schema: sch, Raw: priorState.Raw}}
	r := &hostResource{}
	var sent client.Described
	configure(t, r, updateCapture{Client: stub, sent: &sent})
	r.Update(ctx, resource.UpdateRequest{
		Config: tfsdk.Config{Schema: sch, Raw: configState.Raw},
		Plan:   planned,
		State:  priorState,
	}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("update: %v", resp.Diagnostics)
	}
	if sent.Name == nil || *sent.Name != "renamed-out-of-band" {
		t.Fatalf("update sent name %v, want the cluster's current name kept", sent.Name)
	}
	if len(sent.Labels) != 1 || sent.Labels["team"] != "edge" {
		t.Fatalf("update sent labels %v, want the plan's label change applied", sent.Labels)
	}
}

// A size_bytes set beside a source (image/url/copy_of) is the size to grow
// to: the update keeps the source and grows the disk. A plan-inherited size
// (the plan carries state's value because the config left size_bytes out)
// grows nothing.
func TestDiskUpdateSizeBesideSourceGrowsOnce(t *testing.T) {
	ctx := context.Background()
	prior := diskState(ctx, &client.Disk{
		ID: "dsk_1", Name: "old", SizeBytes: 100, Ready: true, Architecture: "x86_64",
	}, nil)
	plan := prior
	plan.Name = types.StringValue("new")
	plan.CopyOf = types.StringNull()
	plan.Image = types.StringNull()
	plan.URL = types.StringNull()
	plan.SizeBytes = types.Int64Value(200)
	stub := &partialDiskClient{
		fresh:   &client.Disk{ID: "dsk_1", Name: "old", SizeBytes: 100, Ready: true, Architecture: "x86_64"},
		updated: &client.Disk{ID: "dsk_1", Name: "new", SizeBytes: 100, Ready: true, Architecture: "x86_64"},
		grown:   &client.Disk{ID: "dsk_1", Name: "new", SizeBytes: 200, Ready: true, Architecture: "x86_64"},
	}
	got, resp := runPartialUpdate(t, &diskResource{}, stub, prior, plan)
	if resp.Diagnostics.HasError() {
		t.Fatalf("update: %v", resp.Diagnostics)
	}
	if stub.grown == nil {
		t.Fatal("GrowDisk was not called for a configured size beside the source")
	}
	if got.SizeBytes.ValueInt64() != 200 {
		t.Fatalf("size = %d, want the grown 200", got.SizeBytes.ValueInt64())
	}

	// No configured size (the config drops size_bytes while the plan carries
	// the inherited 100): nothing grows, the update is metadata only.
	stub2 := &partialDiskClient{
		fresh:   &client.Disk{ID: "dsk_1", Name: "old", SizeBytes: 100, Ready: true, Architecture: "x86_64"},
		updated: &client.Disk{ID: "dsk_1", Name: "new", SizeBytes: 100, Ready: true, Architecture: "x86_64"},
	}
	cfg := plan
	cfg.SizeBytes = types.Int64Null()
	sch := schemaOf(t, &diskResource{})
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
	dr := &diskResource{}
	configure(t, dr, stub2)
	dresp := &resource.UpdateResponse{State: tfsdk.State{Schema: sch, Raw: priorState.Raw}}
	dr.Update(ctx, resource.UpdateRequest{
		Config: tfsdk.Config{Schema: sch, Raw: configState.Raw},
		Plan:   planned,
		State:  priorState,
	}, dresp)
	if dresp.Diagnostics.HasError() {
		t.Fatalf("metadata-only update: %v", dresp.Diagnostics)
	}
	if stub2.grown != nil {
		t.Error("GrowDisk ran for a size the configuration did not set; plan-inherited sizes must not grow")
	}
}

// A shrink is refused against the FRESH size: a disk that grew out of band
// since the last refresh does not accept the stale state's smaller value,
// and the error names the size the cluster now reports.
func TestDiskUpdateShrinkRefusedAgainstFreshSize(t *testing.T) {
	ctx := context.Background()
	prior := diskState(ctx, &client.Disk{
		ID: "dsk_1", Name: "old", SizeBytes: 100, Ready: true, Architecture: "x86_64",
	}, nil)
	plan := prior
	plan.SizeBytes = types.Int64Value(50) // smaller than the out-of-band growth
	stub := &partialDiskClient{
		// The cluster grew the disk to 400 after the last refresh.
		fresh:   &client.Disk{ID: "dsk_1", Name: "old", SizeBytes: 400, Ready: true, Architecture: "x86_64"},
		updated: &client.Disk{ID: "dsk_1", Name: "old", SizeBytes: 400, Ready: true, Architecture: "x86_64"},
	}
	_, resp := runPartialUpdate(t, &diskResource{}, stub, prior, plan)
	requirePartialUpdateError(t, resp, "Disk cannot shrink")
	if !strings.Contains(resp.Diagnostics.Errors()[0].Detail(), "400") {
		t.Errorf("shrink detail = %q, want it to name the fresh size 400", resp.Diagnostics.Errors()[0].Detail())
	}
}
