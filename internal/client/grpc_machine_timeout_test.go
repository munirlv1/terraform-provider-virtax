package client

import (
	"context"
	"errors"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	clusterpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/clusterpb"
	clusterctlpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/clusterpb"
	machinepb "github.com/munirlv1/terraform-provider-virtax/internal/gen/machinepb"
)

// TestWaitTimeoutBoundsStalledEventHeader ensures a server that accepts the
// Events stream but never sends headers cannot hold a wait past waitTimeout.
// Before the operation-scoped timeout, startup used a fixed 10s cap instead.
func TestWaitTimeoutBoundsStalledEventHeader(t *testing.T) {
	headerGate := make(chan struct{})
	f := &eventCARig{headerGate: headerGate, streamStart: make(chan struct{}, 1), streamDone: make(chan struct{}, 1)}
	f.get = func(context.Context, int) (*clusterpb.Placed, error) {
		return eventCAPlaced("mch_1", "last-known", machinepb.Phase_PHASE_STOPPED), nil
	}
	c := newEventCAClient(t, f, 50*time.Millisecond)
	start := time.Now()
	_, err := c.WaitMachinePhase(context.Background(), "mch_1", "running")
	elapsed := time.Since(start)
	close(headerGate)
	if status.Code(err) != codes.DeadlineExceeded && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want deadline exceeded", err)
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("stalled event header returned after %s, want the 50ms wait bound", elapsed)
	}
	// The initial Get and follower startup share the timeout. Last-known state
	// may be returned if the read wins that race; startup failure returns nil.
	eventCAWaitSignal(t, f.streamStart, "event stream handler")
	eventCAWaitSignal(t, f.streamDone, "event follower cleanup")
}

// TestWaitTimeoutBoundsStalledMutation ensures the mutation RPC runs on the
// same bounded context as the wait, so a server that never answers Resume or
// Wake cannot hang the call past waitTimeout.
func TestWaitTimeoutBoundsStalledMutation(t *testing.T) {
	for _, tc := range []struct {
		name string
		call func(*grpcClient) (*Machine, error)
	}{
		{
			name: "resume",
			call: func(c *grpcClient) (*Machine, error) {
				return c.ResumeMachine(context.Background(), "mch_1")
			},
		},
		{
			name: "wake",
			call: func(c *grpcClient) (*Machine, error) {
				return c.WakeMachine(context.Background(), "mch_1")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &eventCARig{mutationStalled: true, streamDone: make(chan struct{}, 1)}
			f.get = func(context.Context, int) (*clusterpb.Placed, error) {
				return eventCAPlaced("mch_1", "last-known", machinepb.Phase_PHASE_STOPPED), nil
			}
			f.events = func(_ int, _ *clusterctlpb.EventsRequest, stream grpc.ServerStreamingServer[clusterctlpb.Event]) error {
				<-stream.Context().Done()
				return nil
			}
			c := newEventCAClient(t, f, 50*time.Millisecond)
			start := time.Now()
			m, err := tc.call(c)
			elapsed := time.Since(start)
			if status.Code(err) != codes.DeadlineExceeded && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("error = %v, want deadline exceeded", err)
			}
			if elapsed > 500*time.Millisecond {
				t.Fatalf("stalled mutation returned after %s, want the 50ms wait bound", elapsed)
			}
			if m != nil {
				t.Fatalf("machine = %+v, want nil when the mutation never answered", m)
			}
			eventCAWaitSignal(t, f.streamDone, "event follower cleanup")
		})
	}
}
