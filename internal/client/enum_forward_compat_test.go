package client

import (
	"strings"
	"testing"

	"google.golang.org/protobuf/reflect/protoreflect"

	clusterpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/clusterpb"
	machinepb "github.com/munirlv1/terraform-provider-virtax/internal/gen/machinepb"
)

// A cluster newer than this provider can report enum values the vendored
// protos do not define. Every translation must fail closed: either an
// explicit unknown(N) sentinel that no comparison to an old value matches,
// or a read error — never the old default (stopped, http, tcp, oci, allow).
// These tests feed out-of-list numbers (here 4, beyond every defined value)
// and the numbers just outside each enum's known set.

const outOfListPhase = machinepb.Phase(4)

func TestPhaseNameUnknown(t *testing.T) {
	if got := phaseName(outOfListPhase); got != "unknown(4)" {
		t.Fatalf("phaseName(4) = %q, want unknown(4)", got)
	}
	if got := phaseName(machinepb.Phase_PHASE_STOPPED); got != "stopped" {
		t.Fatalf("phaseName(stopped) = %q, want stopped", got)
	}
	for _, p := range []machinepb.Phase{
		machinepb.Phase_PHASE_RUNNING, machinepb.Phase_PHASE_PAUSED, machinepb.Phase_PHASE_HIBERNATED,
	} {
		if IsUnknownEnum(phaseName(p)) {
			t.Errorf("phaseName(%d) reads as unknown, want a known phase", p)
		}
	}
}

func TestKindNameUnknown(t *testing.T) {
	if got := kindName(machinepb.Kind(4)); got != "unknown(4)" {
		t.Fatalf("kindName(4) = %q, want unknown(4)", got)
	}
	if IsUnknownEnum(kindName(machinepb.Kind_KIND_OCI)) || IsUnknownEnum(kindName(machinepb.Kind_KIND_EFI)) {
		t.Fatal("a known kind reads as unknown")
	}
}

func TestArchitectureNameUnknown(t *testing.T) {
	if got := architectureName(nil); got != "" {
		t.Fatalf("architectureName(nil) = %q, want empty (no architecture held)", got)
	}
	arch := machinepb.Architecture(4)
	if got := architectureName(&arch); got != "unknown(4)" {
		t.Fatalf("architectureName(4) = %q, want unknown(4)", got)
	}
	x86 := machinepb.Architecture_ARCHITECTURE_X86_64
	arm := machinepb.Architecture_ARCHITECTURE_ARM64
	if IsUnknownEnum(architectureName(&x86)) || IsUnknownEnum(architectureName(&arm)) {
		t.Fatal("a known architecture reads as unknown")
	}
}

func TestToHostModeUnknown(t *testing.T) {
	h := toHost(&clusterpb.Host{Mode: clusterpb.Mode(4)})
	if h.Mode != "unknown(4)" {
		t.Fatalf("host mode = %q, want unknown(4)", h.Mode)
	}
	for mode, want := range map[clusterpb.Mode]string{
		clusterpb.Mode_MODE_HTTP: "http", clusterpb.Mode_MODE_TLS: "tls", clusterpb.Mode_MODE_PASS: "pass",
	} {
		if got := toHost(&clusterpb.Host{Mode: mode}).Mode; got != want {
			t.Errorf("host mode %d = %q, want %q", mode, got, want)
		}
	}
}

func TestToPortProtocolUnknown(t *testing.T) {
	p := toPort(&clusterpb.PublicPort{Protocol: clusterpb.Protocol(4)})
	if p.Protocol != "unknown(4)" {
		t.Fatalf("port protocol = %q, want unknown(4)", p.Protocol)
	}
	if got := toPort(&clusterpb.PublicPort{Protocol: clusterpb.Protocol_PROTOCOL_TCP}).Protocol; got != "tcp" {
		t.Errorf("tcp port protocol = %q", got)
	}
	if got := toPort(&clusterpb.PublicPort{Protocol: clusterpb.Protocol_PROTOCOL_UDP}).Protocol; got != "udp" {
		t.Errorf("udp port protocol = %q", got)
	}
}

func TestToDiskArchitectureUnknown(t *testing.T) {
	d := toDisk(&machinepb.Disk{Architecture: machinepb.Architecture(4).Enum()})
	if d.Architecture != "unknown(4)" {
		t.Fatalf("disk architecture = %q, want unknown(4)", d.Architecture)
	}
	// An absent architecture stays empty: a disk made empty or from a URL
	// holds none, and before rules 8 an image disk held none either.
	if got := toDisk(&machinepb.Disk{}).Architecture; got != "" {
		t.Fatalf("unset disk architecture = %q, want empty", got)
	}
}

func TestToPointKindUnknown(t *testing.T) {
	p, err := toPoint(&machinepb.Point{Shape: &machinepb.Shape{Kind: machinepb.Kind(4)}})
	if err != nil {
		t.Fatalf("toPoint: %v", err)
	}
	if p.Kind != "unknown(4)" {
		t.Fatalf("point kind = %q, want unknown(4)", p.Kind)
	}
	p, err = toPoint(&machinepb.Point{Shape: &machinepb.Shape{Kind: machinepb.Kind_KIND_OCI}})
	if err != nil {
		t.Fatalf("toPoint: %v", err)
	}
	if p.Kind != "oci" {
		t.Errorf("oci point kind = %q", p.Kind)
	}
}

// A machine whose phase the provider cannot name fails the read: nothing may
// act on an unknown phase (start, stop, resume, wake all key off it).
func TestToMachineUnknownPhaseFails(t *testing.T) {
	_, err := toMachine(&clusterpb.Placed{Phase: machinepb.Phase(4), Wanted: machinepb.Phase_PHASE_STOPPED})
	if err == nil || !strings.Contains(err.Error(), "unknown(4)") {
		t.Fatalf("unknown phase = %v, want an error naming it", err)
	}
	_, err = toMachine(&clusterpb.Placed{Phase: machinepb.Phase_PHASE_STOPPED, Wanted: machinepb.Phase(7)})
	if err == nil || !strings.Contains(err.Error(), "unknown(7)") {
		t.Fatalf("unknown wanted phase = %v, want an error naming it", err)
	}
	// Every known phase still maps.
	for _, ph := range []machinepb.Phase{
		machinepb.Phase_PHASE_STOPPED, machinepb.Phase_PHASE_RUNNING,
		machinepb.Phase_PHASE_PAUSED, machinepb.Phase_PHASE_HIBERNATED,
	} {
		if _, err := toMachine(&clusterpb.Placed{Phase: ph, Wanted: ph}); err != nil {
			t.Errorf("phase %d: %v", ph, err)
		}
	}
}

// An unknown rule action or protocol fails the read instead of reading as
// allow or tcp: an update would send that guessed rule back and overwrite
// the cluster's policy.
func TestEgressFromProtoUnknownActionAndProtocol(t *testing.T) {
	if _, err := egressFromProto(&machinepb.Egress{Egress: &machinepb.Egress_Rules{Rules: &machinepb.Rules{
		Rules: []*machinepb.Rule{{Action: machinepb.Rule_Action(4), To: "0.0.0.0/0"}},
	}}}, "net0"); err == nil || !strings.Contains(err.Error(), "unknown action 4") {
		t.Fatalf("unknown action = %v, want an error", err)
	}
	if _, err := egressFromProto(&machinepb.Egress{Egress: &machinepb.Egress_Rules{Rules: &machinepb.Rules{
		Rules: []*machinepb.Rule{{Action: machinepb.Rule_ACTION_ALLOW, To: "0.0.0.0/0",
			Protocol: machinepb.Rule_Protocol(4).Enum()}},
	}}}, "net0"); err == nil || !strings.Contains(err.Error(), "unknown protocol 4") {
		t.Fatalf("unknown protocol = %v, want an error", err)
	}
	// One bad rule fails the whole policy, so the mapped list never holds
	// fewer rules than the cluster does.
	if _, err := egressFromProto(&machinepb.Egress{Egress: &machinepb.Egress_Rules{Rules: &machinepb.Rules{
		Rules: []*machinepb.Rule{
			{Action: machinepb.Rule_ACTION_ALLOW, To: "0.0.0.0/0"},
			{Action: machinepb.Rule_Action(9), To: "10.0.0.0/8"},
		},
	}}}, "net0"); err == nil || !strings.Contains(err.Error(), "rule 1") {
		t.Fatalf("second rule unknown = %v, want an error naming rule 1", err)
	}
}

// A future oneof variant leaves wire bytes in the message's unknown fields
// while leaving the oneof unset — exactly where the legacy Egress::Unsaid
// leaves nothing. The two must not read the same: Unsaid is nil (nothing
// out), a future variant is a read error, so an update cannot overwrite a
// policy the provider would otherwise have called deny-all.
func TestEgressFromProtoUnknownVariant(t *testing.T) {
	// Unsaid: egress present, oneof unset, no unknown fields.
	unsaid := &machinepb.Egress{}
	if got, err := egressFromProto(unsaid, "net0"); err != nil || got != nil {
		t.Fatalf("unsaid = %+v, %v, want nil, nil", got, err)
	}
	// The same message carrying a future variant's bytes (field 3, varint)
	// must fail the read.
	future := &machinepb.Egress{}
	future.ProtoReflect().SetUnknown(protoreflect.RawFields{0x18, 0x01}) // field 3, value 1
	if _, err := egressFromProto(future, "net0"); err == nil || !strings.Contains(err.Error(), "does not know") {
		t.Fatalf("future variant = %v, want an error", err)
	}
	// Everything and rules still map.
	if got, err := egressFromProto(&machinepb.Egress{Egress: &machinepb.Egress_Everything{Everything: true}}, "net0"); err != nil ||
		got == nil || got.Everything == nil || !*got.Everything {
		t.Fatalf("everything = %+v, %v", got, err)
	}
}

// A port entry of a kind the protos do not define (a newer cluster leaves
// its wire bytes in unknown fields and the oneof unset) fails the read:
// a port that silently dropped out of the mapped rules would let an update
// overwrite the policy without it.
func TestEgressFromProtoUnknownPortVariant(t *testing.T) {
	future := &machinepb.PortOrRange{}
	future.ProtoReflect().SetUnknown(protoreflect.RawFields{0x18, 0x01}) // field 3, value 1
	if _, err := egressFromProto(&machinepb.Egress{Egress: &machinepb.Egress_Rules{Rules: &machinepb.Rules{
		Rules: []*machinepb.Rule{{Action: machinepb.Rule_ACTION_ALLOW, To: "0.0.0.0/0",
			Ports: []*machinepb.PortOrRange{{PortOrRange: &machinepb.PortOrRange_Port{Port: 443}}, future}},
		}}}}, "net0"); err == nil || !strings.Contains(err.Error(), "port entry") {
		t.Fatalf("unknown port variant = %v, want an error naming the port entry", err)
	}
	// A rule with no ports at all still maps.
	got, err := egressFromProto(&machinepb.Egress{Egress: &machinepb.Egress_Rules{Rules: &machinepb.Rules{
		Rules: []*machinepb.Rule{{Action: machinepb.Rule_ACTION_ALLOW, To: "0.0.0.0/0"}},
	}}}, "net0")
	if err != nil || len(got.Rules) != 1 || len(got.Rules[0].Ports) != 0 {
		t.Fatalf("portless rule = %+v, %v", got, err)
	}
}

// A machine whose net device holds an unreadable egress policy fails the
// whole machine read, so no plan or update runs against a policy the
// provider would have read as deny-all.
func TestToMachineUnreadableEgressFails(t *testing.T) {
	future := &machinepb.Egress{}
	future.ProtoReflect().SetUnknown(protoreflect.RawFields{0x18, 0x01})
	_, err := toMachine(&clusterpb.Placed{Shape: &machinepb.Shape{Devices: []*machinepb.Device{
		{Kind: &machinepb.Device_Net{Net: &machinepb.NetDevice{Name: "net0", Egress: future}}},
	}}})
	if err == nil || !strings.Contains(err.Error(), "net0") {
		t.Fatalf("unreadable egress = %v, want an error naming the device", err)
	}
}

// The sentinel is never equal to a known value, so downstream comparisons
// (phaseChange, public_port create, host create) refuse it instead of
// acting on it.
func TestUnknownEnumSentinelIsDistinct(t *testing.T) {
	if IsUnknownEnum("stopped") || IsUnknownEnum("http") || IsUnknownEnum("tcp") || IsUnknownEnum("allow") || IsUnknownEnum("") {
		t.Fatal("a known value reads as the unknown sentinel")
	}
	for _, s := range []string{"unknown(0)", "unknown(4)", "unknown(-1)"} {
		if !IsUnknownEnum(s) {
			t.Errorf("%q does not read as the unknown sentinel", s)
		}
	}
}
