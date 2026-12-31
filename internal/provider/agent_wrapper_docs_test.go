package provider

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The documented agent wrapper must read stdin once into a shell variable,
// keep every credential out of the files the agent works with, give the
// agent a credentials-free prompt, and hand claude its keys through the
// environment. Two `sed` processes competing for one stdin would race:
// whichever reads first can empty the stream before the other runs, so the
// prompt loses the task or the key never reaches the environment. Writing
// the parked stdin to a file in the agent's cwd is refused instead: the
// agent (and anything it runs, including the change script it writes) can
// read that file, and the key would land on the machine's disk, where the
// provider's leak check over the artifacts never looks.
func TestAgentWrapperReadsStdinOnce(t *testing.T) {
	cmd := provenAgentExampleWrapper
	if !strings.Contains(cmd, "stdin=$(cat)") {
		t.Fatalf("agent_command does not read stdin exactly once into a variable:\n%s", cmd)
	}
	if strings.Contains(cmd, "sed") && !strings.Contains(cmd, "printf '%s' \"$stdin\"") {
		t.Fatalf("agent_command reads a stream it does not own:\n%s", cmd)
	}
	if n := strings.Count(cmd, "$(cat);"); n != 1 {
		t.Fatalf("agent_command reads stdin %d times, want once:\n%s", n, cmd)
	}
	if !strings.Contains(cmd, "VIRTAX_AGENT_LLM_KEY=") {
		t.Fatalf("agent_command does not pass the key through the environment:\n%s", cmd)
	}
	if !strings.Contains(cmd, "VIRTAX_AGENT_SSH_KEY=") {
		t.Fatalf("agent_command does not pass the SSH key through the environment:\n%s", cmd)
	}
	// No credential is parked in a file: nothing in the command redirects
	// stdin into the artifacts directory (or anywhere else).
	for _, sink := range []string{"> /root/change-artifacts/", "agent-stdin.txt"} {
		if strings.Contains(cmd, sink) {
			t.Fatalf("agent_command writes the credential-bearing stdin to a file (%s):\n%s", sink, cmd)
		}
	}
	// The claude invocation reads its prompt from the parked variable, never
	// from the live stdin stream.
	if !strings.Contains(cmd, `-p "$prompt"`) {
		t.Fatalf("agent_command does not feed claude the parked prompt:\n%s", cmd)
	}
}

// The documentation that carries the wrapper must agree with it: the README,
// the Registry docs page and the example snippet each embed the same
// agent_command, so the no-file-on-disk shape is checked in the real files,
// not only in the Go constant.
func TestAgentWrapperDocsMatchMemoryOnly(t *testing.T) {
	cmd := provenAgentExampleWrapper
	for _, doc := range []struct {
		path    string
		marker  string
		command string
	}{
		{"README.md", "agent_command = ", cmd},
		{"docs/resources/proven_change.md", "agent_command = ", cmd},
		{"examples/resources/virtax_proven_change/resource.tf", "agent_command = ", cmd},
	} {
		body, err := os.ReadFile(filepath.Join("..", "..", doc.path))
		if err != nil {
			t.Fatalf("read %s: %v", doc.path, err)
		}
		text := string(body)
		i := strings.Index(text, doc.marker)
		if i < 0 {
			t.Fatalf("%s carries no %s line", doc.path, doc.marker)
		}
		line := text[i+len(doc.marker):]
		if j := strings.IndexByte(line, '\n'); j >= 0 {
			line = line[:j]
		}
		line = strings.TrimSpace(line)
		// The docs carry the command inside HCL string quotes; strip that
		// pair and the HCL `\"` escapes so the comparison below is against
		// the raw shell text the Go constant holds.
		line = strings.TrimPrefix(line, `"`)
		line = strings.TrimSuffix(line, `"`)
		unquoted := strings.ReplaceAll(line, `\"`, `"`)
		if unquoted != cmd {
			t.Errorf("%s agent_command drifted from provenAgentExampleWrapper:\n got: %s\nwant: %s", doc.path, unquoted, cmd)
		}
		for _, banned := range []string{"agent-stdin.txt", "> /root/change-artifacts/"} {
			if strings.Contains(line, banned) {
				t.Errorf("%s writes the credential-bearing stdin to a file (%s)", doc.path, banned)
			}
		}
	}
}
