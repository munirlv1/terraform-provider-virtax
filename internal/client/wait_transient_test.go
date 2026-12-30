package client

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	clusterpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/clusterpb"
	machinepb "github.com/munirlv1/terraform-provider-virtax/internal/gen/machinepb"
)

// A transient blip (Unavailable) in the middle of a wait must not end the
// wait: the machine may reach its phase a moment later, and the wait's whole
// job is to outlive such blips. The wait keeps polling until its own deadline
// answers — here the phase arrives right after the blip, and the wait ends
// running, not failed.
func TestWaitMachinePhaseSurvivesUnavailableBlip(t *testing.T) {
	f := &eventCARig{streamStart: make(chan struct{}, 1), streamDone: make(chan struct{}, 1)}
	f.get = func(_ context.Context, call int) (*clusterpb.Placed, error) {
		switch call {
		case 1:
			return eventCAPlaced("mch_1", "blip", machinepb.Phase_PHASE_STOPPED), nil
		case 2:
			return nil, status.Error(codes.Unavailable, "server restarting")
		default:
			return eventCAPlaced("mch_1", "settled", machinepb.Phase_PHASE_RUNNING), nil
		}
	}
	// The event stream stays open but silent: the recovery must come from
	// the poll, not from an event.
	c := newEventCAClient(t, f, 30*time.Second)
	m, err := c.WaitMachinePhase(context.Background(), "mch_1", "running")
	if err != nil {
		t.Fatalf("wait = %v, want it to survive the Unavailable blip and end running", err)
	}
	if m == nil || m.Phase != "running" {
		t.Fatalf("machine = %+v, want the settled running machine", m)
	}
}

// A non-transient error still ends the wait at once: an Internal failure is
// not a blip a next poll would fix, and the caller needs the failure now.
func TestWaitMachinePhaseNonTransientEndsTheWait(t *testing.T) {
	f := &eventCARig{streamStart: make(chan struct{}, 1), streamDone: make(chan struct{}, 1)}
	f.get = func(_ context.Context, call int) (*clusterpb.Placed, error) {
		if call == 1 {
			return eventCAPlaced("mch_1", "last-known", machinepb.Phase_PHASE_STOPPED), nil
		}
		return nil, status.Error(codes.Internal, "poll exploded")
	}
	c := newEventCAClient(t, f, 30*time.Second)
	m, err := c.WaitMachinePhase(context.Background(), "mch_1", "running")
	if err == nil || !strings.Contains(err.Error(), "poll exploded") {
		t.Fatalf("error = %v, want the Internal poll failure at once", err)
	}
	if m == nil || m.Phase != "stopped" {
		t.Fatalf("machine = %+v, want last-known machine retained", m)
	}
	_ = errors.Is
}
