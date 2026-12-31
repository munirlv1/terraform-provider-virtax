package provider

import (
	"context"
	"encoding/base64"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
	clusterpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/clusterpb"
	machinepb "github.com/munirlv1/terraform-provider-virtax/internal/gen/machinepb"
)

// The proven-change tests run the resource's Create, Update and Delete
// against the fake cluster: every fork, disk, point and exec stream is
// served by the fake, so a test can assert the whole proof story — what
// ran where, in which order, and what was removed afterwards — without a
// cluster.

// agentScript is the deterministic agent the tests use: it reads its stdin
// (the task, then the credentials), writes a change script that fixes a
// marker file the check looks at, and writes a verify note. It is labeled
// loudly as a test stand-in, exactly as the example's agent is.
const agentScript = `#!/bin/sh
# TEST AGENT — deterministic stand-in, not a real agent.
stdin=$(cat)
echo "$stdin" > /root/change-artifacts/stdin-seen.txt
cat > /root/change-artifacts/change.sh <<'CHANGE'
#!/bin/sh
echo proven-by-test > /var/lib/demo/changed
CHANGE
echo "agent saw task of $(printf %s "$stdin" | head -c 20 | tr '\n' ' ')... chars" > /root/change-artifacts/verify.txt
`

// checkScript is the check the tests pair with it: the change ran (the
// marker file says so) and it is not careless (the file holds the exact
// payload).
const checkScript = `test "$(cat /var/lib/demo/changed 2>/dev/null)" = proven-by-test && echo CHECK-OK || { echo CHECK-FAIL: marker missing or wrong; exit 1; }`

// artifactDump is what the fake's exec handler answers for fork A's agent
// run: the driver's own output is nothing, so the dump is all stdout.
func artifactDump(change, verify string) []byte {
	var b strings.Builder
	if change != "" {
		fmt.Fprintf(&b, "===ARTIFACT:change.sh===\n%s", base64Of(change))
	}
	if verify != "" {
		fmt.Fprintf(&b, "===ARTIFACT:verify.txt===\n%s", base64Of(verify))
	}
	b.WriteString("===ARTIFACT-END===\n")
	return []byte(b.String())
}

func base64Of(s string) string {
	return base64.StdEncoding.EncodeToString([]byte(s)) + "\n"
}

// isAgentStdin reports whether the exec's stdin carries the task first and
// the credentials after the separator.
func isAgentStdin(stdin []byte, task string) bool {
	s := string(stdin)
	sep := "--- credentials (do not write these anywhere) ---"
	before, after, ok := strings.Cut(s, sep)
	return ok && strings.HasPrefix(before, task) && strings.Contains(after, "VIRTAX_AGENT_LLM_KEY=")
}

// agentHandler answers fork A's agent run with the artifact dump of the
// given change script, and records the agent's stdin when seen is given.
func agentHandler(t *testing.T, change string, seen *[]string) func(*fakeExec) fakeExecAnswer {
	t.Helper()
	return func(e *fakeExec) fakeExecAnswer {
		if strings.Contains(strings.Join(e.Command, " "), "change-artifacts") {
			if seen != nil {
				*seen = append(*seen, string(e.Stdin))
			}
			return fakeExecAnswer{stdout: artifactDump(change, "verify: ok")}
		}
		return fakeExecAnswer{}
	}
}

// fakeFS models the little filesystem the provider's file writes and the
// proven runner use, per machine: `cat > "path"` stores the exec's stdin,
// the marker and stamp reads answer from the model, and the runner — the
// sh -c whose text asks for the change script — actually interprets its
// steps: the script must be there, its `echo value > path` lines take
// effect, and the check's `test "$(cat path)" = value` shape decides green
// or red. The stamp is a plain file the provider writes after a passing
// production run. A provider that promotes without staging the script
// first, or that trusts a marker no run completed, fails here the way it
// fails on a real cluster.
type fakeFS struct {
	mu    sync.Mutex
	files map[string]map[string]string // machine id -> path -> content
}

func newFakeFS() *fakeFS {
	return &fakeFS{files: map[string]map[string]string{}}
}

// handle answers one exec stream the way a machine with this filesystem
// would. The agent's own run is answered by the caller (fsHandler).
func (fs *fakeFS) handle(e *fakeExec) fakeExecAnswer {
	cmd := strings.Join(e.Command, " ")
	fs.mu.Lock()
	defer fs.mu.Unlock()
	m := fs.files[e.Machine]
	if m == nil {
		m = map[string]string{}
		fs.files[e.Machine] = m
	}
	switch {
	case strings.Contains(cmd, `cat > "`): // a file write: stdin is the content
		if path := quotedPathAfter(cmd, `cat > "`); path != "" {
			m[path] = string(e.Stdin)
		}
		return fakeExecAnswer{}
	case strings.Contains(cmd, "mv -f ") && !strings.Contains(cmd, "printf '%s' "): // the provider's own atomic rename into place (the runner's mv lives inside its sh -c text, which carries the proof printf, and is interpreted by the runner case)
		// The provider's rename carries a symlink refusal before the mv:
		// this model holds no symlinks, so the check always passes and the
		// rename takes effect.
		src := singleQuotedPathAfter(cmd, "mv -f ")
		rest := cmd[strings.Index(cmd, "mv -f ")+len("mv -f "):]
		dst := singleQuotedPathAfter(rest[len(src):], " ")
		if src != "" && dst != "" {
			// A real mv -f with a missing source fails and leaves the
			// destination alone; the model must not clobber it with "".
			if _, ok := m[src]; !ok {
				return fakeExecAnswer{code: 1, stderr: []byte("mv: cannot stat " + shQuote(src) + ": no such file")}
			}
			m[dst] = m[src]
			delete(m, src)
		}
		return fakeExecAnswer{}
	case strings.Contains(cmd, "rm -f "): // a file removal
		if path := singleQuotedPathAfter(cmd, "rm -f "); path != "" {
			delete(m, path)
		}
		return fakeExecAnswer{}
	case strings.Contains(cmd, "cat "+provenMarkerPath+".done"): // the stamp read (before the marker read: the paths share a prefix)
		return fakeExecAnswer{stdout: []byte(m[provenMarkerPath+".done"])}
	case strings.Contains(cmd, "cat "+provenMarkerPath+".ran"): // the run-proof read (same prefix trap)
		return fakeExecAnswer{stdout: []byte(m[provenMarkerPath+".ran"])}
	case strings.Contains(cmd, "if [ -e "): // the sentinel marker/stamp read: missing answers nomarker/nostamp
		// The first cat after the test carries the path, single-quoted.
		path := singleQuotedPathAfter(cmd, "if [ -e ")
		if path == "" {
			return fakeExecAnswer{stderr: []byte("fakeFS: sentinel read without a path"), code: 2}
		}
		if content, ok := m[path]; ok {
			return fakeExecAnswer{stdout: []byte(content)}
		}
		if strings.HasSuffix(path, ".done") || strings.HasSuffix(path, ".ran") {
			return fakeExecAnswer{stdout: []byte("nostamp")}
		}
		return fakeExecAnswer{stdout: []byte("nomarker")}
	case strings.Contains(cmd, "cat "+provenMarkerPath): // the marker read
		return fakeExecAnswer{stdout: []byte(m[provenMarkerPath])}
	case strings.Contains(cmd, "if [ ! -f "+provenScriptPath+" ]"): // the runner
		check := checkOfRunner(e.Command[len(e.Command)-1])
		// The production runner carries the proof_id in its own `.ran`
		// write; the test checks' text never holds a proof-shaped tail, so
		// the last proof_id-like word in the runner text is the one the
		// runner was given to write. The provider's runner embeds exactly
		// one `printf '%s' <proof>` before the mv — read it from there.
		proof := ""
		if i := strings.Index(cmd, "printf '%s' "); i >= 0 {
			rest := cmd[i+len("printf '%s' "):]
			if j := strings.IndexByte(rest, ' '); j >= 0 {
				proof = rest[:j]
			}
		}
		return fs.run(m, check, proof)
	}
	return fakeExecAnswer{}
}

// run is the runner's effect on one machine's files; check is the runner's
// embedded check text. The runner writes no completion stamp: the provider
// does, after the run passed. When runProof is non-empty (the production
// runner carries the proof_id), the runner's own step is modeled too: right
// after the check passes, the proof lands in `<marker>.ran` — the
// machine-side evidence a stamp-only retry finishes from.
func (fs *fakeFS) run(m map[string]string, check, runProof string) fakeExecAnswer {
	script, ok := m[provenScriptPath]
	if !ok {
		return fakeExecAnswer{code: 3, stdout: []byte("PROVEN:FAIL no change script at " + provenScriptPath + "\n")}
	}
	for _, line := range strings.Split(script, "\n") {
		if value, path, ok := echoRedirect(line); ok {
			m[path] = value
		}
	}
	if sub := checkShape.FindStringSubmatch(check); sub != nil {
		path, want := sub[1], sub[2]
		if m[path] != want {
			return fakeExecAnswer{code: 1, stdout: []byte("CHECK-FAIL: " + path + " says '" + m[path] + "'\n")}
		}
	}
	if runProof != "" {
		m[provenMarkerPath+".ran"] = runProof
	}
	return fakeExecAnswer{stdout: []byte("CHECK-OK\nPROVEN:OK\n")}
}

// file reads one modeled file back ("" when it is not there).
func (fs *fakeFS) file(machine, path string) string {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return fs.files[machine][path]
}

// put writes one modeled file directly, as an out-of-band actor would.
func (fs *fakeFS) put(machine, path, content string) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	m := fs.files[machine]
	if m == nil {
		m = map[string]string{}
		fs.files[machine] = m
	}
	m[path] = content
}

// ran returns the modeled `.ran` run proof ("" when it is not there).
func (fs *fakeFS) ran(machine string) string {
	return fs.file(machine, provenMarkerPath+".ran")
}

// fsHandler is a full handler: the agent run answers with the given change
// script's artifact dump, everything else goes through the modeled
// filesystem.
func fsHandler(change string) (*fakeFS, func(*fakeExec) fakeExecAnswer) {
	fs := newFakeFS()
	return fs, func(e *fakeExec) fakeExecAnswer {
		if strings.Contains(strings.Join(e.Command, " "), "change-artifacts") {
			return fakeExecAnswer{stdout: artifactDump(change, "verify: ok")}
		}
		return fs.handle(e)
	}
}

// quotedPathAfter returns the first quoted word after marker in cmd.
func quotedPathAfter(cmd, marker string) string {
	i := strings.Index(cmd, marker)
	if i < 0 {
		return ""
	}
	rest := cmd[i+len(marker):]
	j := strings.Index(rest, `"`)
	if j < 0 {
		return ""
	}
	return rest[:j]
}

// singleQuotedPathAfter returns the first single-quoted word after marker
// in cmd (the shape shQuote produces, which removeMachineFile sends).
func singleQuotedPathAfter(cmd, marker string) string {
	i := strings.Index(cmd, marker)
	if i < 0 {
		return ""
	}
	rest := cmd[i+len(marker):]
	if !strings.HasPrefix(rest, "'") {
		return ""
	}
	rest = rest[1:]
	j := strings.Index(rest, "'")
	if j < 0 {
		return ""
	}
	return rest[:j]
}

// echoRedirect parses one `echo value > path` line (the only script shape
// the modeled runner needs).
func echoRedirect(line string) (value, path string, ok bool) {
	rest, found := strings.CutPrefix(strings.TrimSpace(line), "echo ")
	if !found {
		return "", "", false
	}
	value, path, found = strings.Cut(rest, " > ")
	if !found || value == "" || path == "" {
		return "", "", false
	}
	return strings.Trim(value, `"`), strings.TrimSpace(path), true
}

// checkOfRunner pulls the check out of the runner's sh -c text: the runner
// runs it as its own sh -c '<check>' word.
func checkOfRunner(runner string) string {
	i := strings.Index(runner, "sh -c '")
	if i < 0 {
		return ""
	}
	rest := runner[i+len("sh -c '"):]
	if j := strings.LastIndex(rest, "'"); j >= 0 {
		return rest[:j]
	}
	return rest
}

// checkShape finds the one check shape the tests use:
// test "$(cat path)" = value
var checkShape = regexp.MustCompile(`test "\$\(cat ([^)"\s]+)[^)]*\)"\)\s*=\s*([^\s&]+)`)

// runProvenCreate runs one Create of the resource over the fake cluster and
// returns the state (null when Create failed) with the diagnostics.
func runProvenCreate(t *testing.T, c client.Client, plan provenChangeModel) (provenChangeModel, diagSet) {
	t.Helper()
	return runProvenCreateClient(t, c, plan)
}

// runProvenCreateClient is runProvenCreate over an arbitrary client (the
// fake, or a wrapper around it that fails some calls).
func runProvenCreateClient(t *testing.T, c client.Client, plan provenChangeModel) (provenChangeModel, diagSet) {
	t.Helper()
	ctx := context.Background()
	r := &provenChangeResource{}
	sch := schemaOf(t, r)
	configure(t, r, c)
	planned := tfsdk.Plan{Schema: sch}
	if diags := planned.Set(ctx, plan); diags.HasError() {
		t.Fatalf("plan: %v", diags)
	}
	configured := tfsdk.Config{Schema: sch, Raw: planned.Raw}
	resp := &resource.CreateResponse{State: tfsdk.State{
		Schema: sch,
		Raw:    tftypes.NewValue(sch.Type().TerraformType(ctx), nil),
	}}
	r.Create(ctx, resource.CreateRequest{Config: configured, Plan: planned}, resp)
	var got provenChangeModel
	if resp.State.Raw.IsNull() {
		return got, diagSet{resp.Diagnostics}
	}
	if diags := resp.State.Get(ctx, &got); diags.HasError() {
		t.Fatalf("resulting state: %v", diags)
	}
	return got, diagSet{resp.Diagnostics}
}

// diagSet wraps diagnostics for assertions.
type diagSet struct {
	diags diag.Diagnostics
}

// hasError reports whether any diagnostic is an error.
func (d diagSet) hasError() bool { return d.diags.HasError() }

// errorNames reports whether an error diagnostic's summary contains substr.
func (d diagSet) errorNames(substr string) bool {
	for _, e := range d.diags.Errors() {
		if strings.Contains(e.Summary(), substr) {
			return true
		}
	}
	return false
}

// provenPlan is the plan every test starts from: the machine the fake
// seeded, the test agent and the test check.
func provenPlan(machineID string) provenChangeModel {
	return provenChangeModel{
		MachineID:      types.StringValue(machineID),
		Task:           types.StringValue("make the marker say proven-by-test"),
		AgentCommand:   types.StringValue(agentScript),
		Check:          types.StringValue(checkScript),
		LeftoverForks:  types.SetNull(types.StringType),
		LeftoverDisks:  types.SetNull(types.StringType),
		LeftoverPoints: types.SetNull(types.StringType),
		Name:           types.StringValue("fix-marker"),
		Labels:         types.MapNull(types.StringType),
		Tags:           types.ListNull(types.StringType),
	}
}

// seedProvenMachine puts one running machine in the fake's store.
func seedProvenMachine(f *fakeCluster) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seq++
	m := &clusterpb.Placed{
		Id: fmt.Sprintf("mch_%020x", f.seq), Name: "prod",
		Phase: machinepb.Phase_PHASE_RUNNING, Wanted: machinepb.Phase_PHASE_RUNNING,
		Shape: &machinepb.Shape{Cpus: 1, Memory: 1 << 30, Kind: machinepb.Kind_KIND_OCI},
	}
	f.machines[m.GetId()] = m
	return m.GetId()
}

func TestProvenCreateProvesOnTwoForks(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	var agentStdins []string
	f.handler = agentHandler(t, "echo proven-by-test > /var/lib/demo/changed\n", &agentStdins)

	got, diags := runProvenCreate(t, c, provenPlan(machineID))
	if diags.hasError() {
		t.Fatalf("create: %v", diags.diags)
	}
	if got.Status.ValueString() != provenStatusProven {
		t.Errorf("status = %q, want proven", got.Status.ValueString())
	}
	if got.Script.ValueString() == "" {
		t.Error("script is empty in state")
	}
	if got.ProofID.ValueString() != proofID(got.Script.ValueString(), machineID, checkScript) {
		t.Errorf("proof_id = %q, want the script's %q", got.ProofID.ValueString(), proofID(got.Script.ValueString(), machineID, checkScript))
	}
	if len(got.ProofID.ValueString()) != 12 {
		t.Errorf("proof_id is %d characters, want 12", len(got.ProofID.ValueString()))
	}
	if !got.RollbackPointID.IsNull() {
		t.Errorf("rollback_point_id = %v, want null before promotion", got.RollbackPointID)
	}
	// The agent's stdin carried the task and the credentials separator.
	if len(agentStdins) != 1 || !isAgentStdin([]byte(agentStdins[0]), "make the marker say proven-by-test") {
		t.Errorf("agent stdin = %q, want the task followed by the credentials", agentStdins)
	}
	// The cluster holds no helper left: no machines beyond production, no
	// points, no disks beyond any the test seeded.
	if left := countMachines(f); left != 1 {
		t.Errorf("%d machines are left in the cluster, want only production", left)
	}
	if left := len(f.points); left != 0 {
		t.Errorf("%d points are left in the cluster, want none", left)
	}
}

// countMachines counts the machines in the fake's store.
func countMachines(f *fakeCluster) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.machines)
}

func TestProvenCreateAgentFailureLeavesStateEmpty(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	f.handler = func(e *fakeExec) fakeExecAnswer {
		if strings.Contains(strings.Join(e.Command, " "), "change-artifacts") {
			return fakeExecAnswer{code: 1, stderr: []byte("agent: the task is impossible")}
		}
		return fakeExecAnswer{}
	}
	got, diags := runProvenCreate(t, c, provenPlan(machineID))
	if !diags.hasError() || !diags.errorNames("Agent run failed") {
		t.Fatalf("create diags = %v, want an Agent run failed error", diags.diags)
	}
	if diags.errorNames("Agent run failed") && !strings.Contains(diagString(diags.diags), "impossible") {
		t.Errorf("the agent's own output is not quoted in the error: %v", diags.diags)
	}
	// State stays empty: the create retries whole.
	if got.ID.ValueString() != "" {
		t.Errorf("state holds id %q after a failed proof, want none", got.ID.ValueString())
	}
	// Production is intact and nothing is left over.
	if left := countMachines(f); left != 1 {
		t.Errorf("%d machines are left, want only production", left)
	}
	if left := len(f.points); left != 0 {
		t.Errorf("%d points are left, want none", left)
	}
	if left := len(f.disks); left != 0 {
		t.Errorf("%d disks are left, want none (the frozen point disks went with their points)", left)
	}
}

// diagString renders diagnostics as one string.
func diagString(d diag.Diagnostics) string {
	var b strings.Builder
	for _, e := range d.Errors() {
		fmt.Fprintf(&b, "%s: %s\n", e.Summary(), e.Detail())
	}
	for _, w := range d.Warnings() {
		fmt.Fprintf(&b, "warning %s: %s\n", w.Summary(), w.Detail())
	}
	return b.String()
}

func TestProvenCreateRefusesScriptCarryingKey(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	leaky := "echo 'key sk-proven-fake123' > /var/lib/demo/changed\n"
	f.handler = func(e *fakeExec) fakeExecAnswer {
		if strings.Contains(strings.Join(e.Command, " "), "change-artifacts") {
			return fakeExecAnswer{stdout: artifactDump(leaky, "")}
		}
		return fakeExecAnswer{}
	}
	t.Setenv("VIRTAX_AGENT_LLM_KEY", "sk-proven-fake123")
	got, diags := runProvenCreate(t, c, provenPlan(machineID))
	if !diags.hasError() || !diags.errorNames("Agent leaked a credential") {
		t.Fatalf("create diags = %v, want an Agent leaked a credential error", diags.diags)
	}
	if got.ID.ValueString() != "" {
		t.Errorf("state holds id %q after a refused script, want none", got.ID.ValueString())
	}
	if left := countMachines(f); left != 1 {
		t.Errorf("%d machines are left, want only production", left)
	}
}

func TestProvenCreateProofFailureOnForkB(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	f.handler = func(e *fakeExec) fakeExecAnswer {
		cmd := strings.Join(e.Command, " ")
		if strings.Contains(cmd, "change-artifacts") {
			return fakeExecAnswer{stdout: artifactDump("exit 7\n", "")}
		}
		// The runner on fork B: the script fails, the runner's own marker in
		// its output. The file-write and atomic-rename execs carry a marker
		// path too and are answered empty, like a machine would.
		if strings.Contains(cmd, "if [ ! -f "+provenScriptPath+" ]") {
			return fakeExecAnswer{code: 7, stdout: []byte("PROVEN:FAIL exit 7\n")}
		}
		return fakeExecAnswer{}
	}
	got, diags := runProvenCreate(t, c, provenPlan(machineID))
	if !diags.hasError() || !diags.errorNames("Proof run failed") {
		t.Fatalf("create diags = %v, want a Proof run failed error", diags.diags)
	}
	if got.ID.ValueString() != "" {
		t.Errorf("state holds id %q, want none", got.ID.ValueString())
	}
	if left := countMachines(f); left != 1 {
		t.Errorf("%d machines are left, want only production", left)
	}
}

func TestProvenUpdatePromotesWithMatchingApprove(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	fs, h := fsHandler("echo promoted-by-test > /var/lib/demo/changed\n")
	f.handler = h

	// Apply 1.
	got, diags := runProvenCreate(t, c, provenPlan(machineID))
	if diags.hasError() {
		t.Fatalf("create: %v", diags.diags)
	}
	script := got.Script.ValueString()
	proof := got.ProofID.ValueString()

	// Apply 2 with the matching approve.
	out, diags := runProvenUpdateApprove(t, c, got, proof)
	if diags.hasError() {
		t.Fatalf("update: %v", diags.diags)
	}
	if out.Status.ValueString() != provenStatusPromoted {
		t.Errorf("status = %q, want promoted", out.Status.ValueString())
	}
	if out.RollbackPointID.IsNull() || out.RollbackPointID.ValueString() == "" {
		t.Error("rollback_point_id is empty after promotion")
	}
	if left := len(f.points); left != 1 {
		t.Errorf("%d points are left, want only the rollback point", left)
	}
	// Production really holds the staged script, the marker and the done
	// stamp, and the marker says this proof's id.
	if fs.file(machineID, provenScriptPath) != script {
		t.Errorf("production does not hold the staged script")
	}
	if got := fs.file(machineID, provenMarkerPath); got != proof {
		t.Errorf("production marker = %q, want the proof id %q", got, proof)
	}
	if _, ok := fs.files[machineID][provenMarkerPath+".done"]; !ok {
		t.Error("production holds no done stamp: the run did not complete")
	}
	// The marker file on production says the change took effect.
	if fs.file(machineID, "/var/lib/demo/changed") != "promoted-by-test" {
		t.Errorf("the change did not take effect on production: %q", fs.file(machineID, "/var/lib/demo/changed"))
	}
}

// runProvenUpdateApprove runs one Update whose only change is approve.
func runProvenUpdateApprove(t *testing.T, c client.Client, state provenChangeModel, approve string) (provenChangeModel, diagSet) {
	t.Helper()
	ctx := context.Background()
	r := &provenChangeResource{}
	sch := schemaOf(t, r)
	configure(t, r, c)
	st := tfsdk.State{Schema: sch}
	if diags := st.Set(ctx, state); diags.HasError() {
		t.Fatalf("state: %v", diags)
	}
	plan := state
	plan.Approve = types.StringValue(approve)
	// The framework plans approve = config (the attribute has no
	// UseStateForUnknown and no Computed side), so the plan's approve is
	// what the operator set, whatever the state holds — including the
	// empty approve a failed apply resets the state to. Mirroring it here
	// keeps the already-promoted re-assert path a real no-op instead of a
	// diff only this harness would see.
	planned := tfsdk.Plan{Schema: sch}
	if diags := planned.Set(ctx, plan); diags.HasError() {
		t.Fatalf("plan: %v", diags)
	}
	configured := tfsdk.Config{Schema: sch, Raw: planned.Raw}
	resp := &resource.UpdateResponse{State: tfsdk.State{Schema: sch, Raw: st.Raw}}
	r.Update(ctx, resource.UpdateRequest{
		Config: configured, Plan: planned, State: st,
	}, resp)
	var got provenChangeModel
	if resp.State.Raw.IsNull() {
		return got, diagSet{resp.Diagnostics}
	}
	if diags := resp.State.Get(ctx, &got); diags.HasError() {
		t.Fatalf("resulting state: %v", diags)
	}
	return got, diagSet{resp.Diagnostics}
}

// A state whose script, machine_id or check was edited after the proof no
// longer describes the proof it claims: the recomputed proof_id does not
// match state's. The update refuses before anything runs — no point, no
// fork, no run — because approve compares against state's proof_id, and a
// tampered pair would promote a script no fork ever proved.
func TestProvenUpdateRefusesTamperedState(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	f.handler = agentHandler(t, "echo proven-by-test > /var/lib/demo/changed\n", nil)
	got, diags := runProvenCreate(t, c, provenPlan(machineID))
	if diags.hasError() {
		t.Fatalf("create: %v", diags.diags)
	}
	// Tamper: rewrite the script in state but keep the old proof_id.
	tampered := got
	tampered.Script = types.StringValue("echo tampered > /var/lib/demo/changed\n")
	out, udiags := runProvenUpdateApprove(t, c, tampered, got.ProofID.ValueString())
	if !udiags.hasError() || !udiags.errorNames("Proof integrity failed") {
		t.Fatalf("update diags = %v, want a Proof integrity failed error", udiags.diags)
	}
	// Nothing ran: no fork C, no point captured, production untouched.
	if left := len(f.points); left != 0 {
		t.Errorf("%d points exist, want none", left)
	}
	if left := countMachines(f); left != 1 {
		t.Errorf("%d machines are left, want only production", left)
	}
	if out.Status.ValueString() == provenStatusPromoted {
		t.Error("a tampered state was promoted")
	}
}

func TestProvenUpdateRejectsWrongApprove(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	f.handler = agentHandler(t, "echo proven-by-test > /var/lib/demo/changed\n", nil)
	got, diags := runProvenCreate(t, c, provenPlan(machineID))
	if diags.hasError() {
		t.Fatalf("create: %v", diags.diags)
	}
	out, udiags := runProvenUpdateApprove(t, c, got, "aaaaaaaaaaaa")
	if !udiags.hasError() || !udiags.errorNames("Approve refused") {
		t.Fatalf("update diags = %v, want an Approve refused error", udiags.diags)
	}
	// The resource is marked disapproved, everything else kept.
	if out.Status.ValueString() != provenStatusDisapproved {
		t.Errorf("status = %q, want disapproved", out.Status.ValueString())
	}
	if out.Script.ValueString() != got.Script.ValueString() {
		t.Error("the script changed on a refused approve")
	}
	// No fork C ran, no point was captured.
	if left := len(f.points); left != 0 {
		t.Errorf("%d points exist, want none", left)
	}
	if left := countMachines(f); left != 1 {
		t.Errorf("%d machines are left, want only production", left)
	}
}

func TestProvenUpdateRefusedWhenNotProven(t *testing.T) {
	// needs_human means a run failed in production and a human decides: an
	// approve cannot promote it, replace the resource instead.
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	state := provenPlan(machineID)
	state.Status = types.StringValue(provenStatusNeedsHuman)
	state.Script = types.StringValue("echo x")
	state.ProofID = types.StringValue(proofID("echo x", machineID, checkScript))
	state.ID = types.StringValue("pcv_test000000000001")
	out, diags := runProvenUpdateApprove(t, c, state, proofID("echo x", machineID, checkScript))
	if !diags.hasError() || !diags.errorNames("Promotion refused") {
		t.Fatalf("update diags = %v, want a Promotion refused error", diags.diags)
	}
	if out.ID.ValueString() != "" && out.Status.ValueString() == provenStatusPromoted {
		t.Error("a needs_human resource was promoted by an approve")
	}
}

// A disapproved resource (one wrong approve earlier) still holds its proof:
// the matching approve after the wrong one promotes, no replace, no re-proof.
func TestProvenUpdateWrongApproveThenCorrectPromotes(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	fs, h := fsHandler("echo promoted-by-test > /var/lib/demo/changed\n")
	f.handler = h
	got, diags := runProvenCreate(t, c, provenPlan(machineID))
	if diags.hasError() {
		t.Fatalf("create: %v", diags.diags)
	}
	proof := got.ProofID.ValueString()

	// The wrong approve: refused, status disapproved, everything else kept.
	out, udiags := runProvenUpdateApprove(t, c, got, "aaaaaaaaaaaa")
	if !udiags.hasError() || !udiags.errorNames("Approve refused") {
		t.Fatalf("wrong approve diags = %v, want an Approve refused error", udiags.diags)
	}
	if out.Status.ValueString() != provenStatusDisapproved {
		t.Fatalf("status = %q, want disapproved after the wrong approve", out.Status.ValueString())
	}

	// The correct approve after it: promotes the proven script.
	promoted, udiags := runProvenUpdateApprove(t, c, out, proof)
	if udiags.hasError() {
		t.Fatalf("correct approve after wrong one: %v", udiags.diags)
	}
	if promoted.Status.ValueString() != provenStatusPromoted {
		t.Errorf("status = %q, want promoted from disapproved by the matching approve", promoted.Status.ValueString())
	}
	if promoted.Script.ValueString() != got.Script.ValueString() {
		t.Error("the script changed on the promotion after a disapproved state")
	}
	if promoted.RollbackPointID.IsNull() || promoted.RollbackPointID.ValueString() == "" {
		t.Error("no rollback point after the promotion from disapproved")
	}
	if fs.file(machineID, provenMarkerPath) != proof {
		t.Errorf("production marker = %q, want the proof id", fs.file(machineID, provenMarkerPath))
	}
}

func TestProvenDestroyRemovesRollbackPoint(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	fs, h := fsHandler("echo promoted-by-test > /var/lib/demo/changed\n")
	f.handler = h
	got, diags := runProvenCreate(t, c, provenPlan(machineID))
	if diags.hasError() {
		t.Fatalf("create: %v", diags.diags)
	}
	out, udiags := runProvenUpdateApprove(t, c, got, got.ProofID.ValueString())
	if udiags.hasError() {
		t.Fatalf("update: %v", udiags.diags)
	}
	if out.Status.ValueString() != provenStatusPromoted {
		t.Errorf("status = %q, want promoted", out.Status.ValueString())
	}
	if got := fs.file(machineID, provenMarkerPath); got != out.ProofID.ValueString() {
		t.Errorf("marker after promotion = %q, want the proof %q (the verified read-back)", got, out.ProofID.ValueString())
	}
	if left := len(f.points); left != 1 {
		t.Fatalf("%d points before destroy, want the rollback point only", left)
	}
	runProvenDelete(t, c, out)
	if left := len(f.points); left != 0 {
		t.Errorf("%d points after destroy, want none", left)
	}
	if left := countMachines(f); left != 1 {
		t.Errorf("%d machines after destroy, want only production", left)
	}
}

// runProvenDelete runs one Delete over the given state.
func runProvenDelete(t *testing.T, c client.Client, state provenChangeModel) diag.Diagnostics {
	return runProvenDeleteClient(t, c, state)
}

// runProvenDeleteClient is runProvenDelete over an arbitrary client (the
// fake, or a wrapper around it that fails some calls).
func runProvenDeleteClient(t *testing.T, c client.Client, state provenChangeModel) diag.Diagnostics {
	t.Helper()
	ctx := context.Background()
	r := &provenChangeResource{}
	sch := schemaOf(t, r)
	configure(t, r, c)
	st := tfsdk.State{Schema: sch}
	if diags := st.Set(ctx, state); diags.HasError() {
		t.Fatalf("state: %v", diags)
	}
	resp := &resource.DeleteResponse{}
	r.Delete(ctx, resource.DeleteRequest{State: st}, resp)
	return resp.Diagnostics
}

func TestProvenMarkerStopsSecondPromotion(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	fs, h := fsHandler("echo promoted-by-test > /var/lib/demo/changed\n")
	f.handler = h
	got, diags := runProvenCreate(t, c, provenPlan(machineID))
	if diags.hasError() {
		t.Fatalf("create: %v", diags.diags)
	}
	proof := got.ProofID.ValueString()

	// A first promotion completed; a second Update sees its marker and its
	// done stamp through the modeled filesystem.
	_, udiags := runProvenUpdateApprove(t, c, got, proof)
	if udiags.hasError() {
		t.Fatalf("first update: %v", udiags.diags)
	}
	out, udiags := runProvenUpdateApprove(t, c, got, proof)
	if udiags.hasError() {
		t.Fatalf("update diags = %v, want a promoted no-op", udiags.diags)
	}
	if out.Status.ValueString() != provenStatusPromoted {
		t.Errorf("status = %q, want promoted without a second run", out.Status.ValueString())
	}
	// The change took effect exactly once: the second Update ran no script
	// (the file holds the first run's value, and the runner would have
	// refused a second run anyway).
	if fs.file(machineID, "/var/lib/demo/changed") != "promoted-by-test" {
		t.Errorf("the change's file = %q, want the first run's value", fs.file(machineID, "/var/lib/demo/changed"))
	}
}

// A marker without the done stamp is a run that never completed: the
// promotion retries (the script and check run again) instead of claiming
// promoted.
func TestProvenUnstampedMarkerRetries(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	fs, h := fsHandler("echo proven-by-test > /var/lib/demo/changed\n")
	f.handler = h
	got, diags := runProvenCreate(t, c, provenPlan(machineID))
	if diags.hasError() {
		t.Fatalf("create: %v", diags.diags)
	}
	proof := got.ProofID.ValueString()

	// Production holds this proof's marker, but no done stamp: the run
	// never completed.
	fs.put(machineID, provenMarkerPath, proof)

	out, udiags := runProvenUpdateApprove(t, c, got, proof)
	if udiags.hasError() {
		t.Fatalf("update diags = %v, want the promotion to retry and promote", udiags.diags)
	}
	if out.Status.ValueString() != provenStatusPromoted {
		t.Errorf("status = %q, want promoted after the retry", out.Status.ValueString())
	}
	// The script ran: the done stamp is there now, and the change took
	// effect.
	if _, ok := fs.files[machineID][provenMarkerPath+".done"]; !ok {
		t.Error("no done stamp after the retry: the script never ran")
	}
	if fs.file(machineID, "/var/lib/demo/changed") != "proven-by-test" {
		t.Error("the change did not take effect on the retry")
	}
}

// A promotion that failed on production (needs_human, the marker written
// but the run stopped before the stamp) is not promoted by another Update:
// a human decides — roll production back from the rollback point, or
// replace the resource for a fresh proof. The refusal keeps the rollback
// point and leaves the unstamped marker, so a later replace's promotion
// sees an unfinished run of this same script and may run it again.
func TestProvenNeedsHumanRefusesFurtherUpdates(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	fs, h := fsHandler("echo proven-by-test > /var/lib/demo/changed\n")
	f.handler = h
	got, diags := runProvenCreate(t, c, provenPlan(machineID))
	if diags.hasError() {
		t.Fatalf("create: %v", diags.diags)
	}
	proof := got.ProofID.ValueString()

	// First promotion attempt: the production run fails (the fake answers
	// the runner on production with a check failure), leaving needs_human.
	f.handler = func(e *fakeExec) fakeExecAnswer {
		if e.Machine == machineID && strings.Contains(strings.Join(e.Command, " "), "if [ ! -f ") {
			return fakeExecAnswer{code: 1, stdout: []byte("CHECK-FAIL: broke\n")}
		}
		return h(e)
	}
	needsHuman, udiags := runProvenUpdateApprove(t, c, got, proof)
	if !udiags.hasError() || !udiags.errorNames("Change script or check on production failed") {
		t.Fatalf("first update diags = %v, want a production failure", udiags.diags)
	}
	if needsHuman.Status.ValueString() != provenStatusNeedsHuman {
		t.Errorf("status = %q, want needs_human", needsHuman.Status.ValueString())
	}
	firstPoint := needsHuman.RollbackPointID.ValueString()
	if firstPoint == "" {
		t.Fatal("no rollback point after needs_human")
	}
	// The failed run left its marker on production, unstamped.
	if fs.file(machineID, provenMarkerPath) != proof {
		t.Errorf("production marker = %q, want the proof id", fs.file(machineID, provenMarkerPath))
	}
	if _, ok := fs.files[machineID][provenMarkerPath+".done"]; ok {
		t.Error("a failed run must not leave the done stamp")
	}

	// Another Update with the same approve is refused: no promotion without
	// a human. The rollback point and the unstamped marker survive.
	f.handler = h
	out, udiags := runProvenUpdateApprove(t, c, needsHuman, proof)
	if !udiags.hasError() || !udiags.errorNames("Promotion refused") {
		t.Fatalf("retry diags = %v, want Promotion refused", udiags.diags)
	}
	if out.RollbackPointID.ValueString() != firstPoint || len(f.points) != 1 {
		t.Error("the refusal must keep the rollback point")
	}
	if fs.file(machineID, provenMarkerPath) != proof {
		t.Error("the refusal must leave the marker")
	}
}

// An approve cleared and then re-asserted on a promoted change is answered
// by the marker check: a no-op that runs nothing and keeps the rollback
// point — the approve must not deadlock behind the promoted status.
func TestProvenApproveReAssertAfterPromotionIsNoop(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	fs, h := fsHandler("echo promoted-by-test > /var/lib/demo/changed\n")
	f.handler = h
	got, diags := runProvenCreate(t, c, provenPlan(machineID))
	if diags.hasError() {
		t.Fatalf("create: %v", diags.diags)
	}
	proof := got.ProofID.ValueString()
	promoted, udiags := runProvenUpdateApprove(t, c, got, proof)
	if udiags.hasError() {
		t.Fatalf("update: %v", udiags.diags)
	}
	firstRollback := promoted.RollbackPointID.ValueString()
	runsBefore := len(f.execRecord())

	// Clear, then set the same approve again.
	cleared, udiags := runProvenUpdateClearApprove(t, c, promoted)
	if udiags.hasError() {
		t.Fatalf("clear: %v", udiags.diags)
	}
	out, udiags := runProvenUpdateApprove(t, c, cleared, proof)
	if udiags.hasError() {
		t.Fatalf("re-asserted approve diags = %v, want a promoted no-op", udiags.diags)
	}
	if out.Status.ValueString() != provenStatusPromoted {
		t.Errorf("status = %q, want promoted kept", out.Status.ValueString())
	}
	if out.RollbackPointID.ValueString() != firstRollback {
		t.Error("the rollback point changed on the re-asserted approve")
	}
	if _, ok := fs.files[machineID][provenMarkerPath+".done"]; !ok {
		t.Error("the done stamp did not survive")
	}
	// No script ran again: the runner was not invoked between the two.
	for _, e := range f.execRecord()[runsBefore:] {
		if strings.Contains(strings.Join(e.Command, " "), "if [ ! -f ") {
			t.Error("the runner ran again on a re-asserted approve")
		}
	}
}

// Clearing the approve is a no-op whatever the status: a promoted change
// keeps its status, its marker and its rollback point.
func TestProvenApproveClearAfterPromotionIsNoop(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	fs, h := fsHandler("echo proven-by-test > /var/lib/demo/changed\n")
	f.handler = h
	got, diags := runProvenCreate(t, c, provenPlan(machineID))
	if diags.hasError() {
		t.Fatalf("create: %v", diags.diags)
	}
	out, udiags := runProvenUpdateApprove(t, c, got, got.ProofID.ValueString())
	if udiags.hasError() {
		t.Fatalf("update: %v", udiags.diags)
	}

	// Clear the approve: status, rollback point and everything else stay.
	cleared, udiags := runProvenUpdateClearApprove(t, c, out)
	if udiags.hasError() {
		t.Fatalf("clear diags = %v, want a no-op", udiags.diags)
	}
	if cleared.Status.ValueString() != provenStatusPromoted {
		t.Errorf("status = %q, want promoted kept", cleared.Status.ValueString())
	}
	if cleared.RollbackPointID.ValueString() != out.RollbackPointID.ValueString() {
		t.Error("the rollback point changed when the approve was cleared")
	}
	if cleared.Approve.ValueString() != "" {
		t.Errorf("approve = %q, want empty", cleared.Approve.ValueString())
	}
	if _, ok := fs.files[machineID][provenMarkerPath+".done"]; !ok {
		t.Error("the done stamp did not survive the clear")
	}
}

// runProvenUpdateClearApprove runs one Update whose only change is the
// approve being taken away.
func runProvenUpdateClearApprove(t *testing.T, c client.Client, state provenChangeModel) (provenChangeModel, diagSet) {
	t.Helper()
	ctx := context.Background()
	r := &provenChangeResource{}
	sch := schemaOf(t, r)
	configure(t, r, c)
	st := tfsdk.State{Schema: sch}
	if diags := st.Set(ctx, state); diags.HasError() {
		t.Fatalf("state: %v", diags)
	}
	plan := state
	plan.Approve = types.StringValue("")
	planned := tfsdk.Plan{Schema: sch}
	if diags := planned.Set(ctx, plan); diags.HasError() {
		t.Fatalf("plan: %v", diags)
	}
	configured := tfsdk.Config{Schema: sch, Raw: planned.Raw}
	resp := &resource.UpdateResponse{State: tfsdk.State{Schema: sch, Raw: st.Raw}}
	r.Update(ctx, resource.UpdateRequest{
		Config: configured, Plan: planned, State: st,
	}, resp)
	var got provenChangeModel
	if resp.State.Raw.IsNull() {
		return got, diagSet{resp.Diagnostics}
	}
	if diags := resp.State.Get(ctx, &got); diags.HasError() {
		t.Fatalf("resulting state: %v", diags)
	}
	return got, diagSet{resp.Diagnostics}
}

func TestProvenAgentStdinCarriesCredentialsNotState(t *testing.T) {
	// The credentials travel on the agent's stdin and nowhere near the
	// state: the state's own fields hold none of them.
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	var agentStdins []string
	f.handler = agentHandler(t, "echo proven-by-test > /var/lib/demo/changed\n", &agentStdins)
	t.Setenv("VIRTAX_AGENT_LLM_KEY", "sk-test-credential-value")
	t.Setenv("VIRTAX_AGENT_SSH_KEY", "ssh-ed25519 AAAATEST")
	got, diags := runProvenCreate(t, c, provenPlan(machineID))
	if diags.hasError() {
		t.Fatalf("create: %v", diags.diags)
	}
	stateFields := []string{
		got.Script.ValueString(), got.ProofID.ValueString(), got.Status.ValueString(),
		got.RollbackPointID.ValueString(), got.Name.ValueString(),
	}
	for _, secret := range []string{"sk-test-credential-value", "AAAATEST"} {
		for _, field := range stateFields {
			if strings.Contains(field, secret) {
				t.Errorf("the state carries the agent credential %q", secret)
			}
		}
		if !strings.Contains(strings.Join(agentStdins, "\n"), secret) {
			t.Errorf("the agent's stdin does not carry the credential %q", secret)
		}
	}
}

// An approve set on create cannot do anything: the proof does not exist
// yet. It is refused with a clear error, and nothing runs.
func TestProvenCreateRefusesApprove(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	f.handler = agentHandler(t, "echo proven-by-test > /var/lib/demo/changed\n", nil)
	plan := provenPlan(machineID)
	plan.Approve = types.StringValue("aaaaaaaaaaaa")
	got, diags := runProvenCreate(t, c, plan)
	if !diags.hasError() || !diags.errorNames("Approve cannot be set on create") {
		t.Fatalf("create diags = %v, want an Approve cannot be set on create error", diags.diags)
	}
	// Nothing ran: no capture, no fork, no exec.
	if left := countMachines(f); left != 1 {
		t.Errorf("%d machines exist, want only production", left)
	}
	if left := len(f.points); left != 0 {
		t.Errorf("%d points were captured, want none", left)
	}
	if len(f.execRecord()) != 0 {
		t.Error("execs ran for a create that must have refused at once")
	}
	if got.ID.ValueString() != "" {
		t.Errorf("state holds id %q, want none", got.ID.ValueString())
	}
}

// The configuration's labels and tags reach the helpers: the captured
// points and the fork machines carry them beside the provider's
// proven-change marker, and a name left out still names them.
func TestProvenHelpersCarryConfiguredLabelsTags(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	f.handler = agentHandler(t, "echo proven-by-test > /var/lib/demo/changed\n", nil)
	rec := &describedRecorder{Client: c}
	plan := provenPlan(machineID)
	plan.Name = types.StringNull()
	plan.Labels, _ = types.MapValueFrom(context.Background(), types.StringType,
		map[string]string{"team": "infra"})
	plan.Tags, _ = types.ListValueFrom(context.Background(), types.StringType, []string{"ci"})
	got, diags := runProvenCreateClient(t, rec, plan)
	if diags.hasError() {
		t.Fatalf("create: %v", diags.diags)
	}
	if len(rec.created) == 0 {
		t.Fatal("no helper create was seen")
	}
	for _, cr := range rec.created {
		name := ""
		if cr.Name != nil {
			name = *cr.Name
		}
		if strings.HasPrefix(name, "-pc-") {
			t.Errorf("helper name %q builds on nothing: the default base is missing", name)
		}
		if !strings.Contains(name, "proven-change") {
			t.Errorf("helper name %q does not build on the default base", name)
		}
		if cr.Labels["team"] != "infra" {
			t.Errorf("helper %q labels %v hold no team=infra from the configuration", name, cr.Labels)
		}
		if cr.Labels["proven-change"] == "" {
			t.Errorf("helper %q labels %v hold no proven-change marker", name, cr.Labels)
		}
		if len(cr.Tags) != 1 || cr.Tags[0] != "ci" {
			t.Errorf("helper %q tags %v hold no ci from the configuration", name, cr.Tags)
		}
	}
	// The proof still stands.
	if got.Status.ValueString() != provenStatusProven {
		t.Errorf("status = %q, want proven", got.Status.ValueString())
	}
	// And the state's own labels/tags stay what the plan asked for.
	if got.Labels.IsNull() || got.Tags.IsNull() {
		t.Error("the state lost the configured labels or tags")
	}
}

// describedRecorder records the Described of every object the resource
// creates, passing everything through to the wrapped client.
type describedRecorder struct {
	client.Client
	created []client.Described
}

func (c *describedRecorder) CapturePoint(ctx context.Context, machineID string, d client.Described) (*client.Point, error) {
	c.created = append(c.created, d)
	return c.Client.CapturePoint(ctx, machineID, d)
}

func (c *describedRecorder) CreateDisk(ctx context.Context, src client.DiskSource, d client.Described) (*client.Disk, error) {
	c.created = append(c.created, d)
	return c.Client.CreateDisk(ctx, src, d)
}

func (c *describedRecorder) CreateMachine(ctx context.Context, spec client.MachineSpec, wait bool) (*client.Machine, error) {
	c.created = append(c.created, spec.Described)
	return c.Client.CreateMachine(ctx, spec, wait)
}

// An agent that echoes its stdin (the task, then the credentials) and then
// fails must not leak the keys through the error's quoted output: the tail
// in the error is redacted.
func TestProvenAgentEchoingKeysFailsWithoutLeaking(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	const (
		llmKey = "sk-proven-echo-test-key"
		sshKey = "ssh-ed25519 AAAAECHOKEY"
	)
	f.handler = func(e *fakeExec) fakeExecAnswer {
		if strings.Contains(strings.Join(e.Command, " "), "change-artifacts") {
			// Echo the whole stdin back on stderr and die.
			return fakeExecAnswer{code: 2, stderr: e.Stdin}
		}
		return fakeExecAnswer{}
	}
	t.Setenv("VIRTAX_AGENT_LLM_KEY", llmKey)
	t.Setenv("VIRTAX_AGENT_SSH_KEY", sshKey)
	_, diags := runProvenCreate(t, c, provenPlan(machineID))
	if !diags.hasError() || !diags.errorNames("Agent run failed") {
		t.Fatalf("create diags = %v, want an Agent run failed error", diags.diags)
	}
	diagText := diagString(diags.diags)
	for _, secret := range []string{llmKey, sshKey} {
		if strings.Contains(diagText, secret) {
			t.Errorf("the error leaks the agent credential %q", secret)
		}
	}
	if !strings.Contains(diagText, "[redacted]") {
		t.Errorf("the error does not show the redaction marker: %s", diagText)
	}
	// Nothing is left over.
	if left := countMachines(f); left != 1 {
		t.Errorf("%d machines are left, want only production", left)
	}
}

// The output-tail redaction works on its own: both keys go, everything
// around them stays.
func TestRedactKeysRemovesBothCredentials(t *testing.T) {
	const llmKey, sshKey = "sk-redact-me", "SSH-REDACT-ME"
	got := redactKeys("before "+llmKey+" mid "+sshKey+" after", llmKey, sshKey)
	want := "before [redacted] mid [redacted] after"
	if got != want {
		t.Errorf("redactKeys = %q, want %q", got, want)
	}
	if redactKeys("clean output", llmKey, sshKey) != "clean output" {
		t.Error("redactKeys changed a clean output")
	}
}

// A failed create whose cleanup could not remove the helpers writes their
// ids into the state's leftover_* sets (a tainted state): the ids a warning
// alone names are lost to the next apply.
func TestProvenCreateRemovalFailureKeepsLeftoverIDsInState(t *testing.T) {
	f, c := newFakeCluster(t)
	machineID := seedProvenMachine(f)
	f.handler = func(e *fakeExec) fakeExecAnswer {
		if strings.Contains(strings.Join(e.Command, " "), "change-artifacts") {
			// The agent fails: the proof fails with helpers alive for the
			// cleanup to trip on.
			return fakeExecAnswer{code: 1, stderr: []byte("agent: no script this time")}
		}
		return fakeExecAnswer{}
	}
	// Make every removal fail (machines, disks, points), the way a cluster
	// that refuses removals would.
	stub := &failRemoveClient{Client: c}
	got, diags := runProvenCreateClient(t, stub, provenPlan(machineID))
	if !diags.hasError() || !diags.errorNames("Agent run failed") {
		t.Fatalf("create diags = %v, want an Agent run failed error", diags.diags)
	}
	if !strings.Contains(diagString(diags.diags), "Cleanup incomplete") {
		t.Fatalf("create diags carry no Cleanup incomplete warning: %v", diags.diags)
	}
	// The state is out tainted: the leftover ids are in it.
	var readDiags diag.Diagnostics
	leftForks := stringsOfSet(context.Background(), got.LeftoverForks, &readDiags)
	leftDisks := stringsOfSet(context.Background(), got.LeftoverDisks, &readDiags)
	leftPoints := stringsOfSet(context.Background(), got.LeftoverPoints, &readDiags)
	if readDiags.HasError() {
		t.Fatalf("reading the leftover sets back: %v", readDiags)
	}
	if len(leftForks) == 0 || len(leftDisks) == 0 || len(leftPoints) == 0 {
		t.Fatalf("leftover sets hold forks=%v disks=%v points=%v, want the helpers' ids in all three",
			leftForks, leftDisks, leftPoints)
	}
	for _, id := range append(append(append([]string{}, leftForks...), leftDisks...), leftPoints...) {
		if !strings.HasPrefix(id, "mch_") && !strings.HasPrefix(id, "dsk_") && !strings.HasPrefix(id, "pnt_") {
			t.Errorf("leftover id %q is not a cluster id", id)
		}
	}
	// The next apply (here: destroy) retries them: with removals working
	// again, the leftovers go.
	if diags := runProvenDelete(t, c, got); diags.HasError() {
		t.Fatalf("destroy of the tainted state: %v", diags)
	}
}

// failRemoveClient refuses every removal, the way an unhappy cluster would,
// while everything else goes to the wrapped client.
type failRemoveClient struct {
	client.Client
}

func (c *failRemoveClient) RemoveMachine(ctx context.Context, id string) error {
	return fmt.Errorf("removal refused by the test")
}

func (c *failRemoveClient) RemoveDisk(ctx context.Context, id string) error {
	return fmt.Errorf("removal refused by the test")
}

func (c *failRemoveClient) RemovePoint(ctx context.Context, id string) error {
	return fmt.Errorf("removal refused by the test")
}

// A leftover disk without any fork (its removal once failed while the fork
// went, or the state's sets lost an order to pair by) is still removed: no
// disk is orphaned forever, and no fork loses its boot disk to a wrong
// index pairing.
func TestProvenCleanupRemovesLeftoverDiskWithoutFork(t *testing.T) {
	f, c := newFakeCluster(t)
	_ = c
	machineID := seedProvenMachine(f)
	// Seed the leftovers of an earlier apply: one stopped fork, its disk,
	// one disk with no fork at all, and one point.
	f.mu.Lock()
	f.seq++
	forkID := fmt.Sprintf("mch_%020x", f.seq)
	f.machines[forkID] = &clusterpb.Placed{Id: forkID, Phase: machinepb.Phase_PHASE_STOPPED, Wanted: machinepb.Phase_PHASE_STOPPED}
	f.seq++
	forkDiskID := fmt.Sprintf("dsk_%020x", f.seq)
	f.disks[forkDiskID] = &machinepb.Disk{Id: forkDiskID, Ready: true}
	f.seq++
	lonelyDiskID := fmt.Sprintf("dsk_%020x", f.seq)
	f.disks[lonelyDiskID] = &machinepb.Disk{Id: lonelyDiskID, Ready: true}
	f.seq++
	pointID := fmt.Sprintf("pnt_%020x", f.seq)
	f.points[pointID] = &machinepb.Point{Id: pointID, Of: machineID}
	f.mu.Unlock()

	r := &provenChangeResource{}
	configure(t, r, c)
	// The disk sets in both orders, the fork's id unpaired with either:
	// removal goes by kind, not by index.
	for _, disks := range [][]string{{forkDiskID, lonelyDiskID}, {lonelyDiskID, forkDiskID}} {
		rec := &provenPrivate{ForkIDs: []string{forkID}, DiskIDs: disks, PointIDs: []string{pointID}}
		if err := r.cleanupRemoves(context.Background(), rec); err != nil {
			t.Fatalf("cleanupRemoves: %v", err)
		}
		if len(rec.ForkIDs) != 0 || len(rec.DiskIDs) != 0 || len(rec.PointIDs) != 0 {
			t.Fatalf("cleanup left forks=%v disks=%v points=%v, want all removed", rec.ForkIDs, rec.DiskIDs, rec.PointIDs)
		}
		f.mu.Lock()
		_, forkGone := f.machines[forkID]
		_, forkDiskGone := f.disks[forkDiskID]
		_, lonelyGone := f.disks[lonelyDiskID]
		_, pointGone := f.points[pointID]
		f.mu.Unlock()
		if forkGone || forkDiskGone || lonelyGone || pointGone {
			t.Fatalf("an object survived the cleanup: fork=%v forkDisk=%v lonelyDisk=%v point=%v",
				forkGone, forkDiskGone, lonelyGone, pointGone)
		}
		// Re-seed for the second order.
		f.mu.Lock()
		f.machines[forkID] = &clusterpb.Placed{Id: forkID, Phase: machinepb.Phase_PHASE_STOPPED, Wanted: machinepb.Phase_PHASE_STOPPED}
		f.disks[forkDiskID] = &machinepb.Disk{Id: forkDiskID, Ready: true}
		f.disks[lonelyDiskID] = &machinepb.Disk{Id: lonelyDiskID, Ready: true}
		f.points[pointID] = &machinepb.Point{Id: pointID, Of: machineID}
		f.mu.Unlock()
	}
}
