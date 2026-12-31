package client

import (
	"context"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"

	clusterpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/clusterpb"
	portpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/portpb"
)

// AllowPort must always carry the From wrapper, an empty list included. The
// cluster reads an omitted wrapper and an explicit empty wrapper alike as
// "everyone may reach this port" (Allow replaces the list outright), so the
// wrapper must ride along on every allow: a server that ever reads the
// omitted field as "leave the list alone" would keep a wider list live
// instead of the clear the caller asked for. An explicit empty wrapper keeps
// that server honest while meaning the same "everyone" on today's build.
func TestAllowPortSendsEmptyWrapper(t *testing.T) {
	var got *portpb.AllowRequest
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %s", err)
	}
	srv := grpc.NewServer()
	portpb.RegisterPortServer(srv, &allowRecorder{seen: &got})
	go func() { _ = srv.Serve(lis) }()
	defer srv.Stop()

	c, err := Dial(Config{Endpoint: lis.Addr().String(), WaitTimeout: 5 * time.Second, CallTimeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("dial: %s", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if _, err := c.AllowPort(ctx, "prt_1", nil); err != nil {
		t.Fatalf("allow with nil from: %v", err)
	}
	if got == nil || got.From == nil {
		t.Fatalf("Allow request carried no From wrapper: %+v", got)
	}
	if len(got.From.Blocks) != 0 {
		t.Errorf("clearing from sent %d blocks, want an explicit empty wrapper", len(got.From.Blocks))
	}

	if _, err := c.AllowPort(ctx, "prt_1", []string{"10.0.0.0/8"}); err != nil {
		t.Fatalf("allow with from: %v", err)
	}
	if len(got.From.Blocks) != 1 || got.From.Blocks[0] != "10.0.0.0/8" {
		t.Errorf("from blocks = %+v, want the one CIDR", got.From.Blocks)
	}
}

type allowRecorder struct {
	portpb.UnimplementedPortServer
	seen         *(*portpb.AllowRequest)
	allocateSeen *(*portpb.AllocateRequest)
}

func (a *allowRecorder) Allow(ctx context.Context, req *portpb.AllowRequest) (*clusterpb.PublicPort, error) {
	*a.seen = req
	return &clusterpb.PublicPort{Id: req.GetPort()}, nil
}

func (a *allowRecorder) Allocate(ctx context.Context, req *portpb.AllocateRequest) (*clusterpb.PublicPort, error) {
	*a.allocateSeen = req
	return &clusterpb.PublicPort{Id: "prt_1", From: req.GetFrom().GetBlocks()}, nil
}

// AllocatePort follows the same wrapper rule as AllowPort: a configured
// from = [] must reach the wire as an explicit empty wrapper, not as the
// omitted field, so both RPCs say the same thing about the list they mean.
// Omission in the wire sense stays what an omitted configuration means on
// the provider level: the cluster's default, everyone.
func TestAllocatePortSendsEmptyWrapperForEmptyFrom(t *testing.T) {
	var got *portpb.AllocateRequest
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %s", err)
	}
	srv := grpc.NewServer()
	portpb.RegisterPortServer(srv, &allowRecorder{allocateSeen: &got})
	go func() { _ = srv.Serve(lis) }()
	defer srv.Stop()

	c, err := Dial(Config{Endpoint: lis.Addr().String(), WaitTimeout: 5 * time.Second, CallTimeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("dial: %s", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if _, err := c.AllocatePort(ctx, PublicPortSpec{Range: "ports", Protocol: "tcp", From: []string{}}); err != nil {
		t.Fatalf("allocate with empty from: %v", err)
	}
	if got == nil || got.From == nil {
		t.Fatalf("Allocate request carried no From wrapper: %+v", got)
	}
	if len(got.From.Blocks) != 0 {
		t.Errorf("from = [] sent %d blocks, want an explicit empty wrapper", len(got.From.Blocks))
	}

	if _, err := c.AllocatePort(ctx, PublicPortSpec{Range: "ports", Protocol: "tcp", From: []string{"10.0.0.0/8"}}); err != nil {
		t.Fatalf("allocate with from: %v", err)
	}
	if len(got.From.Blocks) != 1 || got.From.Blocks[0] != "10.0.0.0/8" {
		t.Errorf("from blocks = %+v, want the one CIDR", got.From.Blocks)
	}
}
