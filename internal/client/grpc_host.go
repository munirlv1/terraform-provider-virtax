package client

import (
	"context"
	"fmt"

	clusterpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/clusterpb"
	hostpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/hostpb"
)

// toHost maps a host. The mode sentinel keeps a newer cluster's mode from
// reading as http.
func toHost(h *clusterpb.Host) *Host {
	var mode string
	switch h.GetMode() {
	case clusterpb.Mode_MODE_HTTP:
		mode = "http"
	case clusterpb.Mode_MODE_TLS:
		mode = "tls"
	case clusterpb.Mode_MODE_PASS:
		mode = "pass"
	default:
		mode = unknownEnum(int32(h.GetMode()))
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
	// Keep the created host on a readiness error so the provider can
	// still record its ID in state and destroy can clean it up.
	created := toHost(h)
	waitCtx, cancel := context.WithTimeout(ctx, c.waitTimeout)
	defer cancel()
	ready, err := call(waitCtx, func() (*clusterpb.Host, error) {
		return c.hosts.Ready(waitCtx, &hostpb.ReadyRequest{Host: h.GetId()})
	})
	if err != nil {
		return created, wrap("wait for host ready", err)
	}
	return toHost(ready), nil
}

func (c *grpcClient) GetHost(ctx context.Context, id string) (*Host, error) {
	return getOne(ctx, "get host", retried(c.hosts.Get), &hostpb.GetRequest{Host: id}, toHost)
}

func (c *grpcClient) ListHosts(ctx context.Context, m *Matching) ([]*Host, error) {
	return listAll(ctx, "list hosts", retried(c.hosts.List), &hostpb.ListRequest{Matching: matching(m)},
		(*hostpb.ListAnswer).GetHosts, toHost)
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

// SetHostProxyProtocol turns PROXY protocol on or off for the host, in place.
func (c *grpcClient) SetHostProxyProtocol(ctx context.Context, id string, on bool) (*Host, error) {
	return getOne(ctx, "set host proxy_protocol", grpcCall(c.hosts.ProxyProtocol),
		&hostpb.ProxyProtocolRequest{Host: id, On: on}, toHost)
}

func (c *grpcClient) RemoveHost(ctx context.Context, id string) error {
	_, err := c.hosts.Remove(ctx, &hostpb.RemoveRequest{Host: id})
	return wrap("remove host", err)
}
