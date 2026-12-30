package client

import (
	"testing"

	machinepb "github.com/munirlv1/terraform-provider-virtax/internal/gen/machinepb"
)

func TestEnvironmentRoundTrip(t *testing.T) {
	in := MachineEnvironment{
		Env: map[string]EnvValue{
			"PLAIN": {Value: "x"},
			"DB":    {Secret: &SecretRef{Store: "sto_1", Name: "DB"}},
		},
		EnvFrom: []string{"sto_2"},
		Files: []SecretFile{
			{Path: "/run/secrets/k", Secret: SecretRef{Store: "sto_1", Name: "K"}, Mode: "0400", User: "nginx"},
		},
	}
	envProto, err := in.toProto()
	if err != nil {
		t.Fatalf("toProto: %v", err)
	}
	out, err := insideFromProto(&machinepb.Inside{Environment: envProto})
	if err != nil {
		t.Fatalf("insideFromProto: %v", err)
	}
	if out.Env["PLAIN"].Value != "x" {
		t.Errorf("plain env = %q, want x", out.Env["PLAIN"].Value)
	}
	if s := out.Env["DB"].Secret; s == nil || s.Store != "sto_1" || s.Name != "DB" {
		t.Errorf("secret env = %+v, want sto_1/DB", out.Env["DB"].Secret)
	}
	if len(out.EnvFrom) != 1 || out.EnvFrom[0] != "sto_2" {
		t.Errorf("env_from = %v, want [sto_2]", out.EnvFrom)
	}
	if len(out.Files) != 1 || out.Files[0].Path != "/run/secrets/k" || out.Files[0].Mode != "0400" ||
		out.Files[0].User != "nginx" || out.Files[0].Secret.Name != "K" {
		t.Errorf("file = %+v, want /run/secrets/k mode 0400 user nginx K", out.Files)
	}
}

func TestSizeWithMost(t *testing.T) {
	// No ceiling given: no Most on the size.
	if s := sizeWithMost(MachineSpec{CPUs: 1, MemoryBytes: 1 << 30}); s.GetMost() != nil {
		t.Errorf("most = %v, want nil", s.GetMost())
	}
	// A larger ceiling is sent as Most.
	s := sizeWithMost(MachineSpec{CPUs: 1, MemoryBytes: 1 << 30, MaxCPUs: 4, MaxMemory: 8 << 30})
	if m := s.GetMost(); m == nil || m.GetCpus() != 4 || m.GetMemory() != 8<<30 {
		t.Errorf("most = %+v, want 4 / 8GiB", m)
	}
}
