package provider

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runWrapperWithStub runs provenAgentExampleWrapper's shell with `claude`
// shadowed by a stub that records its environment and prompt (the argument
// after -p) in the given directory and exits 0. It returns the stub's env
// dump and the recorded prompt.
func runWrapperWithStub(t *testing.T, dir, stdin string) (envDump, prompt string) {
	t.Helper()
	stub := filepath.Join(dir, "bin", "claude")
	if err := os.MkdirAll(filepath.Dir(stub), 0o755); err != nil {
		t.Fatalf("mkdir stub dir: %v", err)
	}
	stubScript := "#!/bin/sh\n" +
		"env -0 > " + dir + "/claude-env.txt\n" +
		"for a in \"$@\"; do printf '%s\\n' \"$a\"; done > " + dir + "/claude-args.txt\n" +
		"exit 0\n"
	if err := os.WriteFile(stub, []byte(stubScript), 0o755); err != nil {
		t.Fatalf("write stub: %v", err)
	}
	cmd := exec.Command("sh", "-c", provenAgentExampleWrapper)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + filepath.Join(dir, "bin") + ":/usr/bin:/bin"}
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("wrapper failed: %v\n%s", err, out)
	}
	env, err := os.ReadFile(dir + "/claude-env.txt")
	if err != nil {
		t.Fatalf("read env dump: %v", err)
	}
	args, err := os.ReadFile(dir + "/claude-args.txt")
	if err != nil {
		t.Fatalf("read args dump: %v", err)
	}
	return string(env), string(args)
}

// wrapperEnvOf returns the value of NAME in the stub's env dump, which env
// -0 wrote NUL-separated ("" when absent) — NUL because values may hold
// newlines (the multi-line SSH key).
func wrapperEnvOf(env, name string) string {
	for _, entry := range strings.Split(strings.TrimSuffix(env, "\x00"), "\x00") {
		if v, ok := strings.CutPrefix(entry, name+"="); ok {
			return v
		}
	}
	return ""
}

// The wrapper's semantics, run for real: the shell is executed with a claude
// stub, and the environment the stub receives — not a substring of the
// wrapper's source — must hold the mapped keys, and its prompt the task
// without any credential. The stdin is exactly what the provider feeds the
// agent (provenAgentStdin), including a multi-line OpenSSH private key.
func TestAgentWrapperRunsAndPassesEnvSemantically(t *testing.T) {
	llmKey := "sk-ant-test-1234567890abcdef"
	sshKey := "-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAABG5vbmU=\nmore line two\n-----END OPENSSH PRIVATE KEY-----"
	task := "Make /var/lib/demo/marker say changed-by-proven-demo. Write the change script to /root/change-artifacts/change.sh."
	stdin := provenAgentStdin(task, llmKey, sshKey)
	dir := t.TempDir()

	env, args := runWrapperWithStub(t, dir, stdin)

	// The LLM key reaches claude under the variable claude reads.
	if got := wrapperEnvOf(env, "ANTHROPIC_API_KEY"); got != llmKey {
		t.Fatalf("ANTHROPIC_API_KEY = %q, want the LLM key", got)
	}
	// The SSH key reaches claude whole: a multi-line key must not be cut at
	// its first line by a line-oriented extraction.
	if got := wrapperEnvOf(env, "VIRTAX_AGENT_SSH_KEY"); got != sshKey {
		t.Fatalf("VIRTAX_AGENT_SSH_KEY = %q, want the multi-line key", got)
	}
	// The raw stream variable names are NOT what claude receives: the LLM key
	// travels under the mapped name only.
	if got := wrapperEnvOf(env, "VIRTAX_AGENT_LLM_KEY"); got != "" {
		t.Fatalf("claude received VIRTAX_AGENT_LLM_KEY=%q; the key must be mapped to ANTHROPIC_API_KEY", got)
	}
	// The prompt is the task alone: no credentials marker, no key material.
	if !strings.Contains(args, task) {
		t.Fatalf("prompt lost the task:\n%s", args)
	}
	for _, banned := range []string{"--- credentials", llmKey, "OPENSSH PRIVATE KEY", "b3BlbnNzaC1rZXk"} {
		if strings.Contains(args, banned) {
			t.Fatalf("prompt carries credential content (%q):\n%s", banned, args)
		}
	}
	// No credential landed on the machine's disk through the wrapper: the
	// working directory holds nothing the agent could read a key from.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read workdir: %v", err)
	}
	for _, e := range entries {
		if e.Name() == "bin" || e.Name() == "claude-env.txt" || e.Name() == "claude-args.txt" {
			continue
		}
		t.Errorf("wrapper wrote %q into the working directory", e.Name())
	}
}

// One wrapper line, two prefix assignments of the same command: the second
// assignment must sit directly against the claude invocation with no `;`
// between the assignments — a separate statement would outlive the claude
// process it belongs to (and hold the key in the shell for every later
// command).
func TestAgentWrapperAssignmentsAreCommandPrefixes(t *testing.T) {
	i := strings.Index(provenAgentExampleWrapper, "ANTHROPIC_API_KEY=$(printf")
	if i < 0 {
		t.Fatal("wrapper does not assign ANTHROPIC_API_KEY")
	}
	if !strings.Contains(provenAgentExampleWrapper[i:], " VIRTAX_AGENT_SSH_KEY=$(printf") {
		t.Fatalf("the SSH-key assignment is not the second prefix assignment of the same command:\n%s", provenAgentExampleWrapper)
	}
	seg := provenAgentExampleWrapper[i:strings.Index(provenAgentExampleWrapper, "claude ")]
	if strings.Contains(seg, ";") {
		t.Fatalf("a `;` separates the two key assignments; they must both be prefixes of the one claude command:\n%s", seg)
	}
}
