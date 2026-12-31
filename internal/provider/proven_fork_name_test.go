package provider

import (
	"context"
	"sort"
	"strings"
	"testing"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

// machineNameRecorder records only the machine creates' Described: disks
// mirror the fork's described and would double-count every name.
type machineNameRecorder struct {
	client.Client
	names []string
}

func (c *machineNameRecorder) CreateMachine(ctx context.Context, spec client.MachineSpec, wait bool) (*client.Machine, error) {
	if spec.Described.Name != nil {
		c.names = append(c.names, *spec.Described.Name)
	}
	return c.Client.CreateMachine(ctx, spec, wait)
}

// The fork-naming tests cover the names the create path gives its helper
// machines: every helper on the cluster must be distinguishable by name, so
// a failed apply's label hunt (and a human's `vx machine list`) sees one
// machine per role — never two "-pc-a".

// A create names its helper machines distinctly: fork A "-pc-a" (the agent's
// workshop) and fork B "-pc-b" (the clean proof fork). Before the fix, both
// forks carried fork A's name, so a failed apply's cleanup instructions and
// every human reading the machine list saw one name for two machines.
func TestProvenCreateForkNamesAreDistinct(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	// A script whose change fails on the clean fork: the create fails after
	// fork B was cut and named.
	f.handler = func(e *fakeExec) fakeExecAnswer {
		cmd := strings.Join(e.Command, " ")
		if strings.Contains(cmd, "change-artifacts") {
			return fakeExecAnswer{stdout: artifactDump("exit 7\n", "")}
		}
		if strings.Contains(cmd, "if [ ! -f "+provenScriptPath+" ]") {
			return fakeExecAnswer{code: 7, stdout: []byte("PROVEN:FAIL exit 7\n")}
		}
		return fakeExecAnswer{}
	}
	rec := &machineNameRecorder{Client: c}

	_, diags := runProvenCreateClient(t, rec, provenPlan(machineID))
	if !diags.hasError() || !diags.errorNames("Proof run failed") {
		t.Fatalf("create diags = %v, want a Proof run failed error", diags.diags)
	}
	names := append([]string{}, rec.names...)
	sort.Strings(names)
	joined := strings.Join(names, " ")
	if !strings.Contains(joined, "-pc-a") {
		t.Errorf("no -pc-a fork among %v", names)
	}
	if !strings.Contains(joined, "-pc-b") {
		t.Errorf("no -pc-b fork among %v — fork B must carry its own name, not fork A's", names)
	}
	counts := map[string]int{}
	for _, n := range names {
		if strings.Contains(n, "-pc-") {
			counts[n]++
		}
	}
	for n, count := range counts {
		if count > 1 {
			t.Errorf("helper machine name %q was created %d times; every helper name must be distinct", n, count)
		}
	}
}

// A failed proof names the check's verdict — the runner prints it last — not
// whatever banner line came first in the captured output.
func TestProvenCheckOutputTailTakesTheLastLine(t *testing.T) {
	res := client.ExecResult{ExitCode: 1, Stdout: []byte(
		"PROVEN:RUN starting\nstep 1 ok\nCHECK-FAIL: marker says 'stale', want 'fresh'\n")}
	tail := checkOutputTail(res, "", "")
	if !strings.Contains(tail, "CHECK-FAIL") {
		t.Errorf("checkOutputTail = %q, want the check's last line", tail)
	}
	if strings.Contains(tail, "PROVEN:RUN") {
		t.Errorf("checkOutputTail = %q, want the last line only, not the first banner", tail)
	}
	// A credential in the check's output is redacted, not carried into the
	// diagnostic.
	leaked := client.ExecResult{ExitCode: 1, Stdout: []byte(
		"CHECK-FAIL: env holds vk-llm-secret-123\n")}
	if got := checkOutputTail(leaked, "vk-llm-secret-123", ""); strings.Contains(got, "vk-llm-secret-123") || !strings.Contains(got, "[redacted]") {
		t.Errorf("checkOutputTail with a key in the output = %q, want it redacted", got)
	}
	// The 300-character cut still holds on a long verdict.
	long := strings.Repeat("x", 500) + "\n"
	if got := lastLine("banner\n" + long); len(got) != 300 {
		t.Errorf("lastLine cut = %d characters, want 300", len(got))
	}
}

// The agent driver on fork A starts with set -e and clears the artifacts
// directory before the agent runs: a stale change.sh from an earlier attempt
// on the same fork must never be dumped as this run's artifact, and a failed
// mkdir must abort the driver instead of dumping leftovers.
func TestProvenAgentDriverClearsArtifactsFirst(t *testing.T) {
	script := provenAgentDriver("run-agent")
	lines := strings.Split(script, "\n")
	if lines[0] != "set -e" {
		t.Errorf("driver starts with %q, want set -e first so a failed mkdir aborts", lines[0])
	}
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "rm -rf "+provenArtifactDir+"\nmkdir -p "+provenArtifactDir) {
		t.Errorf("driver = %q, want the artifacts directory cleared before it is made", joined)
	}
	// The clear must come before the agent command, not after.
	clear := strings.Index(joined, "rm -rf "+provenArtifactDir)
	agent := strings.Index(joined, "run-agent")
	if clear < 0 || agent < 0 || clear > agent {
		t.Errorf("driver clears artifacts at %d, agent runs at %d: want clear first", clear, agent)
	}
}
