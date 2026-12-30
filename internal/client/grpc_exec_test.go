package client

import (
	"context"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	insidepb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/insidepb"
)

// execEchoServer is a loopback Inside service. Exec echoes what it was sent
// back as output in stream-sized chunks once the stdin end marker arrives,
// then exits 0. refuse makes Exec return the error without reading or
// answering anything, the way a server tears down a stream for a machine
// that has stopped.
type execEchoServer struct {
	insidepb.UnimplementedInsideServer

	mu     sync.Mutex
	refuse error
}

func (s *execEchoServer) Exec(stream insidepb.Inside_ExecServer) error {
	s.mu.Lock()
	refuse := s.refuse
	s.mu.Unlock()
	if refuse != nil {
		return refuse
	}
	var buf []byte
	for {
		req, err := stream.Recv()
		if err != nil {
			return nil
		}
		switch which := req.GetRequest().(type) {
		case *insidepb.ExecRequest_Typed:
			if b := which.Typed.GetBytes(); b != nil {
				buf = append(buf, b...)
			}
			if which.Typed.GetEnd() {
				for off := 0; off < len(buf); {
					end := off + execStdinChunk
					if end > len(buf) {
						end = len(buf)
					}
					if err := stream.Send(&insidepb.Written{Written: &insidepb.Written_Output{Output: buf[off:end]}}); err != nil {
						return err
					}
					off = end
				}
				return stream.Send(&insidepb.Written{Written: &insidepb.Written_Exited{Exited: &insidepb.Exited{
					Exited: &insidepb.Exited_Code{Code: 0},
				}}})
			}
		}
	}
}

// execNeverServer accepts the stream and answers nothing, so a client whose
// deadline lapses while waiting for output must error out.
type execNeverServer struct {
	insidepb.UnimplementedInsideServer
}

func (s *execNeverServer) Exec(stream insidepb.Inside_ExecServer) error {
	for {
		if _, err := stream.Recv(); err != nil {
			return nil
		}
		// Ignore everything; never send.
	}
}

// newExecClient dials a loopback server running the fake and returns the
// client.
func newExecClient(t *testing.T, fake insidepb.InsideServer) *grpcClient {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := grpc.NewServer()
	insidepb.RegisterInsideServer(srv, fake)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	dialed, err := Dial(Config{Endpoint: lis.Addr().String(), WaitTimeout: time.Second})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	return dialed.(*grpcClient)
}

func bigStdin(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte('a' + i%26)
	}
	return b
}

// Exec reads output while stdin is still being sent: an echo server that
// only answers after the end marker still completes, and a multi-chunk
// stdin does not deadlock against a server that never reads until End.
func TestExecMachineEchoesStdin(t *testing.T) {
	c := newExecClient(t, &execEchoServer{})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	stdin := bigStdin(execStdinChunk*2 + 11) // several chunks plus a remainder
	res, err := c.ExecMachine(ctx, "mch_1", []string{"cat"}, stdin, time.Second*20)
	if err != nil {
		t.Fatalf("ExecMachine: %v", err)
	}
	if string(res.Stdout) != string(stdin) {
		t.Fatalf("stdout = %d bytes, want the %d echoed back", len(res.Stdout), len(stdin))
	}
	if res.ExitCode != 0 || !res.Ok() {
		t.Fatalf("exit = %d signal %q, want a clean 0", res.ExitCode, res.Signal)
	}
}

// execExitedServer answers every exec with the given Exited message, after
// echoing nothing.
type execExitedServer struct {
	insidepb.UnimplementedInsideServer
	exited *insidepb.Exited
}

func (s *execExitedServer) Exec(stream insidepb.Inside_ExecServer) error {
	for {
		if _, err := stream.Recv(); err != nil {
			return nil
		}
		// The server cannot see the end marker's arrival from Recv alone;
		// answering after the first request is enough for these tests.
		return stream.Send(&insidepb.Written{Written: &insidepb.Written_Exited{Exited: s.exited}})
	}
}

// An Exited carrying only a signal is a death by signal: the exit code
// stays -1 (not exited) and Ok() is false — a signalled command must never
// read as success.
func TestExecMachineSignalledExitIsNotOk(t *testing.T) {
	c := newExecClient(t, &execExitedServer{exited: &insidepb.Exited{
		Exited: &insidepb.Exited_Signal{Signal: "SIGKILL"},
	}})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res, err := c.ExecMachine(ctx, "mch_1", []string{"true"}, nil, time.Second*20)
	if err != nil {
		t.Fatalf("ExecMachine: %v", err)
	}
	if res.ExitCode != -1 {
		t.Errorf("exit code = %d, want -1 for a signalled command", res.ExitCode)
	}
	if res.Signal != "SIGKILL" {
		t.Errorf("signal = %q, want SIGKILL", res.Signal)
	}
	if res.Ok() {
		t.Error("a signalled command reads as Ok")
	}
}

// An Exited with neither code nor signal set — an empty message, or a
// variant this build does not name — is not an exit 0: the command's fate
// stays unknown and Ok() is false.
func TestExecMachineEmptyExitedIsNotOk(t *testing.T) {
	c := newExecClient(t, &execExitedServer{exited: &insidepb.Exited{}})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res, err := c.ExecMachine(ctx, "mch_1", []string{"true"}, nil, time.Second*20)
	if err != nil {
		t.Fatalf("ExecMachine: %v", err)
	}
	if res.ExitCode != -1 {
		t.Errorf("exit code = %d, want -1 for an Exited with no code", res.ExitCode)
	}
	if res.Signal != "" {
		t.Errorf("signal = %q, want none", res.Signal)
	}
	if res.Ok() {
		t.Error("an unknown-fate Exited reads as Ok (exit 0)")
	}
}

// Output past the bound is dropped from the front, and the tail survives.
func TestExecMachineBoundedOutput(t *testing.T) {
	c := newExecClient(t, &execEchoServer{})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	stdin := bigStdin(execOutputLimit + 1)
	res, err := c.ExecMachine(ctx, "mch_1", []string{"cat"}, stdin, time.Second*20)
	if err != nil {
		t.Fatalf("ExecMachine: %v", err)
	}
	if len(res.Stdout) != execOutputLimit {
		t.Fatalf("stdout len = %d, want capped at %d", len(res.Stdout), execOutputLimit)
	}
	if string(res.Stdout) != string(stdin[1:]) {
		t.Fatalf("kept the wrong end: tail %q", res.Tail("stdout", 20))
	}
}

// A send failure surfaces the stream's own status, not the bare EOF Send
// saw: the cluster's verdict (here, the machine is stopped) is what the
// caller reads.
func TestExecMachineSendFailureCarriesRecvStatus(t *testing.T) {
	fake := &execEchoServer{}
	fake.mu.Lock()
	fake.refuse = status.Error(codes.FailedPrecondition, "the machine is stopped")
	fake.mu.Unlock()
	c := newExecClient(t, fake)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	// Stdin large enough to need several Sends: the server never reads, so
	// flow control stalls the sender and the torn-down stream fails it.
	_, err := c.ExecMachine(ctx, "mch_gone", []string{"cat"}, bigStdin(2<<20), time.Second*20)
	if err == nil {
		t.Fatal("ExecMachine on a failing stream = nil, want an error")
	}
	if !strings.Contains(err.Error(), "the machine is stopped") {
		t.Fatalf("error = %v, want the stream's own status", err)
	}
}

// An empty stdin still sends the end marker, and the server's answer is read.
func TestExecMachineEmptyStdin(t *testing.T) {
	c := newExecClient(t, &execEchoServer{})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res, err := c.ExecMachine(ctx, "mch_1", []string{"true"}, nil, time.Second*20)
	if err != nil {
		t.Fatalf("ExecMachine: %v", err)
	}
	if !res.Ok() || len(res.Stdout) != 0 {
		t.Fatalf("result = %+v, want exit 0 with no output", res)
	}
}

// A context that lapses mid-run ends the call with an error instead of
// hanging on a server that answers nothing.
func TestExecMachineContextDeadline(t *testing.T) {
	c := newExecClient(t, &execNeverServer{})
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := c.ExecMachine(ctx, "mch_1", []string{"sleep"}, nil, 5*time.Second); err == nil {
		t.Fatal("ExecMachine past its deadline = nil, want an error")
	}
}
