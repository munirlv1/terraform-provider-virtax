package provider

import (
	"strings"
	"testing"
)

// The documented agent wrapper must read stdin once into a file, give the
// agent a credentials-free prompt, and leave the credentials section in an
// artifacts file for the provider's leak check. Two `sed` processes
// competing for one stdin would race: whichever reads first can empty the
// stream before the other runs, so the prompt loses the task or the
// artifacts file loses the credentials the leak check wants to see.
func TestAgentWrapperReadsStdinOnce(t *testing.T) {
	cmd := provenAgentExampleWrapper
	if !strings.Contains(cmd, "stdin=$(cat)") {
		t.Fatalf("agent_command does not read stdin exactly once into a variable:\n%s", cmd)
	}
	if strings.Contains(cmd, "sed") && !strings.Contains(cmd, "agent-stdin.txt") {
		t.Fatalf("agent_command reads a stream it does not own:\n%s", cmd)
	}
	if n := strings.Count(cmd, "$(cat);"); n != 1 {
		t.Fatalf("agent_command reads stdin %d times, want once:\n%s", n, cmd)
	}
	if !strings.Contains(cmd, "VIRTAX_AGENT_LLM_KEY=") {
		t.Fatalf("agent_command does not pass the key through the environment:\n%s", cmd)
	}
	if !strings.Contains(cmd, "agent-stdin.txt") {
		t.Fatalf("agent_command does not park the credentials in the artifacts file:\n%s", cmd)
	}
	// The claude invocation reads its prompt from the parked file's variable,
	// never from the live stdin stream.
	if !strings.Contains(cmd, `-p "$prompt"`) {
		t.Fatalf("agent_command does not feed claude the parked prompt:\n%s", cmd)
	}
}
