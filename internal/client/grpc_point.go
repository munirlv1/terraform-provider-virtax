package client

import (
	"context"
	"fmt"

	machinectlpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/machinepb"
	pointpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/pointpb"
	machinepb "github.com/munirlv1/terraform-provider-virtax/internal/gen/machinepb"
)

func toPoint(p *machinepb.Point) *Point {
	out := &Point{
		ID: p.GetId(), Of: p.GetOf(), Name: p.GetName(), Labels: p.GetLabels(),
		Tags: p.GetTags(), Ready: p.GetReady(), Failed: p.GetFailed(),
		Doubtful: p.GetDoubtful(),
		Inside:   insideFromProto(p.GetInside()),
	}
	if shape := p.GetShape(); shape != nil {
		out.Kind = "oci"
		if shape.GetKind() == machinepb.Kind_KIND_EFI {
			out.Kind = "efi"
		}
		out.CPUs, out.MemoryBytes = shape.GetCpus(), shape.GetMemory()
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
	// Keep the captured point on a readiness error so the provider can
	// still record its ID in state and destroy can clean it up.
	created := toPoint(p)
	waitCtx, cancel := context.WithTimeout(ctx, c.waitTimeout)
	defer cancel()
	ready, err := call(waitCtx, func() (*machinepb.Point, error) {
		return c.points.Ready(waitCtx, &pointpb.ReadyRequest{Point: p.GetId()})
	})
	if err != nil {
		return created, wrap("wait for point ready", err)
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
