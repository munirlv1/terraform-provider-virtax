package client

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	clusterctlpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/clusterpb"
)

// The reopen backoff's contract, at a small time scale so the tests stay
// quick (the logic is scale-free):
//
//   - the wait is delay plus jitter, never past max including the jitter
//     (the original delay+jitter form could wait ~2× the cap);
//   - the returned delay doubles until it reaches the cap;
//   - a cancelled context ends the wait at once.

func TestEventReopenBackoffWaitNeverExceedsCap(t *testing.T) {
	t.Parallel()
	const delay, max = 20 * time.Millisecond, 50 * time.Millisecond
	for i := 0; i < 40; i++ {
		start := time.Now()
		next := eventReopenBackoff(context.Background(), delay, max)
		if waited := time.Since(start); waited > max+100*time.Millisecond {
			t.Fatalf("wait %v exceeds the %v cap (with slop)", waited, max)
		}
		if next != 2*delay {
			t.Fatalf("next delay = %v, want the doubled %v (the cap does not shorten a below-cap delay)", next, 2*delay)
		}
	}
}

// delay == max is the state the escalation settles in (the next delay is
// min(2*delay, max)): every raw delay+jitter wait is at or past the cap, so
// the clamp fires and the wait is exactly the cap. The cap-branch of
// eventReopenBackoff is otherwise never touched: with a delay well below
// max the jitter spread over the interval stays under it.
func TestEventReopenBackoffDelayAtCapWaitsExactlyTheCap(t *testing.T) {
	t.Parallel()
	const delay, max = 60 * time.Millisecond, 60 * time.Millisecond
	for i := 0; i < 5; i++ {
		start := time.Now()
		next := eventReopenBackoff(context.Background(), delay, max)
		waited := time.Since(start)
		// The clamp holds every wait at exactly max: never under it (the
		// raw wait is delay+jitter >= delay == max) and never past it
		// (with slop for timer scheduling).
		if waited < max-2*time.Millisecond {
			t.Fatalf("wait %v is below the %v cap, want the clamp to hold it at the cap", waited, max)
		}
		if waited > max+100*time.Millisecond {
			t.Fatalf("wait %v exceeds the %v cap (with slop)", waited, max)
		}
		if next != max {
			t.Fatalf("next delay = %v, want the cap %v (a delay at the cap stays there)", next, max)
		}
	}
}

func TestEventReopenBackoffEscalates(t *testing.T) {
	t.Parallel()
	const first, max = 10 * time.Millisecond, 160 * time.Millisecond
	start := time.Now()
	next := eventReopenBackoff(context.Background(), first, max)
	if waited := time.Since(start); waited > 2*first+50*time.Millisecond {
		t.Fatalf("first wait %v, want at most one doubled delay", waited)
	}
	if next != 2*first {
		t.Fatalf("next delay = %v, want %v", next, 2*first)
	}
	// Doubling on from there reaches the cap without exceeding it.
	for next < max {
		prev := next
		next = eventReopenBackoff(context.Background(), next, max)
		if want := min(2*prev, max); next != want {
			t.Fatalf("next delay = %v, want %v", next, want)
		}
	}
	if next != max {
		t.Fatalf("escalation stopped at %v, want the cap %v", next, max)
	}
}

func TestEventReopenBackoffReturnsEarlyOnCancel(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	next := eventReopenBackoff(ctx, 5*time.Second, 5*time.Second)
	if time.Since(start) > 100*time.Millisecond {
		t.Fatalf("cancelled wait took %v, want an immediate return", time.Since(start))
	}
	if next != 5*time.Second {
		t.Fatalf("next delay = %v, want the cap 5s", next)
	}
}

// The regression this file guards: the reopen delay escalates across
// consecutive drops of a flapping stream instead of starting over at
// eventReopenDelay on every drop. Scripted through the real follow loop:
// the first stream delivers one event and dies with a transient error,
// every later stream just dies, so nothing resets the escalation. Count the
// streams the follower opens in a fixed window and compare with what a
// reset-per-drop delay would produce.
func TestFollowMachineEventsReopenEscalatesAcrossDrops(t *testing.T) {
	f := &eventCARig{}
	f.events = func(call int, _ *clusterctlpb.EventsRequest, stream grpc.ServerStreamingServer[clusterctlpb.Event]) error {
		if call == 1 {
			// The one event that arms the replay cursor and would (later)
			// reset the escalation; the drop that follows starts it.
			if err := stream.Send(eventCAPhase("mch_1", 1)); err != nil {
				return err
			}
		}
		return status.Error(codes.Unavailable, "scripted drop")
	}
	c := newEventCAClient(t, f, time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	follower, err := c.openMachineEvents(ctx, "mch_1")
	if err != nil {
		t.Fatalf("open event follower: %v", err)
	}
	defer follower.close()

	// Consume the first event; drops begin after it.
	first := eventCAReceive(t, follower.events)
	if first.err != nil {
		t.Fatalf("first event: %v", first.err)
	}

	const window = 2 * time.Second
	deadline := time.Now().Add(window)
	for time.Now().Before(deadline) {
		select {
		case _, ok := <-follower.events:
			if !ok {
				t.Fatal("follower closed early")
			}
		case <-time.After(time.Until(deadline)):
		}
	}
	cancel()

	f.mu.Lock()
	streams := len(f.requests)
	f.mu.Unlock()
	// Correct escalation: waits of ~0.1-0.2, 0.2-0.4, 0.4-0.8, 0.8-1.6s put
	// the initial stream plus at most four reopens inside 2s (five at
	// zero jitter). A reset-per-drop delay waits ~0.1-0.2s every time and
	// opens well over ten.
	if streams > 6 {
		t.Fatalf("event streams in %v = %d, want an escalating reopen delay to hold it at 6 or fewer",
			window, streams)
	}
	if streams < 2 {
		t.Fatalf("event streams in %v = %d, want at least the initial stream and one reopen",
			window, streams)
	}
}
