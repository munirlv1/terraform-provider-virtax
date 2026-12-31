package provider

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"

	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/munirlv1/terraform-provider-virtax/internal/client"

	machinepb "github.com/munirlv1/terraform-provider-virtax/internal/gen/machinepb"
)

// The integration tests drive the provider's own resources against the fake
// cluster: Create, Read, Update, Delete and ImportState run for real, over
// plain gRPC, through the same client.Dial the provider dials a cluster
// with. Only the request scaffolding the framework's gRPC server would
// normally hold — a schema, a plan, a state — is built here.

// schemaOf asks a resource for its schema.
func schemaOf(t *testing.T, r resource.Resource) schema.Schema {
	t.Helper()
	resp := &resource.SchemaResponse{}
	r.Schema(context.Background(), resource.SchemaRequest{}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("resource schema: %s", resp.Diagnostics)
	}
	return resp.Schema
}

// objectWith builds the resource's object value holding attrs (string,
// int64, bool, or an already-built tftypes.Value); attributes not named are
// null, which is what a plan or state of a bare configuration holds.
func objectWith(t *testing.T, sch schema.Schema, attrs map[string]any) tftypes.Value {
	t.Helper()
	object, ok := sch.Type().TerraformType(context.Background()).(tftypes.Object)
	if !ok {
		t.Fatalf("resource schema type is %T, want an object", sch.Type().TerraformType(context.Background()))
	}
	values := map[string]tftypes.Value{}
	for name, attrType := range object.AttributeTypes {
		v, given := attrs[name]
		if !given {
			values[name] = tftypes.NewValue(attrType, nil)
			continue
		}
		switch want := v.(type) {
		case tftypes.Value:
			values[name] = want
		case string:
			values[name] = tftypes.NewValue(attrType, want)
		case int64:
			values[name] = tftypes.NewValue(attrType, want)
		case bool:
			values[name] = tftypes.NewValue(attrType, want)
		default:
			t.Fatalf("attribute %s: unsupported test value %T", name, v)
		}
	}
	return tftypes.NewValue(object, values)
}

// configure points a resource at the client, as the framework's Configure
// does: the client lands in the resource's embedded baseResource, which the
// resource's own Configure fills from the provider data.
func configure(t *testing.T, r resource.Resource, c client.Client) {
	t.Helper()
	resp := &resource.ConfigureResponse{}
	r.(resource.ResourceWithConfigure).Configure(
		context.Background(), resource.ConfigureRequest{ProviderData: c}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("configure resource: %s", resp.Diagnostics)
	}
}

// runCreate runs one resource Create: configuration and plan hold attrs, the
// way a plan resolved for apply holds them.
func runCreate(t *testing.T, r resource.Resource, sch schema.Schema, attrs map[string]any) tfsdk.State {
	t.Helper()
	raw := objectWith(t, sch, attrs)
	req := resource.CreateRequest{
		Config: tfsdk.Config{Schema: sch, Raw: raw},
		Plan:   tfsdk.Plan{Schema: sch, Raw: raw},
	}
	resp := &resource.CreateResponse{State: tfsdk.State{Schema: sch, Raw: raw}}
	r.Create(context.Background(), req, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("create: %s", resp.Diagnostics)
	}
	return resp.State
}

// runRead runs one resource Read over the given state.
func runRead(t *testing.T, r resource.Resource, sch schema.Schema, st tfsdk.State) tfsdk.State {
	t.Helper()
	req := resource.ReadRequest{State: st}
	resp := &resource.ReadResponse{State: st}
	r.Read(context.Background(), req, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("read: %s", resp.Diagnostics)
	}
	return resp.State
}

// runUpdate runs one resource Update: the state is what a prior apply held,
// the plan what the changed configuration resolved to.
func runUpdate(t *testing.T, r resource.Resource, sch schema.Schema, st tfsdk.State, planAttrs map[string]any) tfsdk.State {
	t.Helper()
	plan := objectWith(t, sch, planAttrs)
	req := resource.UpdateRequest{
		Config: tfsdk.Config{Schema: sch, Raw: plan},
		Plan:   tfsdk.Plan{Schema: sch, Raw: plan},
		State:  st,
	}
	resp := &resource.UpdateResponse{State: tfsdk.State{Schema: sch, Raw: st.Raw}}
	r.Update(context.Background(), req, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("update: %s", resp.Diagnostics)
	}
	return resp.State
}

// runDelete runs one resource Delete over the given state.
func runDelete(t *testing.T, r resource.Resource, sch schema.Schema, st tfsdk.State) {
	t.Helper()
	req := resource.DeleteRequest{State: st}
	resp := &resource.DeleteResponse{}
	r.Delete(context.Background(), req, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("delete: %s", resp.Diagnostics)
	}
}

// runImport runs one resource ImportState, the way the framework's server
// does: the response starts from a null state of the resource's schema.
func runImport(t *testing.T, r resource.Resource, sch schema.Schema, id string) tfsdk.State {
	t.Helper()
	imp, ok := r.(resource.ResourceWithImportState)
	if !ok {
		t.Fatalf("%T does not import", r)
	}
	resp := &resource.ImportStateResponse{
		State: tfsdk.State{Schema: sch, Raw: tftypes.NewValue(sch.Type().TerraformType(context.Background()), nil)},
	}
	imp.ImportState(context.Background(), resource.ImportStateRequest{ID: id}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("import %q: %s", id, resp.Diagnostics)
	}
	return resp.State
}

// rawAttr reads one attribute of a state into a plain Go value; null reads
// as the zero value.
func rawAttr(t *testing.T, st tfsdk.State, name string, target any) {
	t.Helper()
	diags := st.GetAttribute(context.Background(), path.Root(name), target)
	if diags.HasError() {
		t.Fatalf("read %s from state: %s", name, diags)
	}
}

// attrString reads a string attribute; null reads as "".
func attrString(t *testing.T, st tfsdk.State, name string) string {
	t.Helper()
	var out *string
	rawAttr(t, st, name, &out)
	if out == nil {
		return ""
	}
	return *out
}

// attrInt64 reads a number attribute; null reads as 0.
func attrInt64(t *testing.T, st tfsdk.State, name string) int64 {
	t.Helper()
	var out *int64
	rawAttr(t, st, name, &out)
	if out == nil {
		return 0
	}
	return *out
}

// attrBool reads a bool attribute; null reads as false.
func attrBool(t *testing.T, st tfsdk.State, name string) bool {
	t.Helper()
	var out *bool
	rawAttr(t, st, name, &out)
	if out == nil {
		return false
	}
	return *out
}

// attrEmptyMap reports whether a map attribute is an explicitly empty map
// (present, but holding nothing), as opposed to null.
func attrEmptyMap(t *testing.T, st tfsdk.State, name string) bool {
	t.Helper()
	var out map[string]string
	rawAttr(t, st, name, &out)
	return out != nil && len(out) == 0
}

// stringMap builds a labels-style map value.
func stringMap(t *testing.T, sch schema.Schema, name string, in map[string]string) tftypes.Value {
	t.Helper()
	elem := map[string]tftypes.Value{}
	for k, v := range in {
		elem[k] = tftypes.NewValue(tftypes.String, v)
	}
	return tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, elem)
}

// tagsList builds a tags-style list value.
func tagsList(vals ...string) tftypes.Value {
	elem := make([]tftypes.Value, 0, len(vals))
	for _, v := range vals {
		elem = append(elem, tftypes.NewValue(tftypes.String, v))
	}
	return tftypes.NewValue(tftypes.List{ElementType: tftypes.String}, elem)
}

func TestIntegrationNetworkLifecycle(t *testing.T) {
	f, c := newFakeCluster(t)
	r := NewNetworkResource()
	configure(t, r, c)
	sch := schemaOf(t, r)

	st := runCreate(t, r, sch, map[string]any{
		"name":   "web",
		"range":  "10.30.0.0/24",
		"labels": stringMap(t, sch, "labels", map[string]string{"env": "test"}),
		"tags":   tagsList("a"),
	})
	id := attrString(t, st, "id")
	if !strings.HasPrefix(id, "net_") {
		t.Fatalf("create network: id %q does not look like a network id", id)
	}
	if got := attrString(t, st, "range"); got != "10.30.0.0/24" {
		t.Fatalf("create network: range = %q, want 10.30.0.0/24", got)
	}
	if got := attrString(t, st, "name"); got != "web" {
		t.Fatalf("create network: name = %q, want web", got)
	}
	if n := f.network(id); n == nil || n.GetId() != id {
		t.Fatalf("create network: the cluster does not hold %s", id)
	}

	st = runRead(t, r, sch, st)
	if attrString(t, st, "id") != id {
		t.Fatalf("read network: id = %q, want %q", attrString(t, st, "id"), id)
	}

	// An update that renames the network and clears its labels: the cluster
	// drops them, and state holds the explicitly empty map, not null.
	st = runUpdate(t, r, sch, st, map[string]any{
		"id":     id,
		"name":   "web2",
		"range":  "10.30.0.0/24",
		"labels": stringMap(t, sch, "labels", nil),
		"tags":   tagsList("a"),
	})
	if got := attrString(t, st, "name"); got != "web2" {
		t.Fatalf("update network: name = %q, want web2", got)
	}
	if !attrEmptyMap(t, st, "labels") {
		t.Fatalf("update network: labels is not an explicitly empty map")
	}
	if n := f.network(id); n == nil || len(n.GetLabels()) != 0 {
		t.Fatalf("update network: the cluster still holds labels %v", n.GetLabels())
	}

	runDelete(t, r, sch, st)
	if f.network(id) != nil {
		t.Fatalf("delete network: the cluster still holds %s", id)
	}

	// A read of a network deleted out of band takes it out of state.
	st = runRead(t, r, sch, st)
	if !st.Raw.IsNull() {
		t.Fatalf("read of a gone network left state %v, want null", st.Raw)
	}

	// Import by id and by name both land the id in state.
	st = runCreate(t, r, sch, map[string]any{"name": "web", "range": "10.31.0.0/24"})
	id = attrString(t, st, "id")
	for _, target := range []string{id, "web"} {
		imported := runImport(t, r, sch, target)
		if got := attrString(t, imported, "id"); got != id {
			t.Fatalf("import network by %q: id = %q, want %q", target, got, id)
		}
	}
}

// A create whose configuration omitted the range must not write an unknown
// into state. The cluster answers no range (0.1.29 picks addresses net by
// net, so its create reply names none — the reply ran through the prior
// copy before, and the create plan's range is the Computed attribute's
// unknown: copying it failed the apply with "provider still indicated an
// unknown value"). State reads null instead, which UseStateForUnknown then
// holds until a read-back fills it.
func TestIntegrationNetworkCreateUnknownRangeStaysNull(t *testing.T) {
	f, c := newFakeCluster(t)
	r := NewNetworkResource()
	configure(t, r, c)
	sch := schemaOf(t, r)

	st := runCreate(t, r, sch, map[string]any{"name": "picked"})
	id := attrString(t, st, "id")
	if f.network(id) == nil {
		t.Fatalf("create network: the cluster does not hold %s", id)
	}
	var rangeVal types.String
	rawAttr(t, st, "range", &rangeVal)
	if rangeVal.IsUnknown() {
		t.Fatalf("create with a cluster-picked range wrote unknown to state: %v", rangeVal)
	}
	if !rangeVal.IsNull() {
		t.Fatalf("create with a cluster-picked range wrote %q to state, want null", rangeVal.ValueString())
	}

	// A later read of a network the cluster now reports a range for fills
	// state; the null in the meantime must not have become a diff source.
	f.mu.Lock()
	picked := "10.70.0.0/24"
	f.networks[id].Range = &picked
	f.mu.Unlock()
	st = runRead(t, r, sch, st)
	if v := attrString(t, st, "range"); v != picked {
		t.Fatalf("read network: range = %q, want %q", v, picked)
	}
}

// The prior-range copy keeps working for a network the state names a range
// for and a fresh reply that omits it: update must carry the known prior,
// not null it.
func TestIntegrationNetworkUpdateCarriesKnownPriorRange(t *testing.T) {
	f, c := newFakeCluster(t)
	r := NewNetworkResource()
	configure(t, r, c)
	sch := schemaOf(t, r)

	st := runCreate(t, r, sch, map[string]any{"name": "web", "range": "10.32.0.0/24"})
	id := attrString(t, st, "id")
	// The cluster forgets the range (a 0.1.29-shaped reply) but state holds it.
	f.mu.Lock()
	f.networks[id].Range = nil
	f.mu.Unlock()

	st = runUpdate(t, r, sch, st, map[string]any{"id": id, "name": "web2", "range": "10.32.0.0/24"})
	if v := attrString(t, st, "range"); v != "10.32.0.0/24" {
		t.Fatalf("update network: range = %q, want the known prior 10.32.0.0/24", v)
	}
}

func TestIntegrationDiskLifecycle(t *testing.T) {
	f, c := newFakeCluster(t)
	r := NewDiskResource()
	configure(t, r, c)
	sch := schemaOf(t, r)

	st := runCreate(t, r, sch, map[string]any{
		"name":       "data",
		"size_bytes": int64(1 << 30),
	})
	id := attrString(t, st, "id")
	if !strings.HasPrefix(id, "dsk_") {
		t.Fatalf("create disk: id %q does not look like a disk id", id)
	}
	if got := attrInt64(t, st, "size_bytes"); got != 1<<30 {
		t.Fatalf("create disk: size_bytes = %d, want %d", got, int64(1<<30))
	}
	if !attrBool(t, st, "ready") {
		t.Fatal("create disk: ready = false, want true (create waits for ready)")
	}
	if got := attrString(t, st, "architecture"); got != "x86_64" {
		t.Fatalf("create disk: architecture = %q, want x86_64", got)
	}
	if d := f.disk(id); d == nil || d.GetSize() != 1<<30 {
		t.Fatalf("create disk: the cluster does not hold %s at %d bytes", id, int64(1<<30))
	}

	st = runRead(t, r, sch, st)
	if attrString(t, st, "id") != id {
		t.Fatalf("read disk: id = %q, want %q", attrString(t, st, "id"), id)
	}

	// Grow it and pin it: the update grows on the cluster and pins it there.
	st = runUpdate(t, r, sch, st, map[string]any{
		"id":         id,
		"name":       "data",
		"size_bytes": int64(2 << 30),
		"pinned":     true,
	})
	if got := attrInt64(t, st, "size_bytes"); got != 2<<30 {
		t.Fatalf("update disk: size_bytes = %d, want %d", got, int64(2<<30))
	}
	if !attrBool(t, st, "pinned") {
		t.Fatal("update disk: pinned = false, want true")
	}
	d := f.disk(id)
	if d == nil || d.GetSize() != 2<<30 || d.GetPinned() == nil {
		t.Fatalf("update disk: the cluster holds %v, want %d bytes pinned", d, int64(2<<30))
	}

	runDelete(t, r, sch, st)
	if f.disk(id) != nil {
		t.Fatalf("delete disk: the cluster still holds %s", id)
	}

	st = runRead(t, r, sch, st)
	if !st.Raw.IsNull() {
		t.Fatalf("read of a gone disk left state %v, want null", st.Raw)
	}

	st = runCreate(t, r, sch, map[string]any{"name": "data", "size_bytes": int64(1 << 30)})
	id = attrString(t, st, "id")
	for _, target := range []string{id, "data"} {
		imported := runImport(t, r, sch, target)
		if got := attrString(t, imported, "id"); got != id {
			t.Fatalf("import disk by %q: id = %q, want %q", target, got, id)
		}
	}
}

func TestIntegrationMachineLifecycle(t *testing.T) {
	f, c := newFakeCluster(t)
	// The boot disk the machine starts from exists before the machine does.
	f.seedDisk(&machinepb.Disk{Id: "dsk_boot", Name: "base", Ready: true})

	r := NewMachineResource()
	configure(t, r, c)
	sch := schemaOf(t, r)

	// A machine is created wanted running, so create waits for it to run:
	// the fake lands the phase at once and the wait returns on its first get.
	st := runCreate(t, r, sch, map[string]any{
		"name":         "app",
		"disk_id":      "dsk_boot",
		"running":      true,
		"egress_all":   true,
		"cpus":         int64(1),
		"memory_bytes": int64(1 << 30),
	})
	id := attrString(t, st, "id")
	if !strings.HasPrefix(id, "mch_") {
		t.Fatalf("create machine: id %q does not look like a machine id", id)
	}
	if got := attrString(t, st, "phase"); got != "running" {
		t.Fatalf("create machine: phase = %q, want running", got)
	}
	if !attrBool(t, st, "running") {
		t.Fatal("create machine: running = false, want true")
	}
	if got := attrString(t, st, "kind"); got != "oci" {
		t.Fatalf("create machine: kind = %q, want oci", got)
	}
	if got := attrInt64(t, st, "cpus"); got != 1 {
		t.Fatalf("create machine: cpus = %d, want 1", got)
	}
	m := f.machine(id)
	if m == nil || m.GetPhase() != machinepb.Phase_PHASE_RUNNING {
		t.Fatalf("create machine: the cluster holds %v, want a running machine", m)
	}

	for _, target := range []string{id, "app"} {
		imported := runImport(t, r, sch, target)
		if got := attrString(t, imported, "id"); got != id {
			t.Fatalf("import machine by %q: id = %q, want %q", target, got, id)
		}
	}

	// Rename it and resize it in place: cpus and memory land on the cluster.
	st = runUpdate(t, r, sch, st, map[string]any{
		"id":           id,
		"name":         "app2",
		"disk_id":      "dsk_boot",
		"running":      true,
		"egress_all":   true,
		"cpus":         int64(2),
		"memory_bytes": int64(2 << 30),
	})
	if got := attrString(t, st, "name"); got != "app2" {
		t.Fatalf("update machine: name = %q, want app2", got)
	}
	if got := attrInt64(t, st, "cpus"); got != 2 {
		t.Fatalf("update machine: cpus = %d, want 2", got)
	}
	m = f.machine(id)
	if m == nil || m.GetShape().GetCpus() != 2 || m.GetShape().GetMemory() != 2<<30 {
		t.Fatalf("update machine: the cluster holds %v, want 2 cpus and %d bytes", m, int64(2<<30))
	}

	st = runRead(t, r, sch, st)
	if attrString(t, st, "id") != id || attrString(t, st, "phase") != "running" {
		t.Fatalf("read machine: id = %q phase = %q, want %q running",
			attrString(t, st, "id"), attrString(t, st, "phase"), id)
	}

	// A read of a machine deleted out of band takes it out of state.
	f.drop(id)
	st = runRead(t, r, sch, st)
	if !st.Raw.IsNull() {
		t.Fatalf("read of a gone machine left state %v, want null", st.Raw)
	}

	// Delete stops the running machine first, then removes it; removing an
	// already-gone one is not an error.
	st = runCreate(t, r, sch, map[string]any{
		"name": "app", "disk_id": "dsk_boot", "running": true,
		"egress_all": true, "cpus": int64(1), "memory_bytes": int64(1 << 30),
	})
	id = attrString(t, st, "id")
	runDelete(t, r, sch, st)
	if f.machine(id) != nil {
		t.Fatalf("delete machine: the cluster still holds %s", id)
	}
	runDelete(t, r, sch, st)
}
