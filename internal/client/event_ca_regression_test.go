package client

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	clusterpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/clusterpb"
	clusterctlpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/clusterpb"
	machinectlpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/machinepb"
	machinepb "github.com/munirlv1/terraform-provider-virtax/internal/gen/machinepb"
)

// eventCARig is independent of reviewFake so these tests can script stream
// reconnects and machine mutations without changing the existing fake.
type eventCARig struct {
	mu sync.Mutex

	get          func(context.Context, int) (*clusterpb.Placed, error)
	getCalls     int
	createCalled chan struct{}
	resumeErr    error
	wakeErr      error
	// mutationStalled makes Resume and Wake block until their call context
	// ends, to test that the wait timeout bounds the mutation itself.
	mutationStalled bool
	resumeIDs       []string
	wakeIDs         []string
	wakeCalled      chan struct{}
	events          func(int, *clusterctlpb.EventsRequest, grpc.ServerStreamingServer[clusterctlpb.Event]) error
	eventsStartErr  error
	requests        []*clusterctlpb.EventsRequest
	streamStart     chan struct{}
	streamDone      chan struct{}
	headerGate      chan struct{}
}

type eventCAMachines struct {
	machinectlpb.UnimplementedMachineServer
	f *eventCARig
}

func (s *eventCAMachines) Get(ctx context.Context, req *machinectlpb.GetRequest) (*clusterpb.Placed, error) {
	s.f.mu.Lock()
	s.f.getCalls++
	call := s.f.getCalls
	get := s.f.get
	s.f.mu.Unlock()
	if get != nil {
		return get(ctx, call)
	}
	return &clusterpb.Placed{Id: req.GetMachine()}, nil
}

func (s *eventCAMachines) Create(_ context.Context, _ *machinectlpb.CreateRequest) (*clusterpb.Placed, error) {
	s.f.mu.Lock()
	called := s.f.createCalled
	s.f.mu.Unlock()
	eventCASignal(called)
	return eventCAPlaced("mch_created", "created", machinepb.Phase_PHASE_STOPPED), nil
}

func (s *eventCAMachines) Resume(ctx context.Context, req *machinectlpb.ResumeRequest) (*clusterpb.Wanted, error) {
	s.f.mu.Lock()
	s.f.resumeIDs = append(s.f.resumeIDs, req.GetMachine())
	err := s.f.resumeErr
	stalled := s.f.mutationStalled
	s.f.mu.Unlock()
	if stalled {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	return &clusterpb.Wanted{Machine: req.GetMachine()}, nil
}

func (s *eventCAMachines) Wake(ctx context.Context, req *machinectlpb.WakeRequest) (*clusterpb.Wanted, error) {
	s.f.mu.Lock()
	s.f.wakeIDs = append(s.f.wakeIDs, req.GetMachine())
	err := s.f.wakeErr
	stalled := s.f.mutationStalled
	called := s.f.wakeCalled
	s.f.mu.Unlock()
	eventCASignal(called)
	if stalled {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	return &clusterpb.Wanted{Machine: req.GetMachine()}, nil
}

type eventCACluster struct {
	clusterctlpb.UnimplementedClusterServer
	f *eventCARig
}

func (s *eventCACluster) Events(req *clusterctlpb.EventsRequest, stream grpc.ServerStreamingServer[clusterctlpb.Event]) error {
	s.f.mu.Lock()
	call := len(s.f.requests) + 1
	s.f.requests = append(s.f.requests, proto.Clone(req).(*clusterctlpb.EventsRequest))
	events := s.f.events
	startErr := s.f.eventsStartErr
	started := s.f.streamStart
	done := s.f.streamDone
	headerGate := s.f.headerGate
	s.f.mu.Unlock()

	eventCASignal(started)
	defer eventCASignal(done)
	if startErr != nil {
		return startErr
	}
	if headerGate != nil {
		select {
		case <-headerGate:
		case <-stream.Context().Done():
			return stream.Context().Err()
		}
	}
	if err := stream.SendHeader(metadata.MD{}); err != nil {
		return err
	}
	if events != nil {
		return events(call, req, stream)
	}
	<-stream.Context().Done()
	return nil
}

func eventCASignal(ch chan struct{}) {
	if ch == nil {
		return
	}
	select {
	case ch <- struct{}{}:
	default:
	}
}

func newEventCAClient(t *testing.T, f *eventCARig, wait time.Duration) *grpcClient {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := grpc.NewServer()
	machinectlpb.RegisterMachineServer(srv, &eventCAMachines{f: f})
	clusterctlpb.RegisterClusterServer(srv, &eventCACluster{f: f})
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() {
		srv.Stop()
		_ = lis.Close()
	})

	dialed, err := Dial(Config{Endpoint: lis.Addr().String(), WaitTimeout: wait})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	return dialed.(*grpcClient)
}

func eventCAPlaced(id, name string, phase machinepb.Phase) *clusterpb.Placed {
	return &clusterpb.Placed{Id: id, Name: name, Phase: phase}
}

func eventCASameEvent(got, want *clusterctlpb.Event) bool {
	if got == nil || want == nil {
		return got == want
	}
	got = proto.Clone(got).(*clusterctlpb.Event)
	want = proto.Clone(want).(*clusterctlpb.Event)
	got.Time, want.Time = nil, nil
	return proto.Equal(got, want)
}

func eventCAPhase(id string, at uint64) *clusterctlpb.Event {
	return &clusterctlpb.Event{At: at, What: &clusterctlpb.Event_MachinePhase{
		MachinePhase: &clusterctlpb.MachinePhase{Machine: id},
	}}
}

func eventCACalledOff(id string, at uint64) *clusterctlpb.Event {
	return &clusterctlpb.Event{At: at, What: &clusterctlpb.Event_MachineCalledOff{
		MachineCalledOff: &clusterctlpb.MachineCalledOff{
			Machine: id,
			Doing:   clusterctlpb.MachineCalledOff_DOING_START,
			Why:     "worker drained",
		},
	}}
}

func eventCAWaitSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func eventCAReceive(t *testing.T, out <-chan eventResult) eventResult {
	t.Helper()
	select {
	case result, ok := <-out:
		if !ok {
			t.Fatal("event follower closed before delivering an event")
		}
		return result
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for an event")
		return eventResult{}
	}
}

func eventCAWaitClosed(t *testing.T, out <-chan eventResult) []eventResult {
	t.Helper()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	var rest []eventResult
	for {
		select {
		case result, ok := <-out:
			if !ok {
				return rest
			}
			rest = append(rest, result)
		case <-timer.C:
			t.Fatal("event follower did not close after cancellation")
		}
	}
}

func TestWaitMachinePhaseCalledOffConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name            string
		confirmation    *clusterpb.Placed
		confirmationErr error
		wantName        string
		wantPhase       string
		wantErr         string
	}{
		{
			name:         "target phase completes despite call-off",
			confirmation: eventCAPlaced("mch_1", "confirmed", machinepb.Phase_PHASE_RUNNING),
			wantName:     "confirmed",
			wantPhase:    "running",
		},
		{
			name:            "confirmation error returns last known and stops",
			confirmationErr: status.Error(codes.Internal, "confirmation get failed"),
			wantName:        "last-known",
			wantPhase:       "stopped",
			wantErr:         "confirmation get failed",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &eventCARig{streamStart: make(chan struct{}, 1), streamDone: make(chan struct{}, 1)}
			lastKnown := eventCAPlaced("mch_1", "last-known", machinepb.Phase_PHASE_STOPPED)
			f.get = func(_ context.Context, call int) (*clusterpb.Placed, error) {
				switch call {
				case 1:
					return lastKnown, nil
				case 2:
					return tc.confirmation, tc.confirmationErr
				default:
					return nil, status.Error(codes.Internal, "unexpected get after call-off")
				}
			}
			f.events = func(_ int, _ *clusterctlpb.EventsRequest, stream grpc.ServerStreamingServer[clusterctlpb.Event]) error {
				if err := stream.Send(eventCACalledOff("mch_1", 10)); err != nil {
					return err
				}
				<-stream.Context().Done()
				return nil
			}
			c := newEventCAClient(t, f, 500*time.Millisecond)
			m, err := c.WaitMachinePhase(context.Background(), "mch_1", "running")
			if tc.wantErr == "" && err != nil {
				t.Fatalf("WaitMachinePhase: %v, want target-phase success", err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("error = %v, want confirmation failure %q", err, tc.wantErr)
			}
			if m == nil || m.Name != tc.wantName || m.Phase != tc.wantPhase {
				t.Fatalf("machine = %+v, want %s/%s", m, tc.wantName, tc.wantPhase)
			}
			f.mu.Lock()
			gets := f.getCalls
			f.mu.Unlock()
			if gets != 2 {
				t.Fatalf("Get calls = %d, want initial and confirmation Gets only", gets)
			}
			eventCAWaitSignal(t, f.streamStart, "event follower start")
			eventCAWaitSignal(t, f.streamDone, "event follower cleanup")

			if tc.confirmationErr != nil {
				// A broken wait that ignores the confirmation error must not
				// continue issuing Gets after returning.
				time.Sleep(50 * time.Millisecond)
				f.mu.Lock()
				gets = f.getCalls
				f.mu.Unlock()
				if gets != 2 {
					t.Fatalf("Get calls after return = %d, want no further polling", gets)
				}
			}
		})
	}
}

func TestFollowMachineEventsInitialCursorAndReconnect(t *testing.T) {
	first := eventCAPhase("mch_1", 41)
	second := eventCACalledOff("mch_1", 41)
	third := eventCAPhase("mch_1", 42)
	missed := eventCACalledOff("mch_1", 41)
	missed.GetMachineCalledOff().Why = "same-position event not delivered before disconnect"
	f := &eventCARig{}
	f.events = func(call int, req *clusterctlpb.EventsRequest, stream grpc.ServerStreamingServer[clusterctlpb.Event]) error {
		switch call {
		case 1:
			if req.After != nil {
				return status.Error(codes.InvalidArgument, "initial subscription replayed history")
			}
			if err := stream.Send(first); err != nil {
				return err
			}
			if err := stream.Send(second); err != nil {
				return err
			}
			return status.Error(codes.Unavailable, "scripted disconnect")
		case 2:
			if req.After == nil || req.GetAfter() != 40 {
				return status.Error(codes.InvalidArgument, "reconnect did not overlap cursor 40")
			}
			for _, event := range []*clusterctlpb.Event{first, second, missed, third} {
				replayed := proto.Clone(event).(*clusterctlpb.Event)
				replayed.Time = timestamppb.Now()
				if err := stream.Send(replayed); err != nil {
					return err
				}
			}
			<-stream.Context().Done()
			return nil
		default:
			return status.Error(codes.Internal, "unexpected event stream")
		}
	}
	c := newEventCAClient(t, f, time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	follower, err := c.openMachineEvents(ctx, "mch_1")
	if err != nil {
		t.Fatalf("open event follower: %v", err)
	}
	out := follower.events
	defer follower.close()

	for i, want := range []*clusterctlpb.Event{first, second, missed, third} {
		got := eventCAReceive(t, out)
		if got.err != nil || !eventCASameEvent(got.event, want) {
			t.Fatalf("event %d = %+v, err = %v; want %+v exactly once", i+1, got.event, got.err, want)
		}
	}
	cancel()
	if rest := eventCAWaitClosed(t, out); len(rest) != 0 {
		t.Fatalf("events after reconnect replay = %+v, want no duplicates", rest)
	}

	f.mu.Lock()
	requests := append([]*clusterctlpb.EventsRequest(nil), f.requests...)
	f.mu.Unlock()
	if len(requests) != 2 {
		t.Fatalf("Events calls = %d, want initial subscribe and one reconnect", len(requests))
	}
	if requests[0].After != nil {
		t.Fatalf("initial After = %v, want nil (subscribe from now)", requests[0].GetAfter())
	}
	if requests[1].After == nil || requests[1].GetAfter() != 40 {
		t.Fatalf("reconnect After = %v, want overlap cursor 40", requests[1].GetAfter())
	}
	for i, req := range requests {
		if !req.GetFollow() || req.GetMachine() != "mch_1" {
			t.Errorf("request %d = %+v, want follow for mch_1", i+1, req)
		}
	}
}

func TestMachineMutationWaitsForEventStreamStart(t *testing.T) {
	for _, tc := range []struct {
		name       string
		called     chan struct{}
		wantCreate bool
		call       func(*grpcClient) (*Machine, error)
	}{
		{
			name:       "create",
			called:     make(chan struct{}, 1),
			wantCreate: true,
			call: func(c *grpcClient) (*Machine, error) {
				return c.CreateMachine(context.Background(), MachineSpec{Start: MachineStart{DiskID: "dsk_1"}}, true)
			},
		},
		{
			name:   "wake",
			called: make(chan struct{}, 1),
			call: func(c *grpcClient) (*Machine, error) {
				return c.WakeMachine(context.Background(), "mch_1")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			headerGate := make(chan struct{})
			f := &eventCARig{
				streamStart: make(chan struct{}, 1),
				headerGate:  headerGate,
			}
			if tc.wantCreate {
				f.createCalled = tc.called
			} else {
				f.wakeCalled = tc.called
			}
			f.get = func(context.Context, int) (*clusterpb.Placed, error) {
				id := "mch_1"
				if tc.wantCreate {
					id = "mch_created"
				}
				return eventCAPlaced(id, "ready", machinepb.Phase_PHASE_RUNNING), nil
			}
			f.events = func(_ int, _ *clusterctlpb.EventsRequest, stream grpc.ServerStreamingServer[clusterctlpb.Event]) error {
				if tc.wantCreate {
					if err := stream.Send(&clusterctlpb.Event{At: 1, What: &clusterctlpb.Event_Changed{
						Changed: &clusterctlpb.Changed{Of: clusterctlpb.Changed_OF_DISK, Id: "dsk_unrelated"},
					}}); err != nil {
						return err
					}
				}
				<-stream.Context().Done()
				return nil
			}
			c := newEventCAClient(t, f, time.Second)
			type result struct {
				m   *Machine
				err error
			}
			returned := make(chan result, 1)
			go func() {
				m, err := tc.call(c)
				returned <- result{m: m, err: err}
			}()

			eventCAWaitSignal(t, f.streamStart, "event stream handler")
			select {
			case <-tc.called:
				t.Fatal("mutation ran before the event stream was acknowledged")
			case <-time.After(50 * time.Millisecond):
			}
			close(headerGate)
			select {
			case got := <-returned:
				if got.err != nil || got.m == nil || got.m.Phase != "running" {
					t.Fatalf("call = %+v, %v; want running machine after stream start", got.m, got.err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("call did not finish after stream acknowledgement")
			}

			f.mu.Lock()
			requests := append([]*clusterctlpb.EventsRequest(nil), f.requests...)
			gets := f.getCalls
			f.mu.Unlock()
			wantGets := 1
			if !tc.wantCreate {
				wantGets = 2 // Wake's pre-mutation baseline and post-mutation confirmation.
			}
			if gets != wantGets {
				t.Fatalf("Get calls = %d, want %d; unrelated events must be ignored", gets, wantGets)
			}
			if len(requests) != 1 {
				t.Fatalf("Events calls = %d, want one pre-mutation stream", len(requests))
			}
			if tc.wantCreate && requests[0].Machine != nil {
				t.Fatalf("Create stream machine = %q, want unfiltered until Create returns an ID", requests[0].GetMachine())
			}
			if !tc.wantCreate && requests[0].GetMachine() != "mch_1" {
				t.Fatalf("Wake stream machine = %q, want mch_1", requests[0].GetMachine())
			}
		})
	}
}

func TestWakeMachineCallOffBeforeMutationAnswerIsNotLost(t *testing.T) {
	f := &eventCARig{wakeCalled: make(chan struct{}, 1)}
	f.get = func(context.Context, int) (*clusterpb.Placed, error) {
		return eventCAPlaced("mch_1", "last-known", machinepb.Phase_PHASE_HIBERNATED), nil
	}
	f.events = func(_ int, _ *clusterctlpb.EventsRequest, stream grpc.ServerStreamingServer[clusterctlpb.Event]) error {
		select {
		case <-f.wakeCalled:
		case <-time.After(2 * time.Second):
			return status.Error(codes.DeadlineExceeded, "Wake mutation did not run")
		case <-stream.Context().Done():
			return stream.Context().Err()
		}
		if err := stream.Send(eventCACalledOff("mch_1", 10)); err != nil {
			return err
		}
		<-stream.Context().Done()
		return nil
	}
	c := newEventCAClient(t, f, time.Second)
	m, err := c.WakeMachine(context.Background(), "mch_1")
	if err == nil || !strings.Contains(err.Error(), "worker drained") || !strings.Contains(err.Error(), "DOING_START") {
		t.Fatalf("error = %v, want immediate start call-off", err)
	}
	if m == nil || m.Name != "last-known" {
		t.Fatalf("machine = %+v, want last-known machine", m)
	}
}

func TestWakeMachineGetCalledOffMatchesOperation(t *testing.T) {
	record := func(doing clusterpb.Doing, why string) *clusterpb.LastCalledOff {
		return &clusterpb.LastCalledOff{Doing: doing, Why: why, At: timestamppb.New(time.Unix(123, 0))}
	}
	for _, tc := range []struct {
		name    string
		before  *clusterpb.LastCalledOff
		after   *clusterpb.LastCalledOff
		wantErr string
	}{
		{
			name:   "identical start record is stale",
			before: record(clusterpb.Doing_DOING_START, "worker drained"),
			after:  record(clusterpb.Doing_DOING_START, "worker drained"),
		},
		{
			name:    "changed reason with same timestamp fails",
			before:  record(clusterpb.Doing_DOING_START, "worker drained"),
			after:   record(clusterpb.Doing_DOING_START, "replacement worker drained"),
			wantErr: "replacement worker drained",
		},
		{
			name:   "different doing remains ignored",
			before: record(clusterpb.Doing_DOING_HIBERNATION, "hibernation drained"),
			after:  record(clusterpb.Doing_DOING_HIBERNATION, "hibernation drained"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &eventCARig{}
			f.get = func(_ context.Context, call int) (*clusterpb.Placed, error) {
				f.mu.Lock()
				wakes := len(f.wakeIDs)
				f.mu.Unlock()
				switch call {
				case 1:
					if wakes != 0 {
						return nil, status.Error(codes.Internal, "Wake ran before its baseline Get")
					}
					return &clusterpb.Placed{Id: "mch_1", Name: "baseline", Phase: machinepb.Phase_PHASE_HIBERNATED, CalledOff: tc.before}, nil
				case 2:
					if wakes != 1 {
						return nil, status.Error(codes.Internal, "confirmation Get did not follow Wake")
					}
					return &clusterpb.Placed{Id: "mch_1", Name: "last-known", Phase: machinepb.Phase_PHASE_HIBERNATED, CalledOff: tc.after}, nil
				case 3:
					return eventCAPlaced("mch_1", "running", machinepb.Phase_PHASE_RUNNING), nil
				default:
					return nil, status.Error(codes.Internal, "unexpected Get")
				}
			}
			f.events = func(_ int, _ *clusterctlpb.EventsRequest, stream grpc.ServerStreamingServer[clusterctlpb.Event]) error {
				if err := stream.Send(eventCAPhase("mch_1", 10)); err != nil {
					return err
				}
				<-stream.Context().Done()
				return nil
			}
			c := newEventCAClient(t, f, time.Second)
			m, err := c.WakeMachine(context.Background(), "mch_1")
			f.mu.Lock()
			gets := f.getCalls
			wakes := append([]string(nil), f.wakeIDs...)
			f.mu.Unlock()
			if len(wakes) != 1 || wakes[0] != "mch_1" {
				t.Fatalf("Wake calls = %v, want one for mch_1", wakes)
			}
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || !strings.Contains(err.Error(), "DOING_START") {
					t.Fatalf("error = %v, want changed start call-off with reason", err)
				}
				if m == nil || m.Name != "last-known" {
					t.Fatalf("machine = %+v, want last-known machine", m)
				}
				if gets != 2 {
					t.Fatalf("Get calls = %d, want baseline and changed confirmation only", gets)
				}
				return
			}
			if err != nil || m == nil || m.Phase != "running" {
				t.Fatalf("call = %+v, %v; stale or unrelated call-off must not end Wake", m, err)
			}
			if gets != 3 {
				t.Fatalf("Get calls = %d, want baseline, stale confirmation, and running confirmation", gets)
			}
		})
	}
}

func TestResumeWakeMachinePaths(t *testing.T) {
	for _, tc := range []struct {
		name         string
		initialPhase machinepb.Phase
		call         func(*grpcClient) (*Machine, error)
	}{
		{
			name:         "resume",
			initialPhase: machinepb.Phase_PHASE_PAUSED,
			call: func(c *grpcClient) (*Machine, error) {
				return c.ResumeMachine(context.Background(), "mch_1")
			},
		},
		{
			name:         "wake",
			initialPhase: machinepb.Phase_PHASE_HIBERNATED,
			call: func(c *grpcClient) (*Machine, error) {
				return c.WakeMachine(context.Background(), "mch_1")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Run("waits for running", func(t *testing.T) {
				f := &eventCARig{streamStart: make(chan struct{}, 1), streamDone: make(chan struct{}, 1)}
				f.get = func(_ context.Context, call int) (*clusterpb.Placed, error) {
					if call == 1 {
						return eventCAPlaced("mch_1", "before", tc.initialPhase), nil
					}
					if call == 2 {
						return eventCAPlaced("mch_1", "after", machinepb.Phase_PHASE_RUNNING), nil
					}
					return nil, status.Error(codes.Internal, "unexpected poll")
				}
				f.events = func(_ int, _ *clusterctlpb.EventsRequest, stream grpc.ServerStreamingServer[clusterctlpb.Event]) error {
					if err := stream.Send(eventCAPhase("mch_1", 20)); err != nil {
						return err
					}
					<-stream.Context().Done()
					return nil
				}
				c := newEventCAClient(t, f, time.Second)
				m, err := tc.call(c)
				if err != nil || m == nil || m.Phase != "running" {
					t.Fatalf("call = %+v, %v; want running machine", m, err)
				}
				f.mu.Lock()
				gets := f.getCalls
				ids := f.resumeIDs
				if tc.name == "wake" {
					ids = f.wakeIDs
				}
				f.mu.Unlock()
				if gets != 2 || len(ids) != 1 || ids[0] != "mch_1" {
					t.Fatalf("Get calls = %d, action IDs = %v; want one action and two Gets", gets, ids)
				}
				eventCAWaitSignal(t, f.streamDone, "event follower cleanup")
			})

			t.Run("RPC error skips wait", func(t *testing.T) {
				f := &eventCARig{}
				if tc.name == "resume" {
					f.resumeErr = status.Error(codes.Internal, "resume RPC failed")
				} else {
					f.wakeErr = status.Error(codes.Internal, "wake RPC failed")
				}
				c := newEventCAClient(t, f, 100*time.Millisecond)
				m, err := tc.call(c)
				if m != nil || err == nil || !strings.Contains(err.Error(), tc.name+" machine") {
					t.Fatalf("call = %+v, %v; want nil machine and %s RPC error", m, err, tc.name)
				}
				f.mu.Lock()
				gets, requests := f.getCalls, len(f.requests)
				f.mu.Unlock()
				// Wake reads its call-off baseline before the RPC; resume goes
				// straight to the mutation. Neither waits after the RPC error.
				wantGets := 0
				if tc.name == "wake" {
					wantGets = 1
				}
				if gets != wantGets || requests != 1 {
					t.Fatalf("Get calls = %d, Events calls = %d; want %d Gets, one acknowledged stream, then no wait after RPC error", gets, requests, wantGets)
				}
			})

			t.Run("initial read error follows mutation", func(t *testing.T) {
				f := &eventCARig{}
				f.get = func(ctx context.Context, call int) (*clusterpb.Placed, error) {
					return nil, status.Error(codes.Internal, "initial read failed")
				}
				c := newEventCAClient(t, f, 100*time.Millisecond)
				m, err := tc.call(c)
				if m != nil || err == nil || !strings.Contains(err.Error(), "initial read failed") {
					t.Fatalf("call = %+v, %v; want nil machine and initial read error", m, err)
				}
				f.mu.Lock()
				gets, requests := f.getCalls, len(f.requests)
				ids := f.resumeIDs
				if tc.name == "wake" {
					ids = f.wakeIDs
				}
				f.mu.Unlock()
				if tc.name == "wake" {
					// The failed baseline read precedes Wake, so the mutation
					// must not be sent at all.
					if gets != 1 || requests != 1 || len(ids) != 0 {
						t.Fatalf("Get calls = %d, Events calls = %d, action IDs = %v; want stream and one failed baseline Get, no Wake", gets, requests, ids)
					}
					return
				}
				// Resume has no baseline; the initial read inside the wait
				// follows the mutation.
				if gets != 1 || requests != 1 || len(ids) != 1 {
					t.Fatalf("Get calls = %d, Events calls = %d, action IDs = %v; want stream, one action, one failed Get", gets, requests, ids)
				}
			})
		})
	}
}

func TestWaitMachinePhaseCancellationClosesFollower(t *testing.T) {
	f := &eventCARig{streamStart: make(chan struct{}, 1), streamDone: make(chan struct{}, 1)}
	reading := make(chan struct{}, 1)
	f.get = func(ctx context.Context, call int) (*clusterpb.Placed, error) {
		if call == 1 {
			return eventCAPlaced("mch_1", "last-known", machinepb.Phase_PHASE_STOPPED), nil
		}
		eventCASignal(reading)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	f.events = func(_ int, _ *clusterctlpb.EventsRequest, stream grpc.ServerStreamingServer[clusterctlpb.Event]) error {
		if err := stream.Send(eventCAPhase("mch_1", 10)); err != nil {
			return err
		}
		<-stream.Context().Done()
		return nil
	}
	c := newEventCAClient(t, f, 5*time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	type result struct {
		m   *Machine
		err error
	}
	returned := make(chan result, 1)
	go func() {
		m, err := c.WaitMachinePhase(ctx, "mch_1", "running")
		returned <- result{m: m, err: err}
	}()
	eventCAWaitSignal(t, f.streamStart, "event follower start")
	eventCAWaitSignal(t, reading, "confirmation Get")
	cancel()

	select {
	case got := <-returned:
		if !errors.Is(got.err, context.Canceled) && status.Code(got.err) != codes.Canceled {
			t.Fatalf("error = %v, want context cancellation", got.err)
		}
		if got.m == nil || got.m.Name != "last-known" || got.m.Phase != "stopped" {
			t.Fatalf("machine = %+v, want last-known machine on cancellation", got.m)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("wait did not return after context cancellation")
	}
	eventCAWaitSignal(t, f.streamDone, "event follower cleanup")
	f.mu.Lock()
	gets := f.getCalls
	f.mu.Unlock()
	if gets != 2 {
		t.Fatalf("Get calls = %d, want the initial and cancelled confirmation reads", gets)
	}
}

// eventCATestCA is an ephemeral loopback CA; no external cluster or credentials
// are involved.
type eventCATestCA struct {
	pem  []byte
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newEventCATestCA(t *testing.T, serial int64) *eventCATestCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate CA key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(serial),
		Subject:               pkix.Name{CommonName: "event CA regression"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create CA certificate: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse CA certificate: %v", err)
	}
	return &eventCATestCA{
		pem:  pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		cert: cert,
		key:  key,
	}
}

func (ca *eventCATestCA) serverCertificate(t *testing.T, serial int64) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate server key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(serial),
		Subject:      pkix.Name{CommonName: "loopback"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatalf("create server certificate: %v", err)
	}
	return tls.Certificate{Certificate: [][]byte{der, ca.cert.Raw}, PrivateKey: key}
}

type eventCATLSMachines struct {
	machinectlpb.UnimplementedMachineServer
}

func (eventCATLSMachines) Get(context.Context, *machinectlpb.GetRequest) (*clusterpb.Placed, error) {
	return eventCAPlaced("mch_tls", "loopback", machinepb.Phase_PHASE_RUNNING), nil
}

type eventCATLSServer struct {
	endpoint string
	mu       sync.Mutex
	cert     tls.Certificate
}

func newEventCATLSServer(t *testing.T, cert tls.Certificate) *eventCATLSServer {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen TLS: %v", err)
	}
	s := &eventCATLSServer{endpoint: "https://" + lis.Addr().String(), cert: cert}
	tlsConfig := &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			s.mu.Lock()
			cert := s.cert
			s.mu.Unlock()
			return &cert, nil
		},
	}
	srv := grpc.NewServer(grpc.Creds(credentials.NewTLS(tlsConfig)))
	machinectlpb.RegisterMachineServer(srv, eventCATLSMachines{})
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() {
		srv.Stop()
		_ = lis.Close()
	})
	return s
}

func (s *eventCATLSServer) setCertificate(cert tls.Certificate) {
	s.mu.Lock()
	s.cert = cert
	s.mu.Unlock()
}

func eventCAGetMachine(t *testing.T, c Client) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	m, err := c.GetMachine(ctx, "mch_tls")
	if err != nil {
		t.Fatalf("GetMachine over loopback TLS: %v", err)
	}
	if m == nil || m.ID != "mch_tls" {
		t.Fatalf("GetMachine = %+v, want loopback machine", m)
	}
}

func eventCACleanupCache(t *testing.T, cfg Config, pems ...[]byte) {
	t.Helper()
	t.Cleanup(func() {
		cacheMu.Lock()
		defer cacheMu.Unlock()
		for _, caPEM := range pems {
			delete(cache, cacheKey(cfg, caPEM))
		}
	})
}

func TestDialCachedUsesSameCAReadForIdentityAndDial(t *testing.T) {
	firstCA := newEventCATestCA(t, 1001)
	secondCA := newEventCATestCA(t, 1002)
	server := newEventCATLSServer(t, firstCA.serverCertificate(t, 2001))
	path := filepath.Join(t.TempDir(), "ca.pem")
	cfg := Config{Endpoint: server.endpoint, CACertFile: path, WaitTimeout: time.Second}
	eventCACleanupCache(t, cfg, firstCA.pem, secondCA.pem)

	// A second read would return different bytes. The server trusts only the
	// first CA, so using different bytes for cache identity and dialing cannot
	// pass this RPC. Counting reads also makes the single-read contract direct.
	reads := 0
	dialed, err := dialCached(cfg, func(gotPath string) ([]byte, error) {
		reads++
		if gotPath != path {
			t.Fatalf("read path = %q, want %q", gotPath, path)
		}
		if reads == 1 {
			return firstCA.pem, nil
		}
		return secondCA.pem, nil
	})
	if err != nil {
		t.Fatalf("DialCached: %v", err)
	}
	if reads != 1 {
		t.Fatalf("CA reads = %d, want exactly one", reads)
	}
	firstKey, secondKey := cacheKey(cfg, firstCA.pem), cacheKey(cfg, secondCA.pem)
	cacheMu.Lock()
	_, firstCached := cache[firstKey]
	_, secondCached := cache[secondKey]
	cacheMu.Unlock()
	if !firstCached || secondCached {
		t.Fatalf("cache identity used different CA content: first cached = %v, second cached = %v", firstCached, secondCached)
	}
	eventCAGetMachine(t, dialed)
}

func TestDialCachedSamePathContentChangeDialsNewRoots(t *testing.T) {
	firstCA := newEventCATestCA(t, 1003)
	secondCA := newEventCATestCA(t, 1004)
	server := newEventCATLSServer(t, firstCA.serverCertificate(t, 2002))
	path := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(path, firstCA.pem, 0o600); err != nil {
		t.Fatalf("write first CA: %v", err)
	}
	cfg := Config{Endpoint: server.endpoint, CACertFile: path, WaitTimeout: time.Second}
	eventCACleanupCache(t, cfg, firstCA.pem, secondCA.pem)

	first, err := DialCached(cfg)
	if err != nil {
		t.Fatalf("first DialCached: %v", err)
	}
	eventCAGetMachine(t, first)

	server.setCertificate(secondCA.serverCertificate(t, 2003))
	if err := os.WriteFile(path, secondCA.pem, 0o600); err != nil {
		t.Fatalf("write rotated CA: %v", err)
	}
	second, err := DialCached(cfg)
	if err != nil {
		t.Fatalf("rotated DialCached: %v", err)
	}
	if second == first {
		t.Fatal("same-path CA content change reused the old client")
	}
	// This RPC succeeds only if the new cache entry was dialed with the new
	// PEM, rather than merely giving the new content a new cache key.
	eventCAGetMachine(t, second)
}
