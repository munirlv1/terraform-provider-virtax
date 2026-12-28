package client

import (
	"context"
	"fmt"

	diskpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/diskpb"
	machinepb "github.com/munirlv1/terraform-provider-virtax/internal/gen/machinepb"
)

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
		Architecture: arch, Lost: d.GetLost(), Doubtful: d.GetDoubtful(),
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
	// Keep the created disk on a readiness error so the provider can
	// still record its ID in state and destroy can clean it up.
	created := toDisk(disk)
	waitCtx, cancel := context.WithTimeout(ctx, c.waitTimeout)
	defer cancel()
	ready, err := call(waitCtx, func() (*machinepb.Disk, error) {
		return c.disks.Ready(waitCtx, &diskpb.ReadyRequest{Disk: disk.GetId()})
	})
	if err != nil {
		return created, wrap("wait for disk ready", err)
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
