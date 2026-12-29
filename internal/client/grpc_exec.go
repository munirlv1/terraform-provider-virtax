package client

import (
	"context"
	"fmt"
	"time"

	insidepb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/insidepb"
)

// execStdinChunk is the largest piece of stdin one Typed message carries.
// The cluster forwards it inside one gRPC frame; 64 KiB stays far below
// every sensible frame limit.
const execStdinChunk = 64 * 1024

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
	start := &insidepb.ExecRequest{Request: &insidepb.ExecRequest_Start{
		Start: &insidepb.ExecStart{
			Machine: machineID,
			Exec:    &insidepb.Exec{Command: command},
		},
	}}
	if err := stream.Send(start); err != nil {
		return ExecResult{ExitCode: -1}, wrap("exec machine", err)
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
			return ExecResult{ExitCode: -1}, wrap("exec machine", err)
		}
	}
	// End says "stdin is finished" while output may still flow; CloseSend
	// afterwards is the transport's own half-close.
	if err := stream.Send(&insidepb.ExecRequest{Request: &insidepb.ExecRequest_Typed{
		Typed: &insidepb.Typed{Typed: &insidepb.Typed_End{End: true}},
	}}); err != nil {
		return ExecResult{ExitCode: -1}, wrap("exec machine", err)
	}
	if err := stream.CloseSend(); err != nil {
		return ExecResult{ExitCode: -1}, wrap("exec machine", err)
	}
	out := ExecResult{ExitCode: -1}
	for {
		w, err := stream.Recv()
		if err != nil {
			// An ended stream without an Exited message: the command's fate
			// is unknown (killed with the machine, or the stream broke).
			if out.ExitCode == -1 && ctx.Err() == nil && runCtx.Err() == nil {
				return out, wrap("exec machine", fmt.Errorf("stream ended before the command exited"))
			}
			return out, wrap("exec machine", err)
		}
		switch which := w.GetWritten().(type) {
		case *insidepb.Written_Output:
			out.Stdout = append(out.Stdout, which.Output...)
		case *insidepb.Written_Errors:
			out.Stderr = append(out.Stderr, which.Errors...)
		case *insidepb.Written_Exited:
			if code := which.Exited.GetCode(); which.Exited.GetSignal() == "" {
				out.ExitCode = int(code)
			} else {
				out.Signal = which.Exited.GetSignal()
			}
			return out, nil
		default:
			// Taken/Joined/Missed belong to kept-command joins, which Exec
			// never produces; ignore anything unknown this build does not
			// name rather than acting on a guess.
		}
	}
}
