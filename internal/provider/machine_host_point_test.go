package provider

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

// M3: a fork boots at the point's size. Its plan carries that size; the API
// reports it, state takes it, and keepStateUnlessConfigured keeps an unset
// cpus/memory there instead of planning the schema default.
func TestForkKeepsPointSize(t *testing.T) {
	api := &client.Machine{ID: "mch_1", Phase: "running", CPUs: 4, MemoryBytes: 8 << 30}
	// The plan may still carry the schema default: state follows the API.
	planned := &machineModel{PointID: types.StringValue("pnt_1"), CPUs: types.Int64Value(1), MemoryBytes: types.Int64Value(1 << 30)}
	if got := machineState(context.Background(), api, planned, nil); got.CPUs.ValueInt64() != 4 || got.MemoryBytes.ValueInt64() != 8<<30 {
		t.Fatalf("fork state = %d / %d, want the API's 4 / 8GiB", got.CPUs.ValueInt64(), got.MemoryBytes.ValueInt64())
	}
	// A plain machine reads the API's size so an out-of-band resize shows.
	plain := &machineModel{CPUs: types.Int64Value(1), MemoryBytes: types.Int64Value(1 << 30)}
	if got := machineState(context.Background(), api, plain, nil); got.CPUs.ValueInt64() != 4 || got.MemoryBytes.ValueInt64() != 8<<30 {
		t.Fatalf("plain state = %d / %d, want the API's 4 / 8GiB", got.CPUs.ValueInt64(), got.MemoryBytes.ValueInt64())
	}
}

// m8: Running and NetworkID follow the API, not whatever the state said.
func TestMachineStateRunningAndNetworkFromAPI(t *testing.T) {
	prior := &machineModel{Running: types.BoolValue(true), NetworkID: types.StringValue("net_old")}
	got := machineState(context.Background(), &client.Machine{ID: "mch_1", Phase: "stopped", NetworkID: "net_new"}, prior, nil)
	if got.Running.ValueBool() || got.NetworkID.ValueString() != "net_new" {
		t.Fatalf("state = running %v network %q, want the API's stopped / net_new", got.Running.ValueBool(), got.NetworkID.ValueString())
	}
}

// Section 2.3: an explicitly empty configured value is kept when the API
// reports none, so it does not plan a replacement on every apply.
func TestInsideKeepsConfiguredEmptyUser(t *testing.T) {
	ctx := context.Background()
	fileType := map[string]attr.Type{"path": types.StringType, "secret": types.StringType, "mode": types.StringType, "user": types.StringType}
	prior := &machineModel{SecretFiles: types.ListValueMust(types.ObjectType{AttrTypes: fileType}, []attr.Value{
		types.ObjectValueMust(fileType, map[string]attr.Value{
			"path": types.StringValue("/run/secrets/k"), "secret": types.StringValue("sto_1/K"),
			"mode": types.StringNull(), "user": types.StringValue(""),
		}),
	})}
	var out machineModel
	insideInto(ctx, &out, &client.Inside{Files: []client.SecretFile{{
		Path: "/run/secrets/k", Secret: client.SecretRef{Store: "sto_1", Name: "K"},
	}}}, nil, prior)
	file := out.SecretFiles.Elements()[0].(types.Object).Attributes()
	if user := file["user"].(types.String); user.IsNull() || user.ValueString() != "" {
		t.Fatalf("user = %v, want the configured empty string", user)
	}
}

// Section 2.1: the cluster resizes a running machine only, so a size change
// on a stopped, paused or hibernated machine has to bring it up first.
func TestPhaseChange(t *testing.T) {
	tests := []struct {
		name    string
		running bool
		machine *client.Machine
		resize  bool
		want    string
	}{
		{"stopped resize starts", false, &client.Machine{Phase: "stopped", WantedPhase: "stopped"}, true, "start"},
		{"paused resize resumes", false, &client.Machine{Phase: "paused", WantedPhase: "paused"}, true, "resume"},
		{"hibernated resize wakes", false, &client.Machine{Phase: "hibernated", WantedPhase: "hibernated"}, true, "wake"},
		{"stopped stays stopped", false, &client.Machine{Phase: "stopped", WantedPhase: "stopped"}, false, ""},
		{"running plan starts a stopped machine", true, &client.Machine{Phase: "stopped", WantedPhase: "stopped"}, false, "start"},
		{"paused plan resumes", true, &client.Machine{Phase: "paused", WantedPhase: "paused"}, false, "resume"},
		{"hibernated plan wakes", true, &client.Machine{Phase: "hibernated", WantedPhase: "hibernated"}, false, "wake"},
		{"a starting machine is only waited for", true, &client.Machine{Phase: "stopped", WantedPhase: "running"}, false, ""},
		{"a stopping machine is only waited for", false, &client.Machine{Phase: "running", WantedPhase: "stopped"}, false, ""},
		{"a settled starting machine is resized then stopped", false, &client.Machine{Phase: "running", WantedPhase: "running"}, false, "stop"},
		{"a settled stopping machine is started", true, &client.Machine{Phase: "stopped", WantedPhase: "stopped"}, false, "start"},
		{"stop plan stops a running machine", false, &client.Machine{Phase: "running", WantedPhase: "running"}, false, "stop"},
	}
	for _, tt := range tests {
		if got := phaseChange(tt.running, tt.machine, tt.resize); got != tt.want {
			t.Errorf("%s: phaseChange = %q, want %q", tt.name, got, tt.want)
		}
	}
}

// Section 2.3: a machine still moving to its wanted phase refuses another
// move or a resize, so Update waits for the phase it is wanted in first. The
// two windows the review reproduced are a starting machine with a plan that
// wants it stopped, and a stopping machine with a plan that wants it running.
func TestPhaseSettled(t *testing.T) {
	tests := []struct {
		name string
		m    *client.Machine
		want bool
	}{
		{"running machine", &client.Machine{Phase: "running", WantedPhase: "running"}, true},
		{"stopped machine", &client.Machine{Phase: "stopped", WantedPhase: "stopped"}, true},
		{"starting machine", &client.Machine{Phase: "stopped", WantedPhase: "running"}, false},
		{"stopping machine", &client.Machine{Phase: "running", WantedPhase: "stopped"}, false},
		{"resuming machine", &client.Machine{Phase: "paused", WantedPhase: "running"}, false},
		{"waking machine", &client.Machine{Phase: "hibernated", WantedPhase: "running"}, false},
		{"hibernating machine", &client.Machine{Phase: "running", WantedPhase: "hibernated"}, false},
		{"cluster that says no wanted phase", &client.Machine{Phase: "running"}, true},
	}
	for _, tt := range tests {
		if got := phaseSettled(tt.m); got != tt.want {
			t.Errorf("%s: phaseSettled = %v, want %v", tt.name, got, tt.want)
		}
	}
}

// M4: a read reports the inside the cluster has, and an import (no prior
// state) maps it without the boot image's own command, args and variables.
func TestMachineStateInside(t *testing.T) {
	ctx := context.Background()
	inside := &client.Inside{
		Command: []string{"/docker-entrypoint.sh"},
		Args:    []string{"nginx", "-g", "daemon off;"},
		Env: map[string]client.EnvValue{
			"PATH":          {Value: "/usr/bin"},
			"NGINX_VERSION": {Value: "9.9.9"},
			"DB":            {Secret: &client.SecretRef{Store: "sto_1", Name: "DB"}},
		},
		EnvFrom: []string{"sto_2"},
		Files: []client.SecretFile{{
			Path: "/run/secrets/k", Secret: client.SecretRef{Store: "sto_1", Name: "K"},
			Mode: "0400", User: "nginx",
		}},
	}
	says := &client.ImageSays{
		Command: []string{"/docker-entrypoint.sh"},
		Args:    []string{"nginx", "-g", "daemon off;"},
		Env:     map[string]string{"PATH": "/usr/bin", "NGINX_VERSION": "1.29.8"},
	}
	api := &client.Machine{ID: "mch_1", Phase: "running", Inside: inside}
	got := machineState(ctx, api, nil, says)
	if !got.Command.IsNull() || !got.Args.IsNull() {
		t.Fatalf("image command/args = %v/%v, want null", got.Command, got.Args)
	}
	env := got.Env.Elements()
	if v := env["NGINX_VERSION"]; v == nil || v.(types.String).ValueString() != "9.9.9" {
		t.Fatalf("overridden image variable = %v, want 9.9.9", env["NGINX_VERSION"])
	}
	if _, ok := env["PATH"]; ok {
		t.Fatal("the image's own PATH was kept as configured")
	}
	if v := got.EnvSecret.Elements()["DB"]; v == nil || v.(types.String).ValueString() != "sto_1/DB" {
		t.Fatalf("env_secret = %v, want sto_1/DB", got.EnvSecret)
	}
	if v := got.EnvFrom.Elements(); len(v) != 1 || v[0].(types.String).ValueString() != "sto_2" {
		t.Fatalf("env_from = %v, want [sto_2]", got.EnvFrom)
	}
	file := got.SecretFiles.Elements()[0].(types.Object).Attributes()
	if file["path"].(types.String).ValueString() != "/run/secrets/k" ||
		file["secret"].(types.String).ValueString() != "sto_1/K" ||
		file["mode"].(types.String).ValueString() != "0400" ||
		file["user"].(types.String).ValueString() != "nginx" {
		t.Fatalf("secret_files = %v, want path, secret, mode and user", file)
	}

	// A configured value that happens to equal the image's stays configured.
	prior := &machineModel{Command: types.ListValueMust(types.StringType,
		[]attr.Value{types.StringValue("/docker-entrypoint.sh")})}
	if got := machineState(ctx, api, prior, says); got.Command.IsNull() {
		t.Fatal("a configured command equal to the image's was dropped")
	}
}

// M1: egress is compared with what the cluster reports, not the old state.
func TestEgressChanged(t *testing.T) {
	deny := &client.Egress{Rules: []client.EgressRule{
		{Action: "deny", To: "0.0.0.0/0", Protocol: "tcp", Ports: []client.PortOrRange{{Port: 25}}},
	}}
	denyPlan := machineModel{
		EgressAll:   types.BoolValue(false),
		EgressRules: egressRuleList(t, rule("deny", "0.0.0.0/0", "tcp", []string{"25"})),
	}
	tests := []struct {
		name string
		plan machineModel
		api  *client.Machine
		want bool
	}{
		{"cluster already has the planned rules", denyPlan, &client.Machine{Egress: deny}, false},
		{"cluster lets everything out", denyPlan, &client.Machine{Egress: &client.Egress{Everything: boolPtr(true)}}, true},
		{"rules dropped, egress_all raised", machineModel{EgressAll: types.BoolValue(true), EgressRules: types.ListNull(egressRuleObjectType())}, &client.Machine{Egress: &client.Egress{Everything: boolPtr(true)}}, false},
		{"unknown plan is left to the cluster", machineModel{EgressAll: types.BoolUnknown()}, &client.Machine{Egress: deny}, false},
		{"an empty ports list is the API's no ports", machineModel{EgressAll: types.BoolValue(false),
			EgressRules: egressRuleList(t, rule("deny", "0.0.0.0/0", "icmp", []string{}))},
			&client.Machine{Egress: &client.Egress{Rules: []client.EgressRule{{Action: "deny", To: "0.0.0.0/0", Protocol: "icmp"}}}}, false},
		{"Unsaid machine can be given everything", machineModel{EgressAll: types.BoolValue(true), EgressRules: types.ListNull(egressRuleObjectType())}, &client.Machine{NetworkID: "net_1"}, true},
		{"Unsaid machine already lets nothing out", machineModel{EgressAll: types.BoolValue(false), EgressRules: types.ListNull(egressRuleObjectType())}, &client.Machine{NetworkID: "net_1"}, false},
	}
	for _, tt := range tests {
		if got := egressChanged(tt.plan, tt.api); got != tt.want {
			t.Errorf("%s: egressChanged = %v, want %v", tt.name, got, tt.want)
		}
	}
}

// M4: hostState reports a detached host as no machine; port is still the API's.
func TestHostState(t *testing.T) {
	prior := &hostModel{MachineID: types.StringValue("mch_1"), Port: types.Int64Value(80)}
	got := hostState(context.Background(), &client.Host{ID: "hst_1", Port: 8080}, prior)
	if !got.MachineID.IsNull() {
		t.Fatalf("MachineID = %v, want null: the API reports no machine", got.MachineID)
	}
	if got.Port.ValueInt64() != 8080 {
		t.Fatalf("Port = %d, want the API's 8080", got.Port.ValueInt64())
	}
	got = hostState(context.Background(), &client.Host{ID: "hst_1", MachineID: "mch_2", Port: 80}, prior)
	if got.MachineID.ValueString() != "mch_2" {
		t.Fatalf("MachineID = %v, want mch_2", got.MachineID)
	}
}

// G1: a port the API reports without a target is detached; state nulls only
// machine_id (so the detach shows) and keeps net/target_port, which the plan
// carries from the schema defaults.
func TestPublicPortStateDetached(t *testing.T) {
	prior := &publicPortModel{
		MachineID:  types.StringValue("mch_1"),
		Net:        types.StringValue("net0"),
		TargetPort: types.Int64Value(80),
	}
	got := publicPortState(context.Background(), &client.PublicPort{ID: "prt_1"}, prior)
	if !got.MachineID.IsNull() || got.Net.ValueString() != "net0" || got.TargetPort.ValueInt64() != 80 {
		t.Fatalf("detached port state = %v/%v/%v, want null/net0/80", got.MachineID, got.Net, got.TargetPort)
	}
	// An explicitly empty machine_id stays empty rather than turning null.
	prior.MachineID = types.StringValue("")
	got = publicPortState(context.Background(), &client.PublicPort{ID: "prt_1"}, prior)
	if got.MachineID.IsNull() || got.MachineID.ValueString() != "" {
		t.Fatalf("targetless port machine_id = %v, want an empty string", got.MachineID)
	}
	got = publicPortState(context.Background(), &client.PublicPort{
		ID: "prt_1", Target: &client.PortTarget{MachineID: "mch_2", Net: "net0", Port: 8080},
	}, prior)
	if got.MachineID.ValueString() != "mch_2" || got.TargetPort.ValueInt64() != 8080 {
		t.Fatalf("attached port state = %v/%v, want mch_2/8080", got.MachineID, got.TargetPort)
	}
}

// G2: an explicitly empty inside collection is absent from the API's answer;
// state keeps the configured empty value so the plan does not replace forever.
func TestInsideEmptyCollections(t *testing.T) {
	ctx := context.Background()
	emptyList := types.ListValueMust(types.StringType, []attr.Value{})
	emptyMap := types.MapValueMust(types.StringType, map[string]attr.Value{})
	prior := &machineModel{
		Command:     emptyList,
		Args:        emptyList,
		Env:         emptyMap,
		EnvSecret:   emptyMap,
		EnvFrom:     emptyList,
		SecretFiles: types.ListValueMust(secretFileObjectType(), []attr.Value{}),
	}
	// The boot image contributes a command; the configured empty one wins.
	inside := &client.Inside{Command: []string{"/docker-entrypoint.sh"}}
	says := &client.ImageSays{Command: []string{"/docker-entrypoint.sh"}}
	out := machineModel{}
	insideInto(ctx, &out, inside, says, prior)
	for name, list := range map[string]types.List{
		"command": out.Command, "args": out.Args, "env_from": out.EnvFrom, "secret_files": out.SecretFiles,
	} {
		if list.IsNull() || len(list.Elements()) != 0 {
			t.Fatalf("%s = %v, want an empty list", name, list)
		}
	}
	for name, m := range map[string]types.Map{"env": out.Env, "env_secret": out.EnvSecret} {
		if m.IsNull() || len(m.Elements()) != 0 {
			t.Fatalf("%s = %v, want an empty map", name, m)
		}
	}
	// A nil inside (no OCI image) keeps the explicit empties too.
	out = machineModel{}
	insideInto(ctx, &out, nil, nil, prior)
	if out.Env.IsNull() || len(out.Env.Elements()) != 0 {
		t.Fatalf("nil inside env = %v, want an empty map", out.Env)
	}
	// A non-empty prior that the API no longer reports reads as cleared, so
	// the out-of-band clear still shows as drift.
	prior.Env = types.MapValueMust(types.StringType, map[string]attr.Value{"A": types.StringValue("b")})
	out = machineModel{}
	insideInto(ctx, &out, nil, nil, prior)
	if !out.Env.IsNull() {
		t.Fatalf("cleared env = %v, want null", out.Env)
	}
}

// diskState keeps the immutable source (image/url/copy_of) across reads, and
// maps the API's lost worker to lost/lost_worker.
func TestDiskState(t *testing.T) {
	d := &client.Disk{ID: "dsk_1", SizeBytes: 42, Ready: true, Architecture: "x86_64"}
	prior := &diskModel{Image: types.StringValue("docker.io/library/nginx:1.29"), URL: types.StringNull(), CopyOf: types.StringNull()}
	got := diskState(context.Background(), d, prior)
	if got.Image.ValueString() != "docker.io/library/nginx:1.29" || got.SizeBytes.ValueInt64() != 42 ||
		!got.Ready.ValueBool() || got.Architecture.ValueString() != "x86_64" {
		t.Fatalf("disk state = %+v, want the prior image and the API's size/ready/architecture", got)
	}
	if got.Lost.ValueBool() || !got.LostWorker.IsNull() {
		t.Fatalf("healthy disk lost = %v, lost_worker = %v, want false and null", got.Lost, got.LostWorker)
	}
	fresh := diskState(context.Background(), d, nil)
	if !fresh.Image.IsNull() || !fresh.URL.IsNull() || !fresh.CopyOf.IsNull() {
		t.Fatalf("imported disk source = %v/%v/%v, want null", fresh.Image, fresh.URL, fresh.CopyOf)
	}

	lost := &client.Disk{ID: "dsk_2", Lost: "worker-0"}
	got = diskState(context.Background(), lost, nil)
	if !got.Lost.ValueBool() || got.LostWorker.ValueString() != "worker-0" {
		t.Fatalf("lost disk lost = %v, lost_worker = %v, want true and worker-0", got.Lost, got.LostWorker)
	}
}
