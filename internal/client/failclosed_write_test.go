package client

import (
	"strings"
	"testing"

	clusterpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/clusterpb"
	machinepb "github.com/munirlv1/terraform-provider-virtax/internal/gen/machinepb"
)

// The write path fails closed like the read path: a rule the client cannot
// translate must stop the call, not go out as ALLOW (the proto's zero) or
// with a port silently dropped.
func TestEgressToProtoUnknownActionFails(t *testing.T) {
	_, err := egressToProto(&Egress{Rules: []EgressRule{
		{Action: "permit", To: "0.0.0.0/0", Protocol: "tcp"},
	}})
	if err == nil || !strings.Contains(err.Error(), `unknown action "permit"`) {
		t.Fatalf("unknown action = %v, want an error", err)
	}
}

func TestEgressToProtoUnknownProtocolFails(t *testing.T) {
	_, err := egressToProto(&Egress{Rules: []EgressRule{
		{Action: "allow", To: "0.0.0.0/0", Protocol: "sctp"},
	}})
	if err == nil || !strings.Contains(err.Error(), `unknown protocol "sctp"`) {
		t.Fatalf("unknown protocol = %v, want an error", err)
	}
}

func TestEgressToProtoPortlessEntryFails(t *testing.T) {
	_, err := egressToProto(&Egress{Rules: []EgressRule{
		{Action: "allow", To: "0.0.0.0/0", Protocol: "tcp", Ports: []PortOrRange{{}}},
	}})
	if err == nil || !strings.Contains(err.Error(), "names no port") {
		t.Fatalf("portless entry = %v, want an error", err)
	}
}

func TestEgressToProtoValidFormsStillMap(t *testing.T) {
	out, err := egressToProto(&Egress{Rules: []EgressRule{
		{Action: "deny", To: "10.0.0.0/8", Ports: []PortOrRange{{Port: 8080}, {From: 1000, To: 2000, IsSpan: true}}},
		{Action: "allow", To: "0.0.0.0/0"}, // no protocol: every protocol
	}})
	if err != nil {
		t.Fatalf("egressToProto: %v", err)
	}
	if out == nil || out.GetRules() == nil || len(out.GetRules().GetRules()) != 2 {
		t.Fatalf("rules = %+v, want 2 rules", out)
	}
	first := out.GetRules().GetRules()[0]
	if first.GetAction() != machinepb.Rule_ACTION_DENY {
		t.Errorf("first action = %v, want deny", first.GetAction())
	}
	if len(first.GetPorts()) != 2 || first.GetPorts()[0].GetPort() != 8080 ||
		first.GetPorts()[1].GetPorts().GetFrom() != 1000 || first.GetPorts()[1].GetPorts().GetTo() != 2000 {
		t.Errorf("first ports = %+v, want 8080 and 1000-2000", first.GetPorts())
	}
	second := out.GetRules().GetRules()[1]
	if second.GetAction() != machinepb.Rule_ACTION_ALLOW || second.Protocol != nil {
		t.Errorf("second rule = %+v, want allow with no protocol", second)
	}
	if _, err := egressToProto(nil); err != nil {
		t.Errorf("nil egress = %v, want nil, nil", err)
	}
}

// An env value of a kind the protos do not define fails the read: dropping
// the entry would plan an update that overwrites the machine's real env.
func TestInsideFromProtoUnknownEnvValueFails(t *testing.T) {
	future := &machinepb.EnvValue{}
	future.ProtoReflect().SetUnknown([]byte{0x18, 0x01}) // field 3, varint
	_, err := insideFromProto(&machinepb.Inside{Environment: &machinepb.Environment{
		Env: map[string]*machinepb.EnvValue{"TOKEN": future},
	}})
	if err == nil || !strings.Contains(err.Error(), "TOKEN") {
		t.Fatalf("unknown env value = %v, want an error naming the variable", err)
	}
	// nil Inside still means an efi machine's empty inside.
	if got, err := insideFromProto(nil); err != nil || got != nil {
		t.Fatalf("nil inside = %+v, %v, want nil, nil", got, err)
	}
}

// A machine or point carrying such an env value fails its whole read.
func TestToMachineUnreadableEnvFails(t *testing.T) {
	future := &machinepb.EnvValue{}
	future.ProtoReflect().SetUnknown([]byte{0x18, 0x01})
	_, err := toMachine(&clusterpb.Placed{Id: "mch_1", Inside: &machinepb.Inside{Environment: &machinepb.Environment{
		Env: map[string]*machinepb.EnvValue{"TOKEN": future},
	}}})
	if err == nil || !strings.Contains(err.Error(), "TOKEN") {
		t.Fatalf("unreadable env = %v, want an error", err)
	}
	_, err = toPoint(&machinepb.Point{Id: "pnt_1", Inside: &machinepb.Inside{Environment: &machinepb.Environment{
		Env: map[string]*machinepb.EnvValue{"TOKEN": future},
	}}})
	if err == nil || !strings.Contains(err.Error(), "TOKEN") {
		t.Fatalf("unreadable point env = %v, want an error", err)
	}
}

// A secret-file mode the client cannot parse stops the write instead of
// mounting the file with the cluster's default permissions.
func TestMachineEnvironmentInvalidModeFails(t *testing.T) {
	_, err := MachineEnvironment{Files: []SecretFile{{
		Path: "/run/k", Secret: SecretRef{Store: "s", Name: "k"}, Mode: "rw-r--r--",
	}}}.toProto()
	if err == nil || !strings.Contains(err.Error(), "not octal") {
		t.Fatalf("invalid mode = %v, want an error", err)
	}
	// A valid mode still maps.
	out, err := MachineEnvironment{Files: []SecretFile{{
		Path: "/run/k", Secret: SecretRef{Store: "s", Name: "k"}, Mode: "0400",
	}}}.toProto()
	if err != nil || out.Files[0].GetMode() != 0o400 {
		t.Fatalf("valid mode = %+v, %v, want 0400", out, err)
	}
}
