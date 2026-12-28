package provider

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	datasourceschema "github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

// datasourceSchema is the schema a data source's Schema method fills.
type datasourceSchema = datasourceschema.Schema

// configureDataSource points a data source at the client, as the framework's
// Configure does: the client lands in the data source's embedded
// baseDataSource.
func configureDataSource(t *testing.T, d datasource.DataSource, c client.Client) {
	t.Helper()
	resp := &datasource.ConfigureResponse{}
	d.(datasource.DataSourceWithConfigure).Configure(
		context.Background(), datasource.ConfigureRequest{ProviderData: c}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("configure data source: %s", resp.Diagnostics)
	}
}

// objectWithDataSource builds the data source's object value holding the
// model's id/name and leaving every other attribute null, the way a bare
// id-only configuration plans.
func objectWithDataSource(t *testing.T, sch datasourceSchema, cfg any) tftypes.Value {
	t.Helper()
	objType := sch.Type().TerraformType(context.Background()).(tftypes.Object)
	values := map[string]tftypes.Value{}
	for name, attrType := range objType.AttributeTypes {
		values[name] = tftypes.NewValue(attrType, nil)
	}
	switch want := cfg.(type) {
	case hostDataSourceModel:
		values["id"] = tftypes.NewValue(objType.AttributeTypes["id"], want.ID.ValueString())
		if !want.LookupName.IsNull() {
			values["name"] = tftypes.NewValue(objType.AttributeTypes["name"], want.LookupName.ValueString())
		}
	case publicPortDataSourceModel:
		values["id"] = tftypes.NewValue(objType.AttributeTypes["id"], want.ID.ValueString())
		if !want.LookupName.IsNull() {
			values["name"] = tftypes.NewValue(objType.AttributeTypes["name"], want.LookupName.ValueString())
		}
	case machineDataSourceModel:
		values["id"] = tftypes.NewValue(objType.AttributeTypes["id"], want.ID.ValueString())
		if !want.LookupName.IsNull() {
			values["name"] = tftypes.NewValue(objType.AttributeTypes["name"], want.LookupName.ValueString())
		}
	case diskDataSourceModel:
		values["id"] = tftypes.NewValue(objType.AttributeTypes["id"], want.ID.ValueString())
		if !want.LookupName.IsNull() {
			values["name"] = tftypes.NewValue(objType.AttributeTypes["name"], want.LookupName.ValueString())
		}
	case pointDataSourceModel:
		values["id"] = tftypes.NewValue(objType.AttributeTypes["id"], want.ID.ValueString())
		if !want.LookupName.IsNull() {
			values["name"] = tftypes.NewValue(objType.AttributeTypes["name"], want.LookupName.ValueString())
		}
	default:
		t.Fatalf("unsupported data source config %T", cfg)
	}
	return tftypes.NewValue(objType, values)
}

func TestLookupMatching(t *testing.T) {
	if _, err := lookupMatching(types.StringNull(), types.StringNull()); err == nil {
		t.Fatal("expected an error when neither id nor name is set")
	}
	if _, err := lookupMatching(types.StringValue("mch_1"), types.StringValue("web")); err == nil {
		t.Fatal("expected an error when both id and name are set")
	}
	if m, err := lookupMatching(types.StringValue("mch_1"), types.StringNull()); err != nil || m != nil {
		t.Fatalf("id lookup = %v, %v; want nil, nil", m, err)
	}
	m, err := lookupMatching(types.StringNull(), types.StringValue("web"))
	if err != nil || m == nil || m.Name != "web" {
		t.Fatalf("name lookup = %v, %v; want name web", m, err)
	}
}

func TestOneMatch(t *testing.T) {
	type item struct{ id, name string }
	idOf := func(v item) string { return v.id }
	nameOf := func(v item) string { return v.name }
	if _, err := oneMatch([]item{}, "machine", `name "web"`, idOf, nameOf); err == nil || !strings.Contains(err.Error(), "no machine") {
		t.Fatalf("empty list error = %v", err)
	}
	got, err := oneMatch([]item{{"mch_1", "web"}}, "machine", `name "web"`, idOf, nameOf)
	if err != nil || got.id != "mch_1" {
		t.Fatalf("one match = %+v, %v", got, err)
	}
	if _, err := oneMatch([]item{{"mch_1", "web"}, {"mch_2", "web"}}, "machine", `name "web"`, idOf, nameOf); err == nil || !strings.Contains(err.Error(), "use id") {
		t.Fatalf("duplicate match error = %v", err)
	}
}

// lookupByName is lookup with only the name path exercised; it returns the
// error lookup itself produced, which callers wrap in "Read <kind> failed".
func lookupByName[T any](t *testing.T, list func(context.Context, *client.Matching) ([]T, error),
	kind string, idOf, nameOf func(T) string) (T, *diag.Diagnostics, error) {
	t.Helper()
	var diags diag.Diagnostics
	got, err := lookup(context.Background(), nil, types.StringNull(), types.StringValue("web"),
		func(context.Context, string) (T, error) {
			var zero T
			return zero, errors.New("get must not be called on a name lookup")
		},
		list, kind, idOf, nameOf, &diags)
	return got, &diags, err
}

type looseNameItem struct{ id, name string }

// looseNameList is a server whose name filter matches loosely (a prefix):
// asking for "web" answers "web", "web-2" and "webby".
func looseNameList(_ context.Context, m *client.Matching) ([]looseNameItem, error) {
	want := m.Name
	all := []looseNameItem{{"mch_1", "web"}, {"mch_2", "web-2"}, {"mch_3", "webby"}}
	var out []looseNameItem
	for _, it := range all {
		if strings.HasPrefix(it.name, want) {
			out = append(out, it)
		}
	}
	return out, nil
}

// The data-source name lookup re-checks the listed items' names like import
// does, so a loosely-matching server filter never returns a differently
// named object and an ambiguous exact name still says "use id".
func TestLookupExactName(t *testing.T) {
	idOf := func(v looseNameItem) string { return v.id }
	nameOf := func(v looseNameItem) string { return v.name }

	got, diags, err := lookupByName(t, looseNameList, "machine", idOf, nameOf)
	if diags.HasError() || err != nil {
		t.Fatalf("exact-name lookup failed: %s %v", diags, err)
	}
	if got.id != "mch_1" || got.name != "web" {
		t.Fatalf("got %+v, want the exact web machine", got)
	}

	_, diags, err = lookupByName(t, func(ctx context.Context, m *client.Matching) ([]looseNameItem, error) {
		return []looseNameItem{{"mch_1", "web"}}, nil
	}, "machine", idOf, nameOf)
	if diags.HasError() || err != nil {
		t.Fatalf("single exact match failed: %s %v", diags, err)
	}

	_, diags, err = lookupByName(t, func(ctx context.Context, m *client.Matching) ([]looseNameItem, error) {
		return []looseNameItem{{"mch_1", "web"}, {"mch_4", "web"}}, nil
	}, "machine", idOf, nameOf)
	if err == nil || !strings.Contains(err.Error(), "use id") {
		t.Fatalf("error = %v, want the ambiguity error", err)
	}

	_, diags, err = lookupByName(t, func(ctx context.Context, m *client.Matching) ([]looseNameItem, error) {
		return []looseNameItem{{"mch_2", "web-2"}}, nil
	}, "machine", idOf, nameOf)
	if err == nil || !strings.Contains(err.Error(), "no machine matches") {
		t.Fatalf("error = %v, want the no-exact-match error", err)
	}
}

// hostPortStub answers the reads the host and public-port data sources
// make: GetHost/GetPort by id, ListHosts/ListPorts by name. Anything else
// reaching it is a bug the nil dereference or zero result catches.
type hostPortStub struct {
	client.Client
	host      *client.Host
	port      *client.PublicPort
	hosts     []*client.Host
	ports     []*client.PublicPort
	listHosts func(*client.Matching) ([]*client.Host, error)
	listPorts func(*client.Matching) ([]*client.PublicPort, error)
	hostErr   error
	portErr   error
}

func (s *hostPortStub) GetHost(context.Context, string) (*client.Host, error) {
	return s.host, s.hostErr
}

func (s *hostPortStub) GetPort(context.Context, string) (*client.PublicPort, error) {
	return s.port, s.portErr
}

func (s *hostPortStub) ListHosts(_ context.Context, m *client.Matching) ([]*client.Host, error) {
	if s.listHosts != nil {
		return s.listHosts(m)
	}
	return s.hosts, nil
}

func (s *hostPortStub) ListPorts(_ context.Context, m *client.Matching) ([]*client.PublicPort, error) {
	if s.listPorts != nil {
		return s.listPorts(m)
	}
	return s.ports, nil
}

func readHostDataSource(t *testing.T, c client.Client, cfg hostDataSourceModel) (hostDataSourceModel, diag.Diagnostics) {
	t.Helper()
	ctx := context.Background()
	d := &hostDataSource{}
	resp := &datasource.SchemaResponse{}
	d.Schema(ctx, datasource.SchemaRequest{}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("host data source schema: %s", resp.Diagnostics)
	}
	sch := resp.Schema
	configureDataSource(t, d, c)
	raw := objectWithDataSource(t, sch, cfg)
	config := tfsdk.Config{Schema: sch, Raw: raw}
	out := &datasource.ReadResponse{State: tfsdk.State{Schema: sch, Raw: raw}}
	d.Read(ctx, datasource.ReadRequest{Config: config}, out)
	var got hostDataSourceModel
	if !out.Diagnostics.HasError() {
		if diags := out.State.Get(ctx, &got); diags.HasError() {
			t.Fatalf("host state: %v", diags)
		}
	}
	return got, out.Diagnostics
}

func readPublicPortDataSource(t *testing.T, c client.Client, cfg publicPortDataSourceModel) (publicPortDataSourceModel, diag.Diagnostics) {
	t.Helper()
	ctx := context.Background()
	d := &publicPortDataSource{}
	resp := &datasource.SchemaResponse{}
	d.Schema(ctx, datasource.SchemaRequest{}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("public port data source schema: %s", resp.Diagnostics)
	}
	sch := resp.Schema
	configureDataSource(t, d, c)
	raw := objectWithDataSource(t, sch, cfg)
	config := tfsdk.Config{Schema: sch, Raw: raw}
	out := &datasource.ReadResponse{State: tfsdk.State{Schema: sch, Raw: raw}}
	d.Read(ctx, datasource.ReadRequest{Config: config}, out)
	var got publicPortDataSourceModel
	if !out.Diagnostics.HasError() {
		if diags := out.State.Get(ctx, &got); diags.HasError() {
			t.Fatalf("public port state: %v", diags)
		}
	}
	return got, out.Diagnostics
}

// machineStub answers GetMachine, the one read the machine data source
// makes. Anything else reaching it is a bug the nil result catches.
type machineStub struct {
	client.Client
	machine *client.Machine
}

func (s *machineStub) GetMachine(context.Context, string) (*client.Machine, error) {
	return s.machine, nil
}

func readMachineDataSource(t *testing.T, c client.Client, cfg machineDataSourceModel) (machineDataSourceModel, diag.Diagnostics) {
	t.Helper()
	ctx := context.Background()
	d := &machineDataSource{}
	resp := &datasource.SchemaResponse{}
	d.Schema(ctx, datasource.SchemaRequest{}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("machine data source schema: %s", resp.Diagnostics)
	}
	sch := resp.Schema
	configureDataSource(t, d, c)
	raw := objectWithDataSource(t, sch, cfg)
	config := tfsdk.Config{Schema: sch, Raw: raw}
	out := &datasource.ReadResponse{State: tfsdk.State{Schema: sch, Raw: raw}}
	d.Read(ctx, datasource.ReadRequest{Config: config}, out)
	var got machineDataSourceModel
	if !out.Diagnostics.HasError() {
		if diags := out.State.Get(ctx, &got); diags.HasError() {
			t.Fatalf("machine state: %v", diags)
		}
	}
	return got, out.Diagnostics
}

func TestHostDataSourceReadsByID(t *testing.T) {
	stub := &hostPortStub{host: &client.Host{
		ID: "hst_0123456789abcdef0123", Name: "app", Hostname: "app.example.com",
		Mode: "http", MachineID: "mch_0123456789abcdef0123", Port: 8080,
		Ready: true, Resolves: true, Wakes: true, Labels: map[string]string{"env": "prod"},
	}}
	got, diags := readHostDataSource(t, stub, hostDataSourceModel{
		ID: types.StringValue("hst_0123456789abcdef0123"),
	})
	if diags.HasError() {
		t.Fatalf("host data source read: %s", diags)
	}
	if got.Hostname.ValueString() != "app.example.com" || got.Mode.ValueString() != "http" ||
		got.MachineID.ValueString() != "mch_0123456789abcdef0123" ||
		got.Port.ValueInt64() != 8080 || !got.Ready.ValueBool() || !got.Resolves.ValueBool() || !got.Wakes.ValueBool() {
		t.Fatalf("host read = %+v", got)
	}
	if got.Labels.IsNull() || got.LookupName.ValueString() != "app" {
		t.Fatalf("host read labels/name = %+v", got)
	}
}

func TestHostDataSourceDetachedMachineIsNull(t *testing.T) {
	stub := &hostPortStub{host: &client.Host{
		ID: "hst_0123456789abcdef0123", Name: "app", Hostname: "app.example.com", Mode: "http",
	}}
	got, diags := readHostDataSource(t, stub, hostDataSourceModel{
		ID: types.StringValue("hst_0123456789abcdef0123"),
	})
	if diags.HasError() {
		t.Fatalf("host data source read: %s", diags)
	}
	if !got.MachineID.IsNull() {
		t.Fatalf("detached host machine_id = %v, want null", got.MachineID)
	}
}

func TestHostDataSourceLookupError(t *testing.T) {
	stub := &hostPortStub{hostErr: errors.New("boom")}
	_, diags := readHostDataSource(t, stub, hostDataSourceModel{
		ID: types.StringValue("hst_0123456789abcdef0123"),
	})
	if !diags.HasError() || !strings.Contains(diags.Errors()[0].Summary(), "Read host failed") {
		t.Fatalf("host lookup error = %v", diags)
	}
}

func TestPublicPortDataSourceReadsByID(t *testing.T) {
	stub := &hostPortStub{port: &client.PublicPort{
		ID: "prt_0123456789abcdef0123", Name: "web", Range: "ports", Address: "203.0.113.7",
		Port: 8080, Protocol: "tcp", From: []string{"203.0.113.0/24"},
		Target: &client.PortTarget{MachineID: "mch_0123456789abcdef0123", Net: "net0", Port: 80},
		Labels: map[string]string{"service": "web"},
	}}
	got, diags := readPublicPortDataSource(t, stub, publicPortDataSourceModel{
		ID: types.StringValue("prt_0123456789abcdef0123"),
	})
	if diags.HasError() {
		t.Fatalf("public port data source read: %s", diags)
	}
	if got.Range.ValueString() != "ports" || got.Address.ValueString() != "203.0.113.7" ||
		got.Port.ValueInt64() != 8080 || got.Protocol.ValueString() != "tcp" ||
		got.MachineID.ValueString() != "mch_0123456789abcdef0123" ||
		got.Net.ValueString() != "net0" || got.TargetPort.ValueInt64() != 80 {
		t.Fatalf("public port read = %+v", got)
	}
	if got.From.IsNull() || got.Labels.IsNull() || got.LookupName.ValueString() != "web" {
		t.Fatalf("public port read from/labels/name = %+v", got)
	}
}

func TestPublicPortDataSourceTargetless(t *testing.T) {
	stub := &hostPortStub{port: &client.PublicPort{
		ID: "prt_0123456789abcdef0123", Name: "web", Range: "ports", Port: 8080, Protocol: "udp",
	}}
	got, diags := readPublicPortDataSource(t, stub, publicPortDataSourceModel{
		ID: types.StringValue("prt_0123456789abcdef0123"),
	})
	if diags.HasError() {
		t.Fatalf("public port data source read: %s", diags)
	}
	if !got.MachineID.IsNull() || !got.Net.IsNull() || !got.TargetPort.IsNull() {
		t.Fatalf("targetless port = %+v, want null machine_id/net/target_port", got)
	}
}

func TestPublicPortDataSourceLookupError(t *testing.T) {
	stub := &hostPortStub{portErr: errors.New("boom")}
	_, diags := readPublicPortDataSource(t, stub, publicPortDataSourceModel{
		ID: types.StringValue("prt_0123456789abcdef0123"),
	})
	if !diags.HasError() || !strings.Contains(diags.Errors()[0].Summary(), "Read public port failed") {
		t.Fatalf("public port lookup error = %v", diags)
	}
}

// A by-name config must go through ListHosts with the configured name, not
// GetHost with it: the name lookup is a list-and-filter, and only an
// unambiguous single match resolves.
func TestHostDataSourceReadsByName(t *testing.T) {
	var got *client.Matching
	stub := &hostPortStub{
		listHosts: func(m *client.Matching) ([]*client.Host, error) {
			got = m
			return []*client.Host{{
				ID: "hst_0123456789abcdef0123", Name: "app", Hostname: "app.example.com",
				Mode: "http", MachineID: "mch_0123456789abcdef0123", Port: 8080,
			}}, nil
		},
	}
	cfg := hostDataSourceModel{LookupName: types.StringValue("app")}
	_, diags := readHostDataSource(t, stub, cfg)
	if diags.HasError() {
		t.Fatalf("host data source read by name: %s", diags)
	}
	if got == nil {
		t.Fatal("by-name read never called ListHosts")
	}
	if got.Name != "app" {
		t.Fatalf("ListHosts matching = %+v, want name app", got)
	}
}

func TestHostDataSourceByNameAmbiguousOrMissingFails(t *testing.T) {
	two := []*client.Host{
		{ID: "hst_0123456789abcdef0123", Name: "app", Hostname: "a.example.com"},
		{ID: "hst_0000000000000000000123", Name: "app", Hostname: "b.example.com"},
	}
	t.Run("duplicate", func(t *testing.T) {
		stub := &hostPortStub{hosts: two}
		_, diags := readHostDataSource(t, stub, hostDataSourceModel{
			LookupName: types.StringValue("app"),
		})
		if !diags.HasError() || !strings.Contains(diags.Errors()[0].Detail(), "use id") {
			t.Fatalf("duplicate-name read = %v, want the ask-for-id error", diags)
		}
	})
	t.Run("missing", func(t *testing.T) {
		stub := &hostPortStub{hosts: nil}
		_, diags := readHostDataSource(t, stub, hostDataSourceModel{
			LookupName: types.StringValue("app"),
		})
		if !diags.HasError() || !strings.Contains(diags.Errors()[0].Summary(), "Read host failed") ||
			!strings.Contains(diags.Errors()[0].Detail(), `no host matches name "app"`) {
			t.Fatalf("missing-name read = %v, want the no-match error", diags)
		}
	})
}

// The port data source's by-name read: ListPorts with the configured name,
// and the single match read back into state.
func TestPublicPortDataSourceReadsByName(t *testing.T) {
	var got *client.Matching
	stub := &hostPortStub{
		listPorts: func(m *client.Matching) ([]*client.PublicPort, error) {
			got = m
			return []*client.PublicPort{{
				ID: "prt_0123456789abcdef0123", Name: "web", Range: "ports",
				Address: "203.0.113.7", Port: 8080, Protocol: "tcp",
				Target: &client.PortTarget{MachineID: "mch_0123456789abcdef0123", Net: "net0", Port: 80},
			}}, nil
		},
	}
	gotPort, diags := readPublicPortDataSource(t, stub, publicPortDataSourceModel{
		LookupName: types.StringValue("web"),
	})
	if diags.HasError() {
		t.Fatalf("public port data source read by name: %s", diags)
	}
	if got == nil {
		t.Fatal("by-name read never called ListPorts")
	}
	if got.Name != "web" {
		t.Fatalf("ListPorts matching = %+v, want name web", got)
	}
	if gotPort.ID.ValueString() != "prt_0123456789abcdef0123" ||
		gotPort.Address.ValueString() != "203.0.113.7" || gotPort.Port.ValueInt64() != 8080 ||
		gotPort.MachineID.ValueString() != "mch_0123456789abcdef0123" {
		t.Fatalf("public port read by name = %+v", gotPort)
	}
}

func TestPublicPortDataSourceByNameAmbiguousFails(t *testing.T) {
	stub := &hostPortStub{ports: []*client.PublicPort{
		{ID: "prt_0123456789abcdef0123", Name: "web", Range: "ports", Port: 8080, Protocol: "tcp"},
		{ID: "prt_0000000000000000000123", Name: "web", Range: "ports", Port: 9090, Protocol: "tcp"},
	}}
	_, diags := readPublicPortDataSource(t, stub, publicPortDataSourceModel{
		LookupName: types.StringValue("web"),
	})
	if !diags.HasError() || !strings.Contains(diags.Errors()[0].Detail(), "use id") {
		t.Fatalf("duplicate-name read = %v, want the ask-for-id error", diags)
	}
}

// A hibernated machine's from names its memory snapshot ("<machine-id>.<snapshot>"),
// not a fork origin: the data source must not read it as point_id, the way the
// resource's originOf filters it.
func TestMachineDataSourceIgnoresHibernationProvenanceAsPoint(t *testing.T) {
	stub := &machineStub{machine: &client.Machine{
		ID: "mch_0123456789abcdef0123", Name: "web", Phase: "hibernated",
		FromPoint: "mch_0123456789abcdef0123.18f5525cd26d4c90",
	}}
	got, diags := readMachineDataSource(t, stub, machineDataSourceModel{
		ID: types.StringValue("mch_0123456789abcdef0123"),
	})
	if diags.HasError() {
		t.Fatalf("machine data source read: %s", diags)
	}
	if !got.PointID.IsNull() {
		t.Fatalf("point_id = %q, want null: a snapshot id is not a fork origin", got.PointID.ValueString())
	}
}

// A real fork origin that looks like a point ID reads as point_id.
func TestMachineDataSourceReadsForkOrigin(t *testing.T) {
	stub := &machineStub{machine: &client.Machine{
		ID: "mch_0123456789abcdef0123", Name: "fork", Phase: "running",
		FromPoint: "pnt_0123456789abcdef0123",
	}}
	got, diags := readMachineDataSource(t, stub, machineDataSourceModel{
		ID: types.StringValue("mch_0123456789abcdef0123"),
	})
	if diags.HasError() {
		t.Fatalf("machine data source read: %s", diags)
	}
	if got.PointID.ValueString() != "pnt_0123456789abcdef0123" {
		t.Fatalf("point_id = %q, want pnt_0123456789abcdef0123", got.PointID.ValueString())
	}
}

// The host data source reads proxy_protocol back, and a detached host's port
// is null (the API reports 0), matching the detached machine_id.
func TestHostDataSourceDetachedPortNullAndProxyProtocol(t *testing.T) {
	stub := &hostPortStub{host: &client.Host{
		ID: "hst_0123456789abcdef0123", Name: "app", Hostname: "app.example.com",
		Mode: "pass", ProxyProtocol: true,
	}}
	got, diags := readHostDataSource(t, stub, hostDataSourceModel{
		ID: types.StringValue("hst_0123456789abcdef0123"),
	})
	if diags.HasError() {
		t.Fatalf("host data source read: %s", diags)
	}
	if !got.Port.IsNull() {
		t.Fatalf("detached host port = %d, want null", got.Port.ValueInt64())
	}
	if !got.ProxyProtocol.ValueBool() {
		t.Fatalf("proxy_protocol = %v, want true", got.ProxyProtocol)
	}
}

// A pointed host reads its port and proxy_protocol from the API.
func TestHostDataSourceReadsPortAndProxyProtocol(t *testing.T) {
	stub := &hostPortStub{host: &client.Host{
		ID: "hst_0123456789abcdef0123", Name: "app", Hostname: "app.example.com",
		Mode: "http", MachineID: "mch_0123456789abcdef0123", Port: 8080,
		ProxyProtocol: true, Ready: true,
	}}
	got, diags := readHostDataSource(t, stub, hostDataSourceModel{
		ID: types.StringValue("hst_0123456789abcdef0123"),
	})
	if diags.HasError() {
		t.Fatalf("host data source read: %s", diags)
	}
	if got.Port.ValueInt64() != 8080 || !got.ProxyProtocol.ValueBool() {
		t.Fatalf("host read port/proxy_protocol = %d/%v, want 8080/true", got.Port.ValueInt64(), got.ProxyProtocol.ValueBool())
	}
}

// diskStub answers GetDisk, the one read the disk data source makes.
type diskStub struct {
	client.Client
	disk *client.Disk
}

func (s *diskStub) GetDisk(context.Context, string) (*client.Disk, error) {
	return s.disk, nil
}

// pointStub answers GetPoint, the one read the point data source makes.
type pointStub struct {
	client.Client
	point *client.Point
}

func (s *pointStub) GetPoint(context.Context, string) (*client.Point, error) {
	return s.point, nil
}

func readDiskDataSource(t *testing.T, c client.Client, cfg diskDataSourceModel) (diskDataSourceModel, diag.Diagnostics) {
	t.Helper()
	ctx := context.Background()
	d := &diskDataSource{}
	resp := &datasource.SchemaResponse{}
	d.Schema(ctx, datasource.SchemaRequest{}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("disk data source schema: %s", resp.Diagnostics)
	}
	sch := resp.Schema
	configureDataSource(t, d, c)
	raw := objectWithDataSource(t, sch, cfg)
	config := tfsdk.Config{Schema: sch, Raw: raw}
	out := &datasource.ReadResponse{State: tfsdk.State{Schema: sch, Raw: raw}}
	d.Read(ctx, datasource.ReadRequest{Config: config}, out)
	var got diskDataSourceModel
	if !out.Diagnostics.HasError() {
		if diags := out.State.Get(ctx, &got); diags.HasError() {
			t.Fatalf("disk state: %v", diags)
		}
	}
	return got, out.Diagnostics
}

func readPointDataSource(t *testing.T, c client.Client, cfg pointDataSourceModel) (pointDataSourceModel, diag.Diagnostics) {
	t.Helper()
	ctx := context.Background()
	d := &pointDataSource{}
	resp := &datasource.SchemaResponse{}
	d.Schema(ctx, datasource.SchemaRequest{}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("point data source schema: %s", resp.Diagnostics)
	}
	sch := resp.Schema
	configureDataSource(t, d, c)
	raw := objectWithDataSource(t, sch, cfg)
	config := tfsdk.Config{Schema: sch, Raw: raw}
	out := &datasource.ReadResponse{State: tfsdk.State{Schema: sch, Raw: raw}}
	d.Read(ctx, datasource.ReadRequest{Config: config}, out)
	var got pointDataSourceModel
	if !out.Diagnostics.HasError() {
		if diags := out.State.Get(ctx, &got); diags.HasError() {
			t.Fatalf("point state: %v", diags)
		}
	}
	return got, out.Diagnostics
}

// A doubtful disk or point (the API's rules-5 mark, put to no new use by
// rules 13) reads through the data sources; a healthy one reads null.
func TestDiskAndPointDataSourcesReadDoubtful(t *testing.T) {
	stubDisk := &diskStub{disk: &client.Disk{
		ID: "dsk_0123456789abcdef0123", Name: "suspect", Ready: true,
		Doubtful: "a layer it shares names a place in the pool that another layer holds",
	}}
	gotDisk, diags := readDiskDataSource(t, stubDisk, diskDataSourceModel{
		ID: types.StringValue("dsk_0123456789abcdef0123"),
	})
	if diags.HasError() {
		t.Fatalf("disk data source read: %s", diags)
	}
	if gotDisk.Doubtful.ValueString() == "" {
		t.Fatalf("doubtful disk doubtful = %v, want the API's reason", gotDisk.Doubtful)
	}
	healthyDisk := &diskStub{disk: &client.Disk{
		ID: "dsk_0123456789abcdef0123", Name: "fine", Ready: true,
	}}
	gotDisk, diags = readDiskDataSource(t, healthyDisk, diskDataSourceModel{
		ID: types.StringValue("dsk_0123456789abcdef0123"),
	})
	if diags.HasError() {
		t.Fatalf("healthy disk data source read: %s", diags)
	}
	if !gotDisk.Doubtful.IsNull() {
		t.Fatalf("healthy disk doubtful = %q, want null", gotDisk.Doubtful.ValueString())
	}

	stubPoint := &pointStub{point: &client.Point{
		ID: "pnt_0123456789abcdef0123", Name: "suspect", Ready: true,
		Doubtful: "a layer it shares names a place in the pool that another layer holds",
	}}
	gotPoint, diags := readPointDataSource(t, stubPoint, pointDataSourceModel{
		ID: types.StringValue("pnt_0123456789abcdef0123"),
	})
	if diags.HasError() {
		t.Fatalf("point data source read: %s", diags)
	}
	if gotPoint.Doubtful.ValueString() == "" {
		t.Fatalf("doubtful point doubtful = %v, want the API's reason", gotPoint.Doubtful)
	}
	healthyPoint := &pointStub{point: &client.Point{
		ID: "pnt_0123456789abcdef0123", Name: "fine", Ready: true,
	}}
	gotPoint, diags = readPointDataSource(t, healthyPoint, pointDataSourceModel{
		ID: types.StringValue("pnt_0123456789abcdef0123"),
	})
	if diags.HasError() {
		t.Fatalf("healthy point data source read: %s", diags)
	}
	if !gotPoint.Doubtful.IsNull() {
		t.Fatalf("healthy point doubtful = %q, want null", gotPoint.Doubtful.ValueString())
	}
}

func TestProviderRegistersSixDataSources(t *testing.T) {
	p := &virtaxProvider{version: "test"}
	resp := &datasource.MetadataResponse{}
	datasources := p.DataSources(context.Background())
	if len(datasources) != 6 {
		t.Fatalf("provider registers %d data sources, want 6", len(datasources))
	}
	want := map[string]bool{
		"virtax_machine": false, "virtax_network": false, "virtax_disk": false,
		"virtax_point": false, "virtax_host": false, "virtax_public_port": false,
	}
	for _, new := range datasources {
		d := new()
		d.Metadata(context.Background(), datasource.MetadataRequest{ProviderTypeName: "virtax"}, resp)
		if _, ok := want[resp.TypeName]; !ok {
			t.Fatalf("unexpected data source type %q", resp.TypeName)
		}
		want[resp.TypeName] = true
	}
	for name, seen := range want {
		if !seen {
			t.Fatalf("data source %q is not registered", name)
		}
	}
}
