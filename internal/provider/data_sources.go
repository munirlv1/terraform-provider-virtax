package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

type baseDataSource struct {
	client client.Client
}

func (d *baseDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.client = clientOf(req.ProviderData, &resp.Diagnostics)
}

func lookupMatching(id, name types.String) (*client.Matching, error) {
	hasID := !emptyString(id)
	hasName := !emptyString(name)
	if hasID == hasName {
		return nil, fmt.Errorf("give exactly one of id or name")
	}
	if hasID {
		return nil, nil
	}
	return &client.Matching{Name: name.ValueString()}, nil
}

func oneMatch[T any](items []T, kind, query string, idOf func(T) string, nameOf func(T) string) (T, error) {
	var zero T
	if len(items) == 0 {
		return zero, fmt.Errorf("no %s matches %s", kind, query)
	}
	if len(items) > 1 {
		ids := make([]string, 0, len(items))
		for _, item := range items {
			ids = append(ids, idOf(item))
		}
		return zero, fmt.Errorf("more than one %s matches %s (%s); use id", kind, query, fmt.Sprint(ids))
	}
	return items[0], nil
}

// lookup resolves a data source's id-or-name config to exactly one object:
// Get by id, or list by name and take the single exact-name match. The list
// filter's answer is re-checked here like importByNameOrID does, so a server
// whose name filter matched more loosely (a prefix or substring) never
// returns a differently-named object: a missing name is "no match", a
// doubled one is ambiguous. A missing or doubled id/name is reported as
// "Invalid <kind> lookup"; only the API failure is returned, for the caller
// to report as "Read <kind> failed".
func lookup[T any](ctx context.Context, c client.Client, id, name types.String,
	get func(context.Context, string) (T, error),
	list func(context.Context, *client.Matching) ([]T, error),
	kind string, idOf, nameOf func(T) string, diags *diag.Diagnostics) (T, error) {
	var zero T
	matching, err := lookupMatching(id, name)
	if err != nil {
		diags.AddError("Invalid "+kind+" lookup", err.Error())
		return zero, err
	}
	if !emptyString(id) {
		return get(ctx, id.ValueString())
	}
	items, err := list(ctx, matching)
	if err != nil {
		return zero, err
	}
	matches := make([]T, 0, len(items))
	for _, it := range items {
		if nameOf(it) == name.ValueString() {
			matches = append(matches, it)
		}
	}
	return oneMatch(matches, kind, fmt.Sprintf("name %q", name.ValueString()), idOf, nameOf)
}

type machineDataSource struct{ baseDataSource }

type machineDataSourceModel struct {
	ID          types.String `tfsdk:"id"`
	LookupName  types.String `tfsdk:"name"`
	DiskID      types.String `tfsdk:"disk_id"`
	PointID     types.String `tfsdk:"point_id"`
	Kind        types.String `tfsdk:"kind"`
	CPUs        types.Int64  `tfsdk:"cpus"`
	MemoryBytes types.Int64  `tfsdk:"memory_bytes"`
	NetworkID   types.String `tfsdk:"network_id"`
	Phase       types.String `tfsdk:"phase"`
	On          types.String `tfsdk:"on"`
	IPAddress   types.String `tfsdk:"ip_address"`
	Labels      types.Map    `tfsdk:"labels"`
	Tags        types.List   `tfsdk:"tags"`
}

func NewMachineDataSource() datasource.DataSource { return &machineDataSource{} }

func (d *machineDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_machine"
}

func (d *machineDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Look up an existing virtax machine by id or name.",
		Attributes: map[string]schema.Attribute{
			"id":           schema.StringAttribute{Optional: true, Computed: true, Description: "Machine ID. Give this or name."},
			"name":         schema.StringAttribute{Optional: true, Computed: true, Description: "Machine name to match. Give this or id."},
			"disk_id":      schema.StringAttribute{Computed: true},
			"point_id":     schema.StringAttribute{Computed: true},
			"kind":         schema.StringAttribute{Computed: true},
			"cpus":         schema.Int64Attribute{Computed: true},
			"memory_bytes": schema.Int64Attribute{Computed: true},
			"network_id":   schema.StringAttribute{Computed: true},
			"phase":        schema.StringAttribute{Computed: true},
			"on":           schema.StringAttribute{Computed: true},
			"ip_address":   schema.StringAttribute{Computed: true},
			"labels":       schema.MapAttribute{Computed: true, ElementType: types.StringType},
			"tags":         schema.ListAttribute{Computed: true, ElementType: types.StringType},
		},
	}
}

func (d *machineDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var cfg machineDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	m, err := lookup(ctx, d.client, cfg.ID, cfg.LookupName, d.client.GetMachine, d.client.ListMachines,
		"machine", func(v *client.Machine) string { return v.ID }, func(v *client.Machine) string { return v.Name },
		&resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Read machine failed", err.Error())
		return
	}
	out := machineDataSourceModel{
		ID:         types.StringValue(m.ID),
		LookupName: types.StringValue(m.Name),
		DiskID:     optionalString(m.BootDiskID),
		// originOf, not FromPoint raw: a hibernated machine's from names its
		// memory snapshot, not a fork origin, and must not read as point_id.
		PointID:     optionalString(originOf(m)),
		Kind:        types.StringValue(m.Kind),
		CPUs:        types.Int64Value(int64(m.CPUs)),
		MemoryBytes: types.Int64Value(int64(m.MemoryBytes)),
		NetworkID:   optionalString(m.NetworkID),
		Phase:       types.StringValue(m.Phase),
		On:          optionalString(m.On),
		IPAddress:   optionalString(m.NetAddress),
		Labels:      labelsValue(ctx, m.Labels),
		Tags:        listValue(m.Tags),
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, out)...)
}

type networkDataSource struct{ baseDataSource }

type networkDataSourceModel struct {
	ID         types.String `tfsdk:"id"`
	LookupName types.String `tfsdk:"name"`
	Range      types.String `tfsdk:"range"`
	Labels     types.Map    `tfsdk:"labels"`
	Tags       types.List   `tfsdk:"tags"`
}

func NewNetworkDataSource() datasource.DataSource { return &networkDataSource{} }

func (d *networkDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_network"
}

func (d *networkDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Look up an existing virtax network by id or name.",
		Attributes: map[string]schema.Attribute{
			"id":     schema.StringAttribute{Optional: true, Computed: true, Description: "Network ID. Give this or name."},
			"name":   schema.StringAttribute{Optional: true, Computed: true, Description: "Network name to match. Give this or id."},
			"range":  schema.StringAttribute{Computed: true},
			"labels": schema.MapAttribute{Computed: true, ElementType: types.StringType},
			"tags":   schema.ListAttribute{Computed: true, ElementType: types.StringType},
		},
	}
}

func (d *networkDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var cfg networkDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	n, err := lookup(ctx, d.client, cfg.ID, cfg.LookupName, d.client.GetNetwork, d.client.ListNetworks,
		"network", func(v *client.Network) string { return v.ID }, func(v *client.Network) string { return v.Name },
		&resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Read network failed", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, networkDataSourceModel{
		ID:         types.StringValue(n.ID),
		LookupName: types.StringValue(n.Name),
		Range:      optionalString(n.Range),
		Labels:     labelsValue(ctx, n.Labels),
		Tags:       listValue(n.Tags),
	})...)
}

type diskDataSource struct{ baseDataSource }

type diskDataSourceModel struct {
	ID           types.String `tfsdk:"id"`
	LookupName   types.String `tfsdk:"name"`
	SizeBytes    types.Int64  `tfsdk:"size_bytes"`
	Ready        types.Bool   `tfsdk:"ready"`
	Architecture types.String `tfsdk:"architecture"`
	Lost         types.Bool   `tfsdk:"lost"`
	LostWorker   types.String `tfsdk:"lost_worker"`
	Doubtful     types.String `tfsdk:"doubtful"`
	Labels       types.Map    `tfsdk:"labels"`
	Tags         types.List   `tfsdk:"tags"`
}

func NewDiskDataSource() datasource.DataSource { return &diskDataSource{} }

func (d *diskDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_disk"
}

func (d *diskDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Look up an existing virtax disk by id or name.",
		Attributes: map[string]schema.Attribute{
			"id":           schema.StringAttribute{Optional: true, Computed: true, Description: "Disk ID. Give this or name."},
			"name":         schema.StringAttribute{Optional: true, Computed: true, Description: "Disk name to match. Give this or id."},
			"size_bytes":   schema.Int64Attribute{Computed: true},
			"ready":        schema.BoolAttribute{Computed: true},
			"architecture": schema.StringAttribute{Computed: true},
			"lost": schema.BoolAttribute{
				Computed: true,
				Description: "True when the worker that had the disk's newest writes lost its local store " +
					"(virtax rules 12). The disk can only be removed while it is lost.",
			},
			"lost_worker": schema.StringAttribute{
				Computed:    true,
				Description: "Name of the worker whose local store lost the disk's newest writes, null when the disk is not lost.",
			},
			"doubtful": schema.StringAttribute{
				Computed: true,
				Description: "Why what the disk holds cannot be vouched for (virtax rules 5), null while it can. " +
					"From rules 13 a doubtful disk is put to no new use: making a machine with it, plugging it in " +
					"and capturing a machine that has it are refused by the cluster.",
			},
			"labels": schema.MapAttribute{Computed: true, ElementType: types.StringType},
			"tags":   schema.ListAttribute{Computed: true, ElementType: types.StringType},
		},
	}
}

func (d *diskDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var cfg diskDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	disk, err := lookup(ctx, d.client, cfg.ID, cfg.LookupName, d.client.GetDisk, d.client.ListDisks,
		"disk", func(v *client.Disk) string { return v.ID }, func(v *client.Disk) string { return v.Name },
		&resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Read disk failed", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, diskDataSourceModel{
		ID:           types.StringValue(disk.ID),
		LookupName:   types.StringValue(disk.Name),
		SizeBytes:    types.Int64Value(int64(disk.SizeBytes)),
		Ready:        types.BoolValue(disk.Ready),
		Architecture: optionalString(disk.Architecture),
		Lost:         types.BoolValue(disk.Lost != ""),
		LostWorker:   optionalString(disk.Lost),
		Doubtful:     optionalString(disk.Doubtful),
		Labels:       labelsValue(ctx, disk.Labels),
		Tags:         listValue(disk.Tags),
	})...)
}

type pointDataSource struct{ baseDataSource }

type pointDataSourceModel struct {
	ID         types.String `tfsdk:"id"`
	LookupName types.String `tfsdk:"name"`
	MachineID  types.String `tfsdk:"machine_id"`
	BootDisk   types.String `tfsdk:"boot_disk"`
	Ready      types.Bool   `tfsdk:"ready"`
	Doubtful   types.String `tfsdk:"doubtful"`
	Labels     types.Map    `tfsdk:"labels"`
	Tags       types.List   `tfsdk:"tags"`
}

func NewPointDataSource() datasource.DataSource { return &pointDataSource{} }

func (d *pointDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_point"
}

func (d *pointDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Look up an existing virtax point by id or name.",
		Attributes: map[string]schema.Attribute{
			"id":         schema.StringAttribute{Optional: true, Computed: true, Description: "Point ID. Give this or name."},
			"name":       schema.StringAttribute{Optional: true, Computed: true, Description: "Point name to match. Give this or id."},
			"machine_id": schema.StringAttribute{Computed: true},
			"boot_disk": schema.StringAttribute{Computed: true,
				Description: "The point's own (frozen) boot disk. Copy it (virtax_disk with copy_of) " +
					"for a fork's boot disk: from 0.1.22 a fork only takes a block that descends " +
					"from the point's disk of the same name."},
			"ready": schema.BoolAttribute{Computed: true},
			"doubtful": schema.StringAttribute{
				Computed: true,
				Description: "Why what the point holds cannot be vouched for (virtax rules 5), null while it can. " +
					"From rules 13 a doubtful point is put to no new use: forking a machine from it is refused " +
					"by the cluster.",
			},
			"labels": schema.MapAttribute{Computed: true, ElementType: types.StringType},
			"tags":   schema.ListAttribute{Computed: true, ElementType: types.StringType},
		},
	}
}

func (d *pointDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var cfg pointDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	p, err := lookup(ctx, d.client, cfg.ID, cfg.LookupName, d.client.GetPoint, d.client.ListPoints,
		"point", func(v *client.Point) string { return v.ID }, func(v *client.Point) string { return v.Name },
		&resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Read point failed", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, pointDataSourceModel{
		ID:         types.StringValue(p.ID),
		LookupName: types.StringValue(p.Name),
		MachineID:  optionalString(p.Of),
		BootDisk:   optionalString(p.Disks["boot"]),
		Ready:      types.BoolValue(p.Ready),
		Doubtful:   optionalString(p.Doubtful),
		Labels:     labelsValue(ctx, p.Labels),
		Tags:       listValue(p.Tags),
	})...)
}

type hostDataSource struct{ baseDataSource }

type hostDataSourceModel struct {
	ID            types.String `tfsdk:"id"`
	LookupName    types.String `tfsdk:"name"`
	Hostname      types.String `tfsdk:"hostname"`
	Mode          types.String `tfsdk:"mode"`
	MachineID     types.String `tfsdk:"machine_id"`
	Port          types.Int64  `tfsdk:"port"`
	Ready         types.Bool   `tfsdk:"ready"`
	Resolves      types.Bool   `tfsdk:"resolves"`
	Wakes         types.Bool   `tfsdk:"wakes"`
	ProxyProtocol types.Bool   `tfsdk:"proxy_protocol"`
	Labels        types.Map    `tfsdk:"labels"`
	Tags          types.List   `tfsdk:"tags"`
}

func NewHostDataSource() datasource.DataSource { return &hostDataSource{} }

func (d *hostDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_host"
}

func (d *hostDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Look up an existing virtax host by id or name.",
		Attributes: map[string]schema.Attribute{
			"id":         schema.StringAttribute{Optional: true, Computed: true, Description: "Host ID. Give this or name."},
			"name":       schema.StringAttribute{Optional: true, Computed: true, Description: "Host name to match. Give this or id."},
			"hostname":   schema.StringAttribute{Computed: true},
			"mode":       schema.StringAttribute{Computed: true},
			"machine_id": schema.StringAttribute{Computed: true, Description: "Machine connections go to, null while the host is detached."},
			"port":       schema.Int64Attribute{Computed: true, Description: "Port on the machine, null while the host is detached."},
			"ready": schema.BoolAttribute{
				Computed:    true,
				Description: "Whether the host is ready: the name resolves and, for mode tls, a certificate is issued.",
			},
			"resolves": schema.BoolAttribute{Computed: true},
			"wakes":    schema.BoolAttribute{Computed: true},
			"proxy_protocol": schema.BoolAttribute{
				Computed:    true,
				Description: "Whether connections are sent to the machine with a PROXY protocol header.",
			},
			"labels": schema.MapAttribute{Computed: true, ElementType: types.StringType},
			"tags":   schema.ListAttribute{Computed: true, ElementType: types.StringType},
		},
	}
}

func (d *hostDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var cfg hostDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	h, err := lookup(ctx, d.client, cfg.ID, cfg.LookupName, d.client.GetHost, d.client.ListHosts,
		"host", func(v *client.Host) string { return v.ID }, func(v *client.Host) string { return v.Name },
		&resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Read host failed", err.Error())
		return
	}
	out := hostDataSourceModel{
		ID:         types.StringValue(h.ID),
		LookupName: types.StringValue(h.Name),
		Hostname:   types.StringValue(h.Hostname),
		Mode:       types.StringValue(h.Mode),
		MachineID:  optionalString(h.MachineID),
		// A detached host reports port 0 from the API; null matches the
		// detached machine_id and is not a real port.
		Port:          optionalInt64(h.Port),
		Ready:         types.BoolValue(h.Ready),
		Resolves:      types.BoolValue(h.Resolves),
		Wakes:         types.BoolValue(h.Wakes),
		ProxyProtocol: types.BoolValue(h.ProxyProtocol),
		Labels:        labelsValue(ctx, h.Labels),
		Tags:          listValue(h.Tags),
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, out)...)
}

type publicPortDataSource struct{ baseDataSource }

type publicPortDataSourceModel struct {
	ID         types.String `tfsdk:"id"`
	LookupName types.String `tfsdk:"name"`
	Range      types.String `tfsdk:"range"`
	Protocol   types.String `tfsdk:"protocol"`
	Address    types.String `tfsdk:"address"`
	Port       types.Int64  `tfsdk:"port"`
	MachineID  types.String `tfsdk:"machine_id"`
	Net        types.String `tfsdk:"net"`
	TargetPort types.Int64  `tfsdk:"target_port"`
	From       types.List   `tfsdk:"from"`
	Labels     types.Map    `tfsdk:"labels"`
	Tags       types.List   `tfsdk:"tags"`
}

func NewPublicPortDataSource() datasource.DataSource { return &publicPortDataSource{} }

func (d *publicPortDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_public_port"
}

func (d *publicPortDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Look up an existing virtax public port by id or name.",
		Attributes: map[string]schema.Attribute{
			"id":          schema.StringAttribute{Optional: true, Computed: true, Description: "Public port ID. Give this or name."},
			"name":        schema.StringAttribute{Optional: true, Computed: true, Description: "Public port name to match. Give this or id."},
			"range":       schema.StringAttribute{Computed: true},
			"protocol":    schema.StringAttribute{Computed: true},
			"address":     schema.StringAttribute{Computed: true},
			"port":        schema.Int64Attribute{Computed: true},
			"machine_id":  schema.StringAttribute{Computed: true, Description: "Machine the port routes to, null while the port is detached."},
			"net":         schema.StringAttribute{Computed: true},
			"target_port": schema.Int64Attribute{Computed: true},
			"from":        schema.ListAttribute{Computed: true, ElementType: types.StringType},
			"labels":      schema.MapAttribute{Computed: true, ElementType: types.StringType},
			"tags":        schema.ListAttribute{Computed: true, ElementType: types.StringType},
		},
	}
}

func (d *publicPortDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var cfg publicPortDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	p, err := lookup(ctx, d.client, cfg.ID, cfg.LookupName, d.client.GetPort, d.client.ListPorts,
		"public port", func(v *client.PublicPort) string { return v.ID }, func(v *client.PublicPort) string { return v.Name },
		&resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Read public port failed", err.Error())
		return
	}
	out := publicPortDataSourceModel{
		ID:         types.StringValue(p.ID),
		LookupName: types.StringValue(p.Name),
		Range:      types.StringValue(p.Range),
		Protocol:   types.StringValue(p.Protocol),
		Address:    optionalString(p.Address),
		Port:       types.Int64Value(int64(p.Port)),
		From:       listValue(p.From),
		Labels:     labelsValue(ctx, p.Labels),
		Tags:       listValue(p.Tags),
	}
	if p.Target != nil {
		out.MachineID = optionalString(p.Target.MachineID)
		out.Net = optionalString(p.Target.Net)
		out.TargetPort = types.Int64Value(int64(p.Target.Port))
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, out)...)
}
