package client

import (
	"context"

	networkpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/networkpb"
	machinepb "github.com/munirlv1/terraform-provider-virtax/internal/gen/machinepb"
)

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
