package client

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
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

// TestUnaryDeadlineBoundsStalledGetWithAPIKey guards the interceptor chain:
// the auth interceptor must join the deadline one, not replace it. A dial
// that carries an API key used to lose the per-RPC deadline, so a server
// that accepted a call and never answers held Terraform forever.
func TestUnaryDeadlineBoundsStalledGetWithAPIKey(t *testing.T) {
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

	dialed, err := Dial(Config{Endpoint: lis.Addr().String(), APIKey: "vk_test", CallTimeout: 100 * time.Millisecond})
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
		t.Fatalf("stalled Get with an API key returned after %s, want the 100ms call deadline", elapsed)
	}
	select {
	case <-machines.started:
	default:
		t.Fatal("the Get never reached the server")
	}
}

// TestUnaryDeadlineKeepsAPIKeyMetadata ensures the chained auth interceptor
// still sends its header when the deadline interceptor wrapped it.
func TestUnaryDeadlineKeepsAPIKeyMetadata(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	type authKey struct{}
	var got context.Context
	srv := grpc.NewServer(grpc.ChainUnaryInterceptor(
		func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			got = ctx
			return handler(ctx, req)
		},
	))
	machinectlpb.RegisterMachineServer(srv, &machinectlpb.UnimplementedMachineServer{})
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() {
		srv.Stop()
		_ = lis.Close()
	})

	dialed, err := Dial(Config{Endpoint: lis.Addr().String(), APIKey: "vk_test"})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if _, err := dialed.GetMachine(context.Background(), "mch_missing"); err == nil {
		t.Fatal("GetMachine against an unimplemented server succeeded")
	}
	if got == nil {
		t.Fatal("the call never reached the server")
	}
	if md, _ := metadata.FromIncomingContext(got); len(md.Get("authorization")) == 0 {
		t.Fatal("the authorization header did not reach the server")
	}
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

// TestUnaryDeadlineBoundsStalledGetInsideWait guards call_timeout inside the
// wait path: the wait's context carries the wait deadline, so a stalled Get
// inside a wait must return at the wait's deadline — never earlier (a
// shorter call_timeout must not cut a poll the wait itself bounds) and the
// wait must keep polling after a stalled poll is cut.
func TestUnaryDeadlineBoundsStalledGetInsideWait(t *testing.T) {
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

	dialed, err := Dial(Config{Endpoint: lis.Addr().String(), WaitTimeout: 300 * time.Millisecond, CallTimeout: 5 * time.Minute})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	start := time.Now()
	_, err = dialed.WaitMachinePhase(context.Background(), "mch_1", "running")
	elapsed := time.Since(start)
	// The wait's own deadline (300ms) bounds it, not the 5-minute call
	// timeout and not never: the stalled poll inside the wait is cut by the
	// wait deadline.
	if status.Code(err) != codes.DeadlineExceeded && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want the wait deadline", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("wait with a stalled Get returned after %s, want the 300ms wait deadline", elapsed)
	}
	select {
	case <-machines.started:
	default:
		t.Fatal("the wait's Get never reached the server")
	}
}
