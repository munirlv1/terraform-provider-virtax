package client

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	clusterpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/clusterpb"
	clusterctlpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/clusterpb"
	diskpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/diskpb"
	gatewaypb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/gatewaypb"
	hostpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/hostpb"
	insidepb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/insidepb"
	machinectlpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/machinepb"
	networkpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/networkpb"
	pointpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/pointpb"
	portpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/portpb"
	registrypb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/registrypb"
	secretpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/secretpb"
	machinepb "github.com/munirlv1/terraform-provider-virtax/internal/gen/machinepb"
)

// Config mirrors how vx and the SDKs reach a cluster:
//   - Endpoint "https://api.example.com" or "https://api.example.com:8443":
//     TLS on 443 or that port through an ingress node, for use outside the
//     cluster network.
//   - Endpoint "api.example.com" or "10.0.0.10": plain gRPC on 7400 to a
//     control node, inside the cluster network only. Any control node
//     takes any call and forwards changes to the leader.
//   - Endpoint "host:port": plain gRPC on that port (tunnels, tests).
//
// APIKey is sent as "authorization: Bearer <key>" metadata on every
// call, the same proof vx reads from VIRTAX_API_KEY.
type Config struct {
	Endpoint    string
	APIKey      string
	CACertFile  string // optional CA bundle for a cluster-private CA
	WaitTimeout time.Duration
}

type grpcClient struct {
	plaintext   bool // the endpoint is not https://, so calls are not encrypted
	waitTimeout time.Duration
	networks    networkpb.NetworkClient
	disks       diskpb.DiskClient
	machines    machinectlpb.MachineClient
	hosts       hostpb.HostClient
	points      pointpb.PointClient
	ports       portpb.PortClient
	cluster     clusterctlpb.ClusterClient
	secrets     secretpb.SecretClient
	registries  registrypb.RegistryCredentialClient
	gateways    gatewaypb.GatewayClient
	insides     insidepb.InsideClient
}

func Dial(cfg Config) (Client, error) {
	target, creds, err := dialTarget(cfg)
	if err != nil {
		return nil, err
	}
	// Keep one connection alive for the whole Terraform run: a ping now and
	// then, and a dropped connection re-opened on its own, so a long apply
	// through an ingress does not stall on an idle stream timing out.
	opts := []grpc.DialOption{
		grpc.WithTransportCredentials(creds),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{
			Time:                30 * time.Second,
			Timeout:             10 * time.Second,
			PermitWithoutStream: true,
		}),
	}
	if cfg.APIKey != "" {
		opts = append(opts, grpc.WithUnaryInterceptor(
			func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, callOpts ...grpc.CallOption) error {
				ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+cfg.APIKey)
				return invoker(ctx, method, req, reply, cc, callOpts...)
			}),
			grpc.WithStreamInterceptor(
				func(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, callOpts ...grpc.CallOption) (grpc.ClientStream, error) {
					ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+cfg.APIKey)
					return streamer(ctx, desc, cc, method, callOpts...)
				}))
	}
	conn, err := grpc.NewClient(target, opts...)
	if err != nil {
		return nil, fmt.Errorf("dial virtax API %q: %w", cfg.Endpoint, err)
	}
	wait := cfg.WaitTimeout
	if wait <= 0 {
		wait = 10 * time.Minute
	}
	return &grpcClient{
		plaintext:   !strings.HasPrefix(strings.TrimSpace(cfg.Endpoint), "https://"),
		waitTimeout: wait,
		networks:    networkpb.NewNetworkClient(conn),
		disks:       diskpb.NewDiskClient(conn),
		machines:    machinectlpb.NewMachineClient(conn),
		hosts:       hostpb.NewHostClient(conn),
		points:      pointpb.NewPointClient(conn),
		ports:       portpb.NewPortClient(conn),
		cluster:     clusterctlpb.NewClusterClient(conn),
		secrets:     secretpb.NewSecretClient(conn),
		registries:  registrypb.NewRegistryCredentialClient(conn),
		gateways:    gatewaypb.NewGatewayClient(conn),
		insides:     insidepb.NewInsideClient(conn),
	}, nil
}

func dialTarget(cfg Config) (string, credentials.TransportCredentials, error) {
	ep := strings.TrimSpace(cfg.Endpoint)
	if ep == "" {
		return "", nil, fmt.Errorf("no endpoint: set provider endpoint or VIRTAX_API")
	}
	if strings.HasPrefix(ep, "https://") {
		host := strings.TrimSuffix(strings.TrimPrefix(ep, "https://"), "/")
		if strings.Contains(host, "/") {
			return "", nil, fmt.Errorf("endpoint %q: no path allowed, want https://host[:port]", ep)
		}
		// https://host:port is TLS on that port, with the bare host for
		// certificate verification; https://host is TLS on 443.
		port := "443"
		if h, p, err := net.SplitHostPort(host); err == nil {
			host, port = h, p
		} else if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
			host = host[1 : len(host)-1]
		}
		tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host}
		if cfg.CACertFile != "" {
			pem, err := os.ReadFile(cfg.CACertFile)
			if err != nil {
				return "", nil, fmt.Errorf("read ca_cert_file: %w", err)
			}
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(pem) {
				return "", nil, fmt.Errorf("ca_cert_file %q holds no certificate", cfg.CACertFile)
			}
			tlsCfg.RootCAs = pool
		}
		return net.JoinHostPort(host, port), credentials.NewTLS(tlsCfg), nil
	}
	if strings.Contains(ep, "://") {
		return "", nil, fmt.Errorf("endpoint %q: want https://host, https://host:port, a bare host, or host:port", ep)
	}
	if _, _, err := net.SplitHostPort(ep); err == nil {
		return ep, insecure.NewCredentials(), nil
	}
	return net.JoinHostPort(ep, "7400"), insecure.NewCredentials(), nil
}

// call runs fn up to four times when it fails with a transient gRPC status
// (unavailable, deadline exceeded, resource exhausted), backing off between
// tries. Use it only for idempotent calls — reads and gets; a create that ran
// may have made its object before the answer was lost, so it is not retried.
func call[T any](ctx context.Context, fn func() (T, error)) (T, error) {
	delay := 100 * time.Millisecond
	for attempt := 0; ; attempt++ {
		out, err := fn()
		if err == nil || ctx.Err() != nil || attempt == 3 || !transient(err) {
			return out, err
		}
		select {
		case <-ctx.Done():
			return out, ctx.Err()
		case <-time.After(delay):
		}
		delay *= 2
	}
}

func transient(err error) bool {
	switch status.Code(err) {
	case codes.Unavailable, codes.DeadlineExceeded, codes.ResourceExhausted:
		return true
	}
	return false
}

// Plaintext says whether calls travel unencrypted (a bare host or host:port
// endpoint, as inside the cluster network).
func (c *grpcClient) Plaintext() bool { return c.plaintext }

// grpcCall adapts a generated client method (its variadic options dropped) to
// the plain (ctx, req) call getOne and listAll take.
func grpcCall[Req any, Res any](f func(context.Context, Req, ...grpc.CallOption) (Res, error)) func(context.Context, Req) (Res, error) {
	return func(ctx context.Context, req Req) (Res, error) { return f(ctx, req) }
}

// retried is a read call that runs through call, so a transient UNAVAILABLE
// is retried instead of failing the run.
func retried[Req any, Res any](f func(context.Context, Req, ...grpc.CallOption) (Res, error)) func(context.Context, Req) (Res, error) {
	return func(ctx context.Context, req Req) (Res, error) {
		return call(ctx, func() (Res, error) { return f(ctx, req) })
	}
}

// getOne runs one RPC that answers a single object and maps it.
func getOne[Req any, Res any, R any](ctx context.Context, verb string, rpc func(context.Context, Req) (Res, error),
	req Req, to func(Res) R) (R, error) {
	var zero R
	res, err := rpc(ctx, req)
	if err != nil {
		return zero, wrap(verb, err)
	}
	return to(res), nil
}

// listAll runs one list RPC and maps every item of one field of its answer.
func listAll[Req any, Res any, Item any, R any](ctx context.Context, verb string,
	rpc func(context.Context, Req) (Res, error), req Req,
	items func(Res) []Item, to func(Item) R) ([]R, error) {
	answer, err := rpc(ctx, req)
	if err != nil {
		return nil, wrap(verb, err)
	}
	var out []R
	for _, it := range items(answer) {
		out = append(out, to(it))
	}
	return out, nil
}

// wrap maps gRPC status classes onto provider errors; NOT_FOUND
// becomes ErrNotFound so Read can drop vanished resources from state.
func wrap(op string, err error) error {
	if err == nil {
		return nil
	}
	st, ok := status.FromError(err)
	if ok && st.Code() == codes.NotFound {
		return fmt.Errorf("%s: %w (%s)", op, ErrNotFound, st.Message())
	}
	return fmt.Errorf("%s: %w", op, err)
}

// described builds the API's Described. The cluster keeps whatever a field
// does not name, so an empty map or slice is sent as a present-but-empty
// wrapper: that is how labels = {} or tags = [] clears them.
func described(d Described) *machinepb.Described {
	out := &machinepb.Described{Name: d.Name}
	if d.Labels != nil {
		out.Labels = &machinepb.Labels{Labels: d.Labels}
	}
	if d.Tags != nil {
		out.Tags = &machinepb.Tags{Tags: d.Tags}
	}
	return out
}

func matching(m *Matching) *machinepb.Matching {
	if m == nil {
		return nil
	}
	out := &machinepb.Matching{Labels: m.Labels, Tags: m.Tags}
	if m.Name != "" {
		name := m.Name
		out.Name = &name
	}
	return out
}

func strptr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// --- network ---

func toNetwork(n *machinepb.Network) *Network {
	return &Network{
		ID: n.GetId(), Name: n.GetName(), Labels: n.GetLabels(),
		Tags: n.GetTags(), Range: n.GetRange(),
	}
}

func (c *grpcClient) CreateNetwork(ctx context.Context, rangeCIDR string, d Described) (*Network, error) {
	n, err := c.networks.Create(ctx, &networkpb.CreateRequest{
		Described: described(d), Range: strptr(rangeCIDR),
	})
	if err != nil {
		return nil, wrap("create network", err)
	}
	return toNetwork(n), nil
}

func (c *grpcClient) GetNetwork(ctx context.Context, id string) (*Network, error) {
	return getOne(ctx, "get network", retried(c.networks.Get), &networkpb.GetRequest{Network: id}, toNetwork)
}

func (c *grpcClient) ListNetworks(ctx context.Context, m *Matching) ([]*Network, error) {
	return listAll(ctx, "list networks", retried(c.networks.List), &networkpb.ListRequest{Matching: matching(m)},
		(*networkpb.ListAnswer).GetNetworks, toNetwork)
}

func (c *grpcClient) UpdateNetwork(ctx context.Context, id string, d Described) (*Network, error) {
	return getOne(ctx, "update network", grpcCall(c.networks.Update),
		&networkpb.UpdateRequest{Network: id, Described: described(d)}, toNetwork)
}

func (c *grpcClient) RemoveNetwork(ctx context.Context, id string) error {
	_, err := c.networks.Remove(ctx, &networkpb.RemoveRequest{Network: id})
	return wrap("remove network", err)
}

// --- disk ---

func toDisk(d *machinepb.Disk) *Disk {
	arch := ""
	switch d.GetArchitecture() {
	case machinepb.Architecture_ARCHITECTURE_ARM64:
		arch = "arm64"
	case machinepb.Architecture_ARCHITECTURE_X86_64:
		if d.Architecture != nil {
			arch = "x86_64"
		}
	}
	out := &Disk{
		ID: d.GetId(), Name: d.GetName(), Labels: d.GetLabels(), Tags: d.GetTags(),
		SizeBytes: d.GetSize(), Ready: d.GetReady(), Failed: d.GetFailed(),
		Architecture: arch, Lost: d.GetLost(),
		ImageSays: &ImageSays{
			Command: d.GetSays().GetCommand(), Args: d.GetSays().GetArgs(), Env: d.GetSays().GetEnv(),
		},
	}
	if pin := d.GetPinned(); pin != nil {
		out.Pinned = true
	}
	return out
}

func (c *grpcClient) CreateDisk(ctx context.Context, src DiskSource, d Described) (*Disk, error) {
	var (
		disk *machinepb.Disk
		err  error
	)
	switch {
	case src.Image != "":
		disk, err = c.disks.FromImage(ctx, &diskpb.FromImageRequest{Image: src.Image, Described: described(d)})
	case src.URL != "":
		disk, err = c.disks.FromUrl(ctx, &diskpb.FromUrlRequest{Url: src.URL, Described: described(d)})
	case src.CopyOf != "":
		disk, err = c.disks.Copy(ctx, &diskpb.CopyRequest{Disk: src.CopyOf, Described: described(d)})
	case src.SizeBytes > 0:
		disk, err = c.disks.Create(ctx, &diskpb.CreateRequest{Size: src.SizeBytes, Described: described(d)})
	default:
		return nil, fmt.Errorf("create disk: one of size_bytes, image, url or copy_of is required")
	}
	if err != nil {
		return nil, wrap("create disk", err)
	}
	// The create answer is a disk that is not ready yet; Ready holds
	// the call open until it is, or failed says why it never will be.
	waitCtx, cancel := context.WithTimeout(ctx, c.waitTimeout)
	defer cancel()
	ready, err := call(waitCtx, func() (*machinepb.Disk, error) {
		return c.disks.Ready(waitCtx, &diskpb.ReadyRequest{Disk: disk.GetId()})
	})
	if err != nil {
		return nil, wrap("wait for disk ready", err)
	}
	out := toDisk(ready)
	if out.Failed != "" {
		return out, fmt.Errorf("disk %s can never become ready: %s", out.ID, out.Failed)
	}
	return out, nil
}

func (c *grpcClient) GetDisk(ctx context.Context, id string) (*Disk, error) {
	return getOne(ctx, "get disk", retried(c.disks.Get), &diskpb.GetRequest{Disk: id}, toDisk)
}

func (c *grpcClient) ListDisks(ctx context.Context, m *Matching) ([]*Disk, error) {
	return listAll(ctx, "list disks", retried(c.disks.List), &diskpb.ListRequest{Matching: matching(m)},
		(*diskpb.ListAnswer).GetDisks, toDisk)
}

func (c *grpcClient) UpdateDisk(ctx context.Context, id string, d Described) (*Disk, error) {
	return getOne(ctx, "update disk", grpcCall(c.disks.Update),
		&diskpb.UpdateRequest{Disk: id, Described: described(d)}, toDisk)
}

func (c *grpcClient) GrowDisk(ctx context.Context, id string, sizeBytes uint64) (*Disk, error) {
	return getOne(ctx, "grow disk", grpcCall(c.disks.Grow), &diskpb.GrowRequest{Disk: id, Size: sizeBytes}, toDisk)
}

func (c *grpcClient) PinDisk(ctx context.Context, id string, on []string) (*Disk, error) {
	return getOne(ctx, "pin disk", grpcCall(c.disks.Pin), &diskpb.PinRequest{Disk: id, On: on}, toDisk)
}

func (c *grpcClient) UnpinDisk(ctx context.Context, id string) (*Disk, error) {
	return getOne(ctx, "unpin disk", grpcCall(c.disks.Unpin), &diskpb.UnpinRequest{Disk: id}, toDisk)
}

func (c *grpcClient) RemoveDisk(ctx context.Context, id string) error {
	_, err := c.disks.Remove(ctx, &diskpb.RemoveRequest{Disk: id})
	return wrap("remove disk", err)
}

// --- machine ---

func phaseName(p machinepb.Phase) string {
	switch p {
	case machinepb.Phase_PHASE_RUNNING:
		return "running"
	case machinepb.Phase_PHASE_PAUSED:
		return "paused"
	case machinepb.Phase_PHASE_HIBERNATED:
		return "hibernated"
	default:
		return "stopped"
	}
}

func toMachine(p *clusterpb.Placed) *Machine {
	m := &Machine{
		ID: p.GetId(), Name: p.GetName(), Labels: p.GetLabels(), Tags: p.GetTags(),
		Phase: phaseName(p.GetPhase()), WantedPhase: phaseName(p.GetWanted()),
		On: p.GetOn(), FromPoint: p.GetFrom(), Waiting: p.GetWaiting(),
	}
	m.Inside = insideFromProto(p.GetInside())
	if shape := p.GetShape(); shape != nil {
		m.CPUs = shape.GetCpus()
		m.MemoryBytes = shape.GetMemory()
		if most := shape.GetMost(); most != nil {
			m.MaxCPUs = most.GetCpus()
			m.MaxMemory = most.GetMemory()
		}
		m.Kind = "oci"
		if shape.GetKind() == machinepb.Kind_KIND_EFI {
			m.Kind = "efi"
		}
		for _, dev := range shape.GetDevices() {
			if block := dev.GetBlock(); block != nil {
				if m.BootDiskID == "" || block.GetName() == "boot" {
					m.BootDiskID = block.GetDisk()
				}
			}
			if net := dev.GetNet(); net != nil {
				if m.NetworkID == "" {
					m.NetworkID = net.GetNetwork()
					m.Egress = egressFromProto(net.GetEgress())
				}
				if m.NetAddress == "" && net.GetAddress() != "" {
					m.NetAddress = net.GetAddress()
				}
			}
		}
	}
	return m
}

// insideFromProto reads back what the cluster says the machine runs. A nil
// Inside (an efi machine) answers nil.
func insideFromProto(in *machinepb.Inside) *Inside {
	if in == nil {
		return nil
	}
	out := &Inside{EnvFrom: in.GetEnvironment().GetEnvFrom()}
	if run := in.GetRun(); run != nil {
		out.Command, out.Args = run.GetCommand(), run.GetArgs()
	}
	if env := in.GetEnvironment().GetEnv(); len(env) > 0 {
		out.Env = make(map[string]EnvValue, len(env))
		for k, v := range env {
			switch val := v.GetEnvValue().(type) {
			case *machinepb.EnvValue_Value:
				out.Env[k] = EnvValue{Value: val.Value}
			case *machinepb.EnvValue_Secret:
				out.Env[k] = EnvValue{Secret: &SecretRef{Store: val.Secret.GetStore(), Name: val.Secret.GetName()}}
			}
		}
	}
	for _, f := range in.GetEnvironment().GetFiles() {
		file := SecretFile{
			Path:   f.GetPath(),
			Secret: SecretRef{Store: f.GetSecret().GetStore(), Name: f.GetSecret().GetName()},
			User:   f.GetUser(),
		}
		if f.Mode != nil {
			file.Mode = "0" + strconv.FormatUint(uint64(f.GetMode()), 8)
		}
		out.Files = append(out.Files, file)
	}
	return out
}

func egressFromProto(e *machinepb.Egress) *Egress {
	if e == nil {
		return nil
	}
	switch kind := e.GetEgress().(type) {
	case *machinepb.Egress_Everything:
		everything := kind.Everything
		return &Egress{Everything: &everything}
	case *machinepb.Egress_Rules:
		out := &Egress{Rules: make([]EgressRule, 0, len(kind.Rules.GetRules()))}
		for _, r := range kind.Rules.GetRules() {
			rule := EgressRule{
				Action: "allow",
				To:     r.GetTo(),
			}
			if r.GetAction() == machinepb.Rule_ACTION_DENY {
				rule.Action = "deny"
			}
			if r.Protocol != nil {
				switch r.GetProtocol() {
				case machinepb.Rule_PROTOCOL_UDP:
					rule.Protocol = "udp"
				case machinepb.Rule_PROTOCOL_ICMP:
					rule.Protocol = "icmp"
				default:
					rule.Protocol = "tcp"
				}
			}
			for _, pr := range r.GetPorts() {
				switch p := pr.GetPortOrRange().(type) {
				case *machinepb.PortOrRange_Port:
					rule.Ports = append(rule.Ports, PortOrRange{Port: p.Port})
				case *machinepb.PortOrRange_Ports:
					rule.Ports = append(rule.Ports, PortOrRange{From: p.Ports.GetFrom(), To: p.Ports.GetTo(), IsSpan: true})
				}
			}
			out.Rules = append(out.Rules, rule)
		}
		return out
	}
	return nil
}

func egressToProto(e *Egress) *machinepb.Egress {
	if e == nil {
		return nil
	}
	if e.Everything != nil {
		return &machinepb.Egress{Egress: &machinepb.Egress_Everything{Everything: *e.Everything}}
	}
	rules := &machinepb.Rules{Rules: make([]*machinepb.Rule, 0, len(e.Rules))}
	for _, r := range e.Rules {
		rule := &machinepb.Rule{To: r.To}
		if r.Action == "deny" {
			rule.Action = machinepb.Rule_ACTION_DENY
		} else {
			rule.Action = machinepb.Rule_ACTION_ALLOW
		}
		switch r.Protocol {
		case "tcp":
			proto := machinepb.Rule_PROTOCOL_TCP
			rule.Protocol = &proto
		case "udp":
			proto := machinepb.Rule_PROTOCOL_UDP
			rule.Protocol = &proto
		case "icmp":
			proto := machinepb.Rule_PROTOCOL_ICMP
			rule.Protocol = &proto
		}
		for _, pr := range r.Ports {
			if pr.IsSpan {
				rule.Ports = append(rule.Ports, &machinepb.PortOrRange{PortOrRange: &machinepb.PortOrRange_Ports{
					Ports: &machinepb.PortRange{From: pr.From, To: pr.To},
				}})
			} else {
				rule.Ports = append(rule.Ports, &machinepb.PortOrRange{PortOrRange: &machinepb.PortOrRange_Port{Port: pr.Port}})
			}
		}
		rules.Rules = append(rules.Rules, rule)
	}
	return &machinepb.Egress{Egress: &machinepb.Egress_Rules{Rules: rules}}
}

// sizeWithMost builds the machine size, setting the grow ceiling (most) when
// the spec gives one, so the machine can later be resized up to it.
func sizeWithMost(spec MachineSpec) *machinepb.Size {
	size := &machinepb.Size{Cpus: spec.CPUs, Memory: spec.MemoryBytes}
	if spec.MaxCPUs > spec.CPUs || spec.MaxMemory > spec.MemoryBytes {
		most := &machinepb.MostGiven{}
		if spec.MaxCPUs > spec.CPUs {
			most.Cpus = &spec.MaxCPUs
		}
		if spec.MaxMemory > spec.MemoryBytes {
			most.Memory = &spec.MaxMemory
		}
		size.Most = most
	}
	return size
}

func (c *grpcClient) CreateMachine(ctx context.Context, spec MachineSpec, waitRunning bool) (*Machine, error) {
	start := &machinepb.Start{}
	switch {
	case spec.Start.PointID != "":
		start.From = &machinepb.Start_Point{Point: &machinepb.FromPoint{
			Point: spec.Start.PointID, Disk: spec.Start.DiskID,
		}}
	case spec.Start.EFI:
		start.From = &machinepb.Start_Efi{Efi: &machinepb.FromEfi{
			Disk: spec.Start.DiskID,
			Size: sizeWithMost(spec),
		}}
	case spec.Start.DiskID != "":
		oci := &machinepb.FromOci{
			Disk: spec.Start.DiskID,
			Size: sizeWithMost(spec),
		}
		inside := &machinepb.Inside{}
		if len(spec.Command) > 0 || len(spec.Args) > 0 {
			inside.Run = &machinepb.Run{Command: spec.Command, Args: spec.Args}
		}
		if len(spec.Env) > 0 {
			env := make(map[string]*machinepb.EnvValue, len(spec.Env))
			for k, v := range spec.Env {
				env[k] = &machinepb.EnvValue{EnvValue: &machinepb.EnvValue_Value{Value: v}}
			}
			inside.Environment = &machinepb.Environment{Env: env}
		}
		if inside.Run != nil || inside.Environment != nil {
			oci.Inside = inside
		}
		start.From = &machinepb.Start_Oci{Oci: oci}
	default:
		return nil, fmt.Errorf("create machine: disk_id or point_id is required")
	}

	req := &machinectlpb.CreateRequest{Start: start, Described: described(spec.Described)}
	if spec.On != "" {
		req.On = &spec.On
	}
	if spec.NetworkID != "" {
		egress := egressToProto(spec.Egress)
		if egress == nil {
			egress = &machinepb.Egress{Egress: &machinepb.Egress_Everything{Everything: true}}
		}
		req.Devices = []*machinepb.Device{{Kind: &machinepb.Device_Net{Net: &machinepb.NetDevice{
			Name:    "net0",
			Network: spec.NetworkID,
			Egress:  egress,
		}}}}
	}
	placed, err := c.machines.Create(ctx, req)
	if err != nil {
		return nil, wrap("create machine", err)
	}
	m := toMachine(placed)
	if !waitRunning {
		return m, nil
	}
	return c.waitPhase(ctx, m.ID, "running")
}

// waitPhase waits until the machine reaches the phase, the wait is called
// off, or the timeout passes. It follows the cluster's event stream (which
// replays kept events for the machine, so a transition between the first Get
// and the stream opening is not missed), and keeps a periodic Get as a
// fallback in case the stream is unavailable or ends early.
func (c *grpcClient) waitPhase(ctx context.Context, id, phase string) (*Machine, error) {
	deadline := time.Now().Add(c.waitTimeout)
	m, err := c.GetMachine(ctx, id)
	if err != nil {
		return nil, err
	}
	if m.Phase == phase {
		return m, nil
	}

	events := c.followMachineEvents(ctx, id)
	poll := time.NewTicker(5 * time.Second)
	defer poll.Stop()

	check := func() (*Machine, bool, error) {
		cur, err := c.GetMachine(ctx, id)
		if err != nil {
			return nil, false, err
		}
		if cur.Phase == phase {
			return cur, true, nil
		}
		if time.Now().After(deadline) {
			return cur, false, fmt.Errorf("machine %s still %s (wanted %s, waiting: %s) after %s",
				id, cur.Phase, cur.WantedPhase, cur.Waiting, c.waitTimeout)
		}
		return cur, false, nil
	}

	for {
		select {
		case <-ctx.Done():
			return m, ctx.Err()
		case ev, ok := <-events:
			if !ok {
				// Stream ended: stop selecting on it and fall back to polling.
				events = nil
				continue
			}
			if ev.err != nil {
				events = nil
				continue
			}
			if !machineEventRelevant(ev.event, id) {
				continue
			}
			cur, done, err := check()
			if err != nil {
				return cur, err
			}
			m = cur
			if done {
				return cur, nil
			}
		case <-poll.C:
			cur, done, err := check()
			if err != nil {
				return cur, err
			}
			m = cur
			if done {
				return cur, nil
			}
		}
	}
}

type eventResult struct {
	event *clusterctlpb.Event
	err   error
}

// followMachineEvents opens the Cluster/Events stream for one machine from
// the kept history and delivers events on a channel. A stream that ends before
// the context does (an ingress dropping it) is re-opened from the last kept
// event, so a blip does not hand the wait back to poll-only; the channel
// closes when the context is cancelled, or a re-open fails, and the caller
// then falls back to polling.
func (c *grpcClient) followMachineEvents(ctx context.Context, id string) <-chan eventResult {
	out := make(chan eventResult, 16)
	streamCtx, cancel := context.WithCancel(ctx)
	go func() {
		defer cancel()
		defer close(out)
		var after uint64
		follow := true
		stream, err := c.cluster.Events(streamCtx, &clusterctlpb.EventsRequest{After: &after, Follow: &follow, Machine: &id})
		for {
			if err != nil {
				select {
				case out <- eventResult{err: err}:
				case <-streamCtx.Done():
				}
				return
			}
			ev, err := stream.Recv()
			if err != nil {
				if streamCtx.Err() != nil || !transient(err) {
					select {
					case out <- eventResult{err: err}:
					case <-streamCtx.Done():
					}
					return
				}
				select { // reopen after a transient drop, from the last event seen
				case <-streamCtx.Done():
					return
				case <-time.After(100 * time.Millisecond):
				}
				stream, err = c.cluster.Events(streamCtx, &clusterctlpb.EventsRequest{After: &after, Follow: &follow, Machine: &id})
				continue
			}
			after = ev.GetAt()
			select {
			case out <- eventResult{event: ev}:
			case <-streamCtx.Done():
				return
			}
		}
	}()
	return out
}

// machineEventRelevant reports whether an event can change a machine's phase
// or explain why a wait ended.
func machineEventRelevant(ev *clusterctlpb.Event, id string) bool {
	if ev == nil {
		return false
	}
	switch e := ev.GetWhat().(type) {
	case *clusterctlpb.Event_MachinePhase:
		return e.MachinePhase.GetMachine() == id
	case *clusterctlpb.Event_MachineCreated:
		return e.MachineCreated.GetMachine() == id
	case *clusterctlpb.Event_MachineRemoved:
		return e.MachineRemoved.GetMachine() == id
	case *clusterctlpb.Event_MachineCalledOff:
		return e.MachineCalledOff.GetMachine() == id
	case *clusterctlpb.Event_MachineMoved:
		return e.MachineMoved.GetMachine() == id
	case *clusterctlpb.Event_Changed:
		return true
	default:
		return false
	}
}

func (c *grpcClient) GetMachine(ctx context.Context, id string) (*Machine, error) {
	return getOne(ctx, "get machine", retried(c.machines.Get), &machinectlpb.GetRequest{Machine: id}, toMachine)
}

func (c *grpcClient) ListMachines(ctx context.Context, m *Matching) ([]*Machine, error) {
	return listAll(ctx, "list machines", retried(c.machines.List), &machinectlpb.ListRequest{Matching: matching(m)},
		(*machinectlpb.ListAnswer).GetMachines, toMachine)
}

func (c *grpcClient) UpdateMachine(ctx context.Context, id string, d Described) (*Machine, error) {
	return getOne(ctx, "update machine", grpcCall(c.machines.Update),
		&machinectlpb.UpdateRequest{Machine: id, Described: described(d)}, toMachine)
}

func (c *grpcClient) SetMachineEgress(ctx context.Context, id, netName string, egress *Egress) (*Machine, error) {
	req := &machinectlpb.EgressRequest{Machine: id, Net: netName, Egress: egressToProto(egress)}
	return getOne(ctx, "set machine egress", grpcCall(c.machines.Egress), req, toMachine)
}

func (c *grpcClient) ResizeMachine(ctx context.Context, id string, cpus uint32, memoryBytes uint64) (*Machine, error) {
	req := &machinectlpb.ResizeRequest{Machine: id}
	if cpus > 0 {
		req.Cpus = &cpus
	}
	if memoryBytes > 0 {
		req.Memory = &memoryBytes
	}
	return getOne(ctx, "resize machine", grpcCall(c.machines.Resize), req, toMachine)
}

func (c *grpcClient) WaitMachinePhase(ctx context.Context, id, phase string) (*Machine, error) {
	return c.waitPhase(ctx, id, phase)
}

func (c *grpcClient) StartMachine(ctx context.Context, id string) (*Machine, error) {
	if _, err := c.machines.Start(ctx, &machinectlpb.StartRequest{Machine: id}); err != nil {
		return nil, wrap("start machine", err)
	}
	return c.waitPhase(ctx, id, "running")
}

// StopMachine stops the machine and waits until it is stopped, so a change
// after it (egress, the next start) applies to the machine in its new phase.
func (c *grpcClient) StopMachine(ctx context.Context, id string, force bool) (*Machine, error) {
	if _, err := c.machines.Stop(ctx, &machinectlpb.StopRequest{Machine: id, Force: &force}); err != nil {
		return nil, wrap("stop machine", err)
	}
	return c.waitPhase(ctx, id, "stopped")
}

// ResumeMachine resumes a paused machine and waits until it is running.
func (c *grpcClient) ResumeMachine(ctx context.Context, id string) (*Machine, error) {
	if _, err := c.machines.Resume(ctx, &machinectlpb.ResumeRequest{Machine: id}); err != nil {
		return nil, wrap("resume machine", err)
	}
	return c.waitPhase(ctx, id, "running")
}

// WakeMachine wakes a hibernated machine and waits until it is running.
func (c *grpcClient) WakeMachine(ctx context.Context, id string) (*Machine, error) {
	if _, err := c.machines.Wake(ctx, &machinectlpb.WakeRequest{Machine: id}); err != nil {
		return nil, wrap("wake machine", err)
	}
	return c.waitPhase(ctx, id, "running")
}

func (c *grpcClient) RemoveMachine(ctx context.Context, id string) error {
	// Disks the machine had stay behind (RemoveAnswer.left); they are
	// their own resources in Terraform and are removed separately.
	_, err := c.machines.Remove(ctx, &machinectlpb.RemoveRequest{Machine: id})
	return wrap("remove machine", err)
}

// --- host ---

func toHost(h *clusterpb.Host) *Host {
	mode := "http"
	switch h.GetMode() {
	case clusterpb.Mode_MODE_TLS:
		mode = "tls"
	case clusterpb.Mode_MODE_PASS:
		mode = "pass"
	}
	out := &Host{
		ID: h.GetId(), Hostname: h.GetHostname(), Name: h.GetName(),
		Labels: h.GetLabels(), Tags: h.GetTags(), Mode: mode,
		Ready: h.GetReady(), Resolves: h.GetResolves(), Wakes: h.GetWakes(),
		ProxyProtocol: h.GetProxyProtocol(),
	}
	if to := h.GetTo(); to != nil {
		out.MachineID = to.GetMachine()
		out.Port = to.GetPort()
	}
	return out
}

func (c *grpcClient) CreateHost(ctx context.Context, spec HostSpec) (*Host, error) {
	req := &hostpb.CreateRequest{Hostname: spec.Hostname, Described: described(spec.Described)}
	switch spec.Mode {
	case "", "http":
	case "tls":
		mode := clusterpb.Mode_MODE_TLS
		req.Mode = &mode
	case "pass":
		mode := clusterpb.Mode_MODE_PASS
		req.Mode = &mode
	default:
		return nil, fmt.Errorf("create host: mode %q is not http, tls or pass", spec.Mode)
	}
	if spec.MachineID != "" {
		req.To = &clusterpb.HostTarget{Machine: spec.MachineID, Port: spec.Port}
	}
	req.Wakes = &spec.Wakes
	req.ProxyProtocol = &spec.ProxyProtocol
	h, err := c.hosts.Create(ctx, req)
	if err != nil {
		return nil, wrap("create host", err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, c.waitTimeout)
	defer cancel()
	ready, err := call(waitCtx, func() (*clusterpb.Host, error) {
		return c.hosts.Ready(waitCtx, &hostpb.ReadyRequest{Host: h.GetId()})
	})
	if err != nil {
		return nil, wrap("wait for host ready", err)
	}
	return toHost(ready), nil
}

func (c *grpcClient) GetHost(ctx context.Context, id string) (*Host, error) {
	return getOne(ctx, "get host", retried(c.hosts.Get), &hostpb.GetRequest{Host: id}, toHost)
}

func (c *grpcClient) UpdateHost(ctx context.Context, id string, d Described) (*Host, error) {
	return getOne(ctx, "update host", grpcCall(c.hosts.Update),
		&hostpb.UpdateRequest{Host: id, Described: described(d)}, toHost)
}

func (c *grpcClient) PointHost(ctx context.Context, id, machineID string, port uint32) (*Host, error) {
	req := &hostpb.PointRequest{Host: id}
	if machineID != "" {
		req.To = &clusterpb.HostTarget{Machine: machineID, Port: port}
	}
	return getOne(ctx, "point host", grpcCall(c.hosts.Point), req, toHost)
}

// DetachHost stops serving connections for the host: Point with no target.
func (c *grpcClient) DetachHost(ctx context.Context, id string) (*Host, error) {
	return getOne(ctx, "detach host", grpcCall(c.hosts.Point), &hostpb.PointRequest{Host: id}, toHost)
}

func (c *grpcClient) RemoveHost(ctx context.Context, id string) error {
	_, err := c.hosts.Remove(ctx, &hostpb.RemoveRequest{Host: id})
	return wrap("remove host", err)
}

// --- point ---

func toPoint(p *machinepb.Point) *Point {
	out := &Point{
		ID: p.GetId(), Of: p.GetOf(), Name: p.GetName(), Labels: p.GetLabels(),
		Tags: p.GetTags(), Ready: p.GetReady(), Failed: p.GetFailed(),
	}
	if pin := p.GetPinned(); pin != nil {
		out.Pinned = true
	}
	if disks := p.GetDisks(); len(disks) > 0 {
		out.Disks = make(map[string]string, len(disks))
		for _, d := range disks {
			out.Disks[d.GetName()] = d.GetDisk()
		}
	}
	return out
}

func (c *grpcClient) CapturePoint(ctx context.Context, machineID string, d Described) (*Point, error) {
	p, err := c.machines.Capture(ctx, &machinectlpb.CaptureRequest{
		Machine: machineID, Described: described(d),
	})
	if err != nil {
		return nil, wrap("capture point", err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, c.waitTimeout)
	defer cancel()
	ready, err := call(waitCtx, func() (*machinepb.Point, error) {
		return c.points.Ready(waitCtx, &pointpb.ReadyRequest{Point: p.GetId()})
	})
	if err != nil {
		return nil, wrap("wait for point ready", err)
	}
	out := toPoint(ready)
	if out.Failed != "" {
		return out, fmt.Errorf("point %s can never become ready: %s", out.ID, out.Failed)
	}
	return out, nil
}

func (c *grpcClient) GetPoint(ctx context.Context, id string) (*Point, error) {
	return getOne(ctx, "get point", retried(c.points.Get), &pointpb.GetRequest{Point: id}, toPoint)
}

func (c *grpcClient) ListPoints(ctx context.Context, m *Matching) ([]*Point, error) {
	return listAll(ctx, "list points", retried(c.points.List), &pointpb.ListRequest{Matching: matching(m)},
		(*pointpb.ListAnswer).GetPoints, toPoint)
}

func (c *grpcClient) UpdatePoint(ctx context.Context, id string, d Described) (*Point, error) {
	return getOne(ctx, "update point", grpcCall(c.points.Update),
		&pointpb.UpdateRequest{Point: id, Described: described(d)}, toPoint)
}

func (c *grpcClient) PinPoint(ctx context.Context, id string, on []string) (*Point, error) {
	return getOne(ctx, "pin point", grpcCall(c.points.Pin), &pointpb.PinRequest{Point: id, On: on}, toPoint)
}

func (c *grpcClient) UnpinPoint(ctx context.Context, id string) (*Point, error) {
	return getOne(ctx, "unpin point", grpcCall(c.points.Unpin), &pointpb.UnpinRequest{Point: id}, toPoint)
}

func (c *grpcClient) RemovePoint(ctx context.Context, id string) error {
	_, err := c.points.Remove(ctx, &pointpb.RemoveRequest{Point: id})
	return wrap("remove point", err)
}

// --- public port ---

func toPort(p *clusterpb.PublicPort) *PublicPort {
	protocol := "tcp"
	if p.GetProtocol() == clusterpb.Protocol_PROTOCOL_UDP {
		protocol = "udp"
	}
	out := &PublicPort{
		ID: p.GetId(), Range: p.GetRange(), Address: p.GetAddress(), Port: p.GetPort(),
		Protocol: protocol, From: p.GetFrom(), Name: p.GetName(), Labels: p.GetLabels(),
		Tags: p.GetTags(),
	}
	if to := p.GetTo(); to != nil {
		out.Target = &PortTarget{MachineID: to.GetMachine(), Net: to.GetNet(), Port: to.GetPort()}
	}
	return out
}

func (c *grpcClient) AllocatePort(ctx context.Context, spec PublicPortSpec) (*PublicPort, error) {
	req := &portpb.AllocateRequest{
		Range:     spec.Range,
		Protocol:  clusterpb.Protocol_PROTOCOL_TCP,
		Described: described(spec.Described),
		Address:   strptr(spec.Address),
		To:        portTarget(spec.Target),
	}
	if spec.Protocol == "udp" {
		req.Protocol = clusterpb.Protocol_PROTOCOL_UDP
	} else if spec.Protocol != "" && spec.Protocol != "tcp" {
		return nil, fmt.Errorf("allocate port: protocol %q is not tcp or udp", spec.Protocol)
	}
	if spec.Port > 0 {
		req.Port = &machinepb.PortOrRange{PortOrRange: &machinepb.PortOrRange_Port{Port: spec.Port}}
	}
	if len(spec.From) > 0 {
		req.From = &machinepb.AddressBlocks{Blocks: spec.From}
	}
	p, err := c.ports.Allocate(ctx, req)
	if err != nil {
		return nil, wrap("allocate public port", err)
	}
	return toPort(p), nil
}

func portTarget(t *PortTarget) *clusterpb.Target {
	if t == nil {
		return nil
	}
	return &clusterpb.Target{Machine: t.MachineID, Net: t.Net, Port: t.Port}
}

func (c *grpcClient) GetPort(ctx context.Context, id string) (*PublicPort, error) {
	return getOne(ctx, "get public port", retried(c.ports.Get), &portpb.GetRequest{Port: id}, toPort)
}

func (c *grpcClient) ListPorts(ctx context.Context, m *Matching) ([]*PublicPort, error) {
	return listAll(ctx, "list public ports", retried(c.ports.List), &portpb.ListRequest{Matching: matching(m)},
		(*portpb.ListAnswer).GetPorts, toPort)
}

func (c *grpcClient) UpdatePort(ctx context.Context, id string, d Described) (*PublicPort, error) {
	return getOne(ctx, "update public port", grpcCall(c.ports.Update),
		&portpb.UpdateRequest{Port: id, Described: described(d)}, toPort)
}

func (c *grpcClient) PointPort(ctx context.Context, id string, target *PortTarget) (*PublicPort, error) {
	return getOne(ctx, "route public port", grpcCall(c.ports.Point),
		&portpb.PointRequest{Port: id, To: portTarget(target)}, toPort)
}

func (c *grpcClient) AllowPort(ctx context.Context, id string, from []string) (*PublicPort, error) {
	req := &portpb.AllowRequest{Port: id}
	if len(from) > 0 {
		req.From = &machinepb.AddressBlocks{Blocks: from}
	}
	return getOne(ctx, "allow public port", grpcCall(c.ports.Allow), req, toPort)
}

func (c *grpcClient) ReleasePort(ctx context.Context, id string) error {
	_, err := c.ports.Release(ctx, &portpb.ReleaseRequest{Port: id})
	return wrap("release public port", err)
}
