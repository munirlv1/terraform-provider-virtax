package client

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	clusterpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/clusterpb"
	machinectlpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/machinepb"
)

// stalledGetMachines answers Get by blocking until the call context ends:
// a server that accepted the RPC and never answers.
type stalledGetMachines struct {
	machinectlpb.UnimplementedMachineServer
	started chan struct{}
}

func (s *stalledGetMachines) Get(ctx context.Context, req *machinectlpb.GetRequest) (*clusterpb.Placed, error) {
	select {
	case s.started <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

// TestUnaryDeadlineBoundsStalledGet ensures a unary Get that the server never
// answers returns at the client's call deadline, not never. Wait paths bound
// themselves with waitTimeout; this covers the plain Get/List/Update/Delete
// calls whose context carries no deadline of its own.
func TestUnaryDeadlineBoundsStalledGet(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := grpc.NewServer()
	machines := &stalledGetMachines{started: make(chan struct{}, 1)}
	machinectlpb.RegisterMachineServer(srv, machines)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() {
		srv.Stop()
		_ = lis.Close()
	})

	dialed, err := Dial(Config{Endpoint: lis.Addr().String(), CallTimeout: 100 * time.Millisecond})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	start := time.Now()
	_, err = dialed.GetMachine(context.Background(), "mch_1")
	elapsed := time.Since(start)
	if status.Code(err) != codes.DeadlineExceeded {
		t.Fatalf("error = %v, want deadline exceeded", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("stalled Get returned after %s, want the 100ms call deadline", elapsed)
	}
	select {
	case <-machines.started:
	default:
		t.Fatal("the Get never reached the server")
	}

	// A context that already carries a deadline keeps it: the interceptor
	// must not extend it.
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start = time.Now()
	_, err = dialed.GetMachine(ctx, "mch_1")
	if status.Code(err) != codes.DeadlineExceeded && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want the context's own deadline", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("call with its own deadline returned after %s, want ~50ms", elapsed)
	}
}
