package client

import (
	"context"
	"fmt"
	"io"
	"time"

	insidepb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/insidepb"
)

// execStdinChunk is the largest piece of stdin one Typed message carries.
// The cluster forwards it inside one gRPC frame; 64 KiB stays far below
// every sensible frame limit.
const execStdinChunk = 64 * 1024

// execOutputLimit caps how much of one command's stdout or stderr this
// client keeps: past it, the most recent bytes stay and earlier ones are
// dropped. Every caller reads at most a 4 MiB tail (the proven-change
// artifact extraction), so 4 MiB per stream keeps them correct while a
// chatty command can no longer grow the provider's memory without bound.
const execOutputLimit = 4 << 20

// appendExec appends more onto one output stream, keeping at most the last
// execOutputLimit bytes, so Tail still quotes the command's last words.
func appendExec(b, more []byte) []byte {
	b = append(b, more...)
	if len(b) > execOutputLimit {
		copy(b, b[len(b)-execOutputLimit:])
		return b[:execOutputLimit:execOutputLimit]
	}
	return b
}

// ExecResult is what one command run inside a machine produced: its output,
// its error output, and how it ended. ExitCode is -1 while the command has
// not exited (it was signalled, or the run failed before an exit was read).
type ExecResult struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int    // -1 when not exited
	Signal   string // "" unless the command died to a signal
}

// Ok reports whether the command ran to a zero exit.
func (r ExecResult) Ok() bool { return r.ExitCode == 0 }

// Tail returns the last n bytes of s as a string, for quoting a command's
// output in an error without dumping a whole transcript.
func (r ExecResult) Tail(which string, n int) string {
	var b []byte
	switch which {
	case "stderr":
		b = r.Stderr
	default:
		b = r.Stdout
	}
	if len(b) > n {
		return string(b[len(b)-n:])
	}
	return string(b)
}

// ExecMachine runs one command inside a machine through the cluster's
// inside Exec stream: the same path vx machine exec takes. stdin (possibly
// nil) is written to the command's standard input byte-exactly and closed
// with an end marker; the call returns once the command exits or the
// context lapses. Nothing here interprets the output.
//
// Output is read while stdin is still being sent: a command that fills its
// output pipe before reading all of its stdin would otherwise deadlock
// against the client that is still sending. A send failure is reported with
// the stream's own status when one arrives (what the cluster said happened,
// such as a stopped machine), not with the bare EOF Send returns.
//
// The deadline sits on the context, not the machine: a command that runs
// past it has its stream torn down, and what the machine made of that is
// the caller's to find out.
func (c *grpcClient) ExecMachine(ctx context.Context, machineID string, command []string, stdin []byte, timeout time.Duration) (ExecResult, error) {
	if len(command) == 0 {
		return ExecResult{ExitCode: -1}, fmt.Errorf("exec machine %s: empty command", machineID)
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stream, err := c.insides.Exec(runCtx)
	if err != nil {
		return ExecResult{ExitCode: -1}, wrap("exec machine", err)
	}
	out := ExecResult{ExitCode: -1}
	// One goroutine reads output for the whole run; its verdict (including
	// an exit already received) travels on a buffered channel, so it cannot
	// leak even when the send side gives up first.
	recvErr := make(chan error, 1)
	go func() { recvErr <- receiveExec(stream, ctx, runCtx, &out) }()

	sendErr := sendExecStdin(stream, machineID, command, stdin)
	if err := stream.CloseSend(); err != nil && sendErr == nil {
		sendErr = err
	}
	if sendErr != nil {
		// The Recv side holds the stream's real verdict for a failed send:
		// a status such as "the machine is stopped" arrives there, while
		// Send itself only saw EOF. Wait for it; the run's context bounds
		// the wait, and cancel() on the way out ends the goroutine.
		if err := <-recvErr; err != nil {
			return out, err
		}
		return out, wrap("exec machine", sendErr)
	}
	if err := <-recvErr; err != nil {
		return out, err
	}
	return out, nil
}

// sendExecStdin writes the command's stdin in chunks, then the end marker.
func sendExecStdin(stream insidepb.Inside_ExecClient, machineID string, command []string, stdin []byte) error {
	start := &insidepb.ExecRequest{Request: &insidepb.ExecRequest_Start{
		Start: &insidepb.ExecStart{
			Machine: machineID,
			Exec:    &insidepb.Exec{Command: command},
		},
	}}
	if err := stream.Send(start); err != nil {
		return err
	}
	for off := 0; off < len(stdin); {
		end := off + execStdinChunk
		if end > len(stdin) {
			end = len(stdin)
		}
		chunk := stdin[off:end]
		off = end
		if err := stream.Send(&insidepb.ExecRequest{Request: &insidepb.ExecRequest_Typed{
			Typed: &insidepb.Typed{Typed: &insidepb.Typed_Bytes{Bytes: chunk}},
		}}); err != nil {
			return err
		}
	}
	// End says "stdin is finished" while output may still flow; CloseSend
	// afterwards is the transport's own half-close.
	if err := stream.Send(&insidepb.ExecRequest{Request: &insidepb.ExecRequest_Typed{
		Typed: &insidepb.Typed{Typed: &insidepb.Typed_End{End: true}},
	}}); err != nil {
		return err
	}
	return nil
}

// receiveExec reads one exec's output into out until the command exits or
// the stream ends. It runs beside the stdin sends.
func receiveExec(stream insidepb.Inside_ExecClient, parent, runCtx context.Context, out *ExecResult) error {
	for {
		w, err := stream.Recv()
		if err != nil {
			// An ended stream without an Exited message: the command's fate
			// is unknown (killed with the machine, or the stream broke). The
			// stream's own error (a status such as "the machine is stopped")
			// stays in the message: a bare EOF adds nothing, a status is
			// the cluster's verdict.
			if out.ExitCode == -1 && parent.Err() == nil && runCtx.Err() == nil {
				if err == io.EOF {
					return wrap("exec machine", fmt.Errorf("stream ended before the command exited"))
				}
				return wrap("exec machine", fmt.Errorf("stream ended before the command exited: %w", err))
			}
			return wrap("exec machine", err)
		}
		switch which := w.GetWritten().(type) {
		case *insidepb.Written_Output:
			out.Stdout = appendExec(out.Stdout, which.Output)
		case *insidepb.Written_Errors:
			out.Stderr = appendExec(out.Stderr, which.Errors)
		case *insidepb.Written_Exited:
			// The Exited oneof decides the fate: a code is an exit, a
			// signal is a death by signal. An Exited with neither set (an
			// empty message, or a variant this build does not name) is not
			// an exit 0 — the command's fate is unknown, and Ok() must not
			// read it as success.
			switch which := which.Exited.GetExited().(type) {
			case *insidepb.Exited_Code:
				out.ExitCode = int(which.Code)
			case *insidepb.Exited_Signal:
				out.Signal = which.Signal
			default:
				// Leave ExitCode at -1: not exited as far as this client
				// can tell. The stream ends here either way.
			}
			return nil
		default:
			// Taken/Joined/Missed belong to kept-command joins, which Exec
			// never produces; ignore anything unknown this build does not
			// name rather than acting on a guess.
		}
	}
}
