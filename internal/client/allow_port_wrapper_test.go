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

// AllowPort must always carry the From wrapper, an empty list included: an
// omitted wrapper is the proto's unset, which reads as "leave the list
// alone" — the opposite of the clear the caller asked for.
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
	seen *(*portpb.AllowRequest)
}

func (a *allowRecorder) Allow(ctx context.Context, req *portpb.AllowRequest) (*clusterpb.PublicPort, error) {
	*a.seen = req
	return &clusterpb.PublicPort{Id: req.GetPort()}, nil
}
