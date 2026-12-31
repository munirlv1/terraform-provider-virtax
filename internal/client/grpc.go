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
// A non-empty APIKey is sent as "authorization: Bearer <key>" metadata on
// calls, the same proof vx reads from VIRTAX_API_KEY. An empty key installs
// no authentication interceptor.
type Config struct {
	Endpoint    string
	APIKey      string
	CACertFile  string // optional CA bundle for a cluster-private CA
	WaitTimeout time.Duration
	// CallTimeout bounds a single unary RPC when its context carries no
	// deadline of its own, so a server that accepts a Get or Create and
	// never answers cannot hold Terraform forever. Wait paths already run
	// under WaitTimeout; 0 means the default.
	CallTimeout time.Duration
}

type grpcClient struct {
	plaintext    bool // the endpoint is not https://, so calls are not encrypted
	waitTimeout  time.Duration
	callTimeout  time.Duration
	pollInterval time.Duration
	networks     networkpb.NetworkClient
	disks        diskpb.DiskClient
	machines     machinectlpb.MachineClient
	hosts        hostpb.HostClient
	points       pointpb.PointClient
	ports        portpb.PortClient
	cluster      clusterctlpb.ClusterClient
	secrets      secretpb.SecretClient
	registries   registrypb.RegistryCredentialClient
	gateways     gatewaypb.GatewayClient
	insides      insidepb.InsideClient
}

// defaultCallTimeout bounds one unary RPC. It must sit above every
// legitimate unary call: a create that waits for readiness on the same
// context, a capture, a remove of a large disk — while still catching a
// server that accepted the call and never answers. The wait paths bound
// themselves with waitTimeout and are unaffected.
const defaultCallTimeout = 5 * time.Minute

// callDeadline returns the deadline one unary call should carry: the
// context's own when it has one (wait paths and tests set theirs), the
// configured call timeout otherwise.
func (c *grpcClient) callDeadline(ctx context.Context) (time.Time, bool) {
	if deadline, ok := ctx.Deadline(); ok {
		return deadline, true
	}
	wait := c.callTimeout
	if wait <= 0 {
		wait = defaultCallTimeout
	}
	return time.Now().Add(wait), true
}

// unaryDeadline is the client interceptor that gives every unary RPC a
// deadline when its context carries none, so a stalled Get, Create, Update
// or Delete cannot outlive it. Streams (the event follower) are not bounded
// here: the wait paths own their lifetimes.
func (c *grpcClient) unaryDeadline() grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, callOpts ...grpc.CallOption) error {
		if _, hasDeadline := ctx.Deadline(); !hasDeadline {
			deadline, _ := c.callDeadline(ctx)
			var cancel context.CancelFunc
			ctx, cancel = context.WithDeadline(ctx, deadline)
			defer cancel()
		}
		return invoker(ctx, method, req, reply, cc, callOpts...)
	}
}

// Dial opens a client for cfg. It returns an error when the endpoint is
// malformed or the CA bundle cannot be read; the connection itself is
// established lazily by gRPC, so an unreachable cluster surfaces on the
// first call, not here.
func Dial(cfg Config) (Client, error) {
	return dial(cfg, nil)
}

func dial(cfg Config, caPEM []byte) (Client, error) {
	target, creds, err := dialTargetCA(cfg, caPEM)
	if err != nil {
		return nil, err
	}
	c := &grpcClient{
		plaintext:    !strings.HasPrefix(strings.TrimSpace(cfg.Endpoint), "https://"),
		waitTimeout:  cfg.WaitTimeout,
		callTimeout:  cfg.CallTimeout,
		pollInterval: 5 * time.Second,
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
	// The deadline and auth interceptors are chained, not set as two
	// WithUnaryInterceptor options: gRPC keeps one interceptor per dial and a
	// second option would silently replace the first, dropping the per-RPC
	// deadline from every dial that carries an API key.
	unary := []grpc.UnaryClientInterceptor{c.unaryDeadline()}
	if cfg.APIKey != "" {
		unary = append(unary,
			func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, callOpts ...grpc.CallOption) error {
				ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+cfg.APIKey)
				return invoker(ctx, method, req, reply, cc, callOpts...)
			})
		opts = append(opts, grpc.WithChainStreamInterceptor(
			func(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, callOpts ...grpc.CallOption) (grpc.ClientStream, error) {
				ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+cfg.APIKey)
				return streamer(ctx, desc, cc, method, callOpts...)
			}))
	}
	opts = append(opts, grpc.WithChainUnaryInterceptor(unary...))
	conn, err := grpc.NewClient(target, opts...)
	if err != nil {
		return nil, fmt.Errorf("dial virtax API %q: %w", cfg.Endpoint, err)
	}
	wait := cfg.WaitTimeout
	if wait <= 0 {
		wait = 10 * time.Minute
	}
	c.waitTimeout = wait
	c.networks = networkpb.NewNetworkClient(conn)
	c.disks = diskpb.NewDiskClient(conn)
	c.machines = machinectlpb.NewMachineClient(conn)
	c.hosts = hostpb.NewHostClient(conn)
	c.points = pointpb.NewPointClient(conn)
	c.ports = portpb.NewPortClient(conn)
	c.cluster = clusterctlpb.NewClusterClient(conn)
	c.secrets = secretpb.NewSecretClient(conn)
	c.registries = registrypb.NewRegistryCredentialClient(conn)
	c.gateways = gatewaypb.NewGatewayClient(conn)
	c.insides = insidepb.NewInsideClient(conn)
	return c, nil
}

func dialTarget(cfg Config) (string, credentials.TransportCredentials, error) {
	return dialTargetCA(cfg, nil)
}

// validPort reports whether p is a port number in 1-65535.
func validPort(p string) bool {
	n, err := strconv.Atoi(p)
	return err == nil && n >= 1 && n <= 65535
}

func dialTargetCA(cfg Config, caPEM []byte) (string, credentials.TransportCredentials, error) {
	ep := strings.TrimSpace(cfg.Endpoint)
	if ep == "" {
		return "", nil, fmt.Errorf("no endpoint: set provider endpoint or VIRTAX_API")
	}
	if i := strings.IndexAny(ep, "?#"); i >= 0 {
		return "", nil, fmt.Errorf("endpoint %q: no query or fragment allowed, want https://host[:port], a bare host, or host:port", ep)
	}
	if strings.HasPrefix(ep, "https://") {
		host := strings.TrimSuffix(strings.TrimPrefix(ep, "https://"), "/")
		if host == "" {
			return "", nil, fmt.Errorf("endpoint %q: host is empty, want https://host[:port]", ep)
		}
		if strings.Contains(host, "@") {
			return "", nil, fmt.Errorf("endpoint %q: userinfo (user:pass@host) is not supported, want https://host[:port]", ep)
		}
		if strings.Contains(host, "/") {
			return "", nil, fmt.Errorf("endpoint %q: no path allowed, want https://host[:port]", ep)
		}
		// https://host:port is TLS on that port, with the bare host for
		// certificate verification; https://host is TLS on 443.
		port := "443"
		if h, p, err := net.SplitHostPort(host); err == nil {
			if h == "" {
				return "", nil, fmt.Errorf("endpoint %q: host is empty, want https://host[:port]", ep)
			}
			if !validPort(p) {
				return "", nil, fmt.Errorf("endpoint %q: port %q is not a number in 1-65535", ep, p)
			}
			host, port = h, p
		} else if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
			host = host[1 : len(host)-1]
			if host == "" {
				return "", nil, fmt.Errorf("endpoint %q: host is empty, want https://[host][:port]", ep)
			}
		}
		tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host}
		if cfg.CACertFile != "" {
			if caPEM == nil {
				var err error
				caPEM, err = os.ReadFile(cfg.CACertFile)
				if err != nil {
					return "", nil, fmt.Errorf("read ca_cert_file: %w", err)
				}
			}
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(caPEM) {
				return "", nil, fmt.Errorf("ca_cert_file %q holds no certificate", cfg.CACertFile)
			}
			tlsCfg.RootCAs = pool
		}
		return net.JoinHostPort(host, port), credentials.NewTLS(tlsCfg), nil
	}
	if strings.Contains(ep, "://") {
		return "", nil, fmt.Errorf("endpoint %q: want https://host, https://host:port, a bare host, or host:port", ep)
	}
	if strings.Contains(ep, "@") {
		return "", nil, fmt.Errorf("endpoint %q: userinfo (user:pass@host) is not supported, want a bare host or host:port", ep)
	}
	if h, p, err := net.SplitHostPort(ep); err == nil {
		if h == "" {
			return "", nil, fmt.Errorf("endpoint %q: host is empty, want a bare host or host:port", ep)
		}
		if !validPort(p) {
			return "", nil, fmt.Errorf("endpoint %q: port %q is not a number in 1-65535", ep, p)
		}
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

// ClusterVersion asks the cluster for its build and rule version — the
// provider's Configure grounding: it learns who it talks to before the
// first resource call, and warns when the build is older than what this
// provider was verified against.
func (c *grpcClient) ClusterVersion(ctx context.Context) (*ClusterVersion, error) {
	ans, err := c.cluster.Version(ctx, &clusterctlpb.VersionRequest{})
	if err != nil {
		return nil, wrap("read cluster version", err)
	}
	out := &ClusterVersion{Build: ans.GetBuild(), Rules: ans.GetRules(), Differing: ans.GetDiffering()}
	if ans.GetRaise() != nil {
		out.Raising = true
	}
	return out, nil
}

// CallTimeout returns the per-RPC deadline unary calls run under when their
// context carries none: what the provider block's call_timeout_seconds
// wired in, or the default when nothing did.
func (c *grpcClient) CallTimeout() time.Duration { return c.callTimeout }

// unknownEnum is the sentinel an enum translation returns for a wire value
// the vendored protos do not define — a cluster newer than this provider. It
// is never equal to an old value, so nothing downstream can mistake it for
// stopped, http, tcp, oci, x86_64, allow or a sibling: the provider shows it
// as drift instead of acting on a guessed meaning.
func unknownEnum(v int32) string { return fmt.Sprintf("unknown(%d)", v) }

// IsUnknownEnum reports whether s is that sentinel. Callers must not infer a
// phase move or any other action from a value it matches.
func IsUnknownEnum(s string) bool { return strings.HasPrefix(s, "unknown(") }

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

// getOneE is getOne for a mapping that can fail — a fail-closed translation
// of an object this build cannot fully read (an unknown egress variant, say).
func getOneE[Req any, Res any, R any](ctx context.Context, verb string, rpc func(context.Context, Req) (Res, error),
	req Req, to func(Res) (R, error)) (R, error) {
	var zero R
	res, err := rpc(ctx, req)
	if err != nil {
		return zero, wrap(verb, err)
	}
	out, err := to(res)
	if err != nil {
		return zero, fmt.Errorf("%s: %w", verb, err)
	}
	return out, nil
}

// listAllE is listAll for a mapping that can fail; one unreadable item fails
// the whole list, so a shorter answer never stands in for the cluster's.
func listAllE[Req any, Res any, Item any, R any](ctx context.Context, verb string,
	rpc func(context.Context, Req) (Res, error), req Req,
	items func(Res) []Item, to func(Item) (R, error)) ([]R, error) {
	answer, err := rpc(ctx, req)
	if err != nil {
		return nil, wrap(verb, err)
	}
	var out []R
	for _, it := range items(answer) {
		r, err := to(it)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", verb, err)
		}
		out = append(out, r)
	}
	return out, nil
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
