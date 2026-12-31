package client

import (
	"context"
	"fmt"

	clusterpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/clusterpb"
	portpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/portpb"
	machinepb "github.com/munirlv1/terraform-provider-virtax/internal/gen/machinepb"
)

func toPort(p *clusterpb.PublicPort) *PublicPort {
	var protocol string
	switch p.GetProtocol() {
	case clusterpb.Protocol_PROTOCOL_TCP:
		protocol = "tcp"
	case clusterpb.Protocol_PROTOCOL_UDP:
		protocol = "udp"
	default:
		protocol = unknownEnum(int32(p.GetProtocol()))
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
	} else {
		// Same wrapper rule as AllowPort below: the cluster reads an omitted
		// From and an explicit empty wrapper alike as "everyone may reach
		// this port", so an empty configured from = [] must still travel as
		// the wrapper, not as the unset field.
		req.From = &machinepb.AddressBlocks{}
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
	// Always send the wrapper, empty included. Verified against the cluster
	// (build d1c2a2fb, rules 16): Allow replaces the allow-list outright —
	// an omitted From clears it exactly like an explicit empty wrapper, and
	// an empty list means EVERYONE may reach the port (the console's own
	// editor says "Leave empty to let everyone in", and the ingress datapath
	// drops callers only when a non-empty list does not match). Sending the
	// wrapper keeps the RPC explicit about the list it means, on this build
	// and on any that ever reads an omitted wrapper as "leave the list
	// alone".
	req.From = &machinepb.AddressBlocks{Blocks: from}
	return getOne(ctx, "allow public port", grpcCall(c.ports.Allow), req, toPort)
}

func (c *grpcClient) ReleasePort(ctx context.Context, id string) error {
	_, err := c.ports.Release(ctx, &portpb.ReleaseRequest{Port: id})
	return wrap("release public port", err)
}
