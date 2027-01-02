package provider

import (
	"context"
	"net"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"google.golang.org/grpc"

	clusterctlpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/control/clusterpb"
)

// startVersionFake serves the smallest cluster half Configure grounds on —
// the Version RPC — on a loopback port, with the given build. It returns the
// host:port address to point VIRTAX_API at.
func startVersionFake(t *testing.T, build string, rules uint32, raising bool) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the version fake: %s", err)
	}
	srv := grpc.NewServer()
	clusterctlpb.RegisterClusterServer(srv, &versionFake{build: build, rules: rules, raising: raising})
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return lis.Addr().String()
}

type versionFake struct {
	clusterctlpb.UnimplementedClusterServer
	build   string
	rules   uint32
	raising bool
}

func (v *versionFake) Version(ctx context.Context, req *clusterctlpb.VersionRequest) (*clusterctlpb.VersionAnswer, error) {
	ans := &clusterctlpb.VersionAnswer{Build: v.build, Rules: v.rules}
	if v.raising {
		ans.Raise = &clusterctlpb.Raise{}
	}
	return ans, nil
}

// Configure grounds on the cluster's Version answer: an old build warns, a
// mid-upgrade cluster warns, and the identity line names the build.
func TestConfigureClusterVersionWarnings(t *testing.T) {
	t.Setenv("VIRTAX_API_KEY", "k")

	// A cluster at the verified build (0.1.30) and one at the warning
	// threshold (0.1.26): no old-build warning, but the identity line is
	// there. The threshold stays below the verified build — see the
	// minimumClusterBuild comment — so both shapes are pinned.
	t.Setenv("VIRTAX_API", startVersionFake(t, "0.1.30", 16, false))
	diags, client := configureProvider(t, map[string]any{})
	if client == nil {
		t.Fatalf("configure against the version fake errored: %s", diags)
	}
	if !hasWarning(diags, "Cluster identity") {
		t.Fatalf("diags = %s, want the Cluster identity line", diags)
	}
	if hasWarning(diags, "older than what this provider is verified against") {
		t.Errorf("diags = %s, want no old-build warning at the verified build", diags)
	}
	t.Setenv("VIRTAX_API", startVersionFake(t, "0.1.26", 14, false))
	diags, client = configureProvider(t, map[string]any{})
	if client == nil {
		t.Fatalf("configure against the version fake errored: %s", diags)
	}
	if !hasWarning(diags, "Cluster identity") {
		t.Fatalf("diags = %s, want the Cluster identity line", diags)
	}
	if hasWarning(diags, "older than what this provider is verified against") {
		t.Errorf("diags = %s, want no old-build warning at the warning threshold", diags)
	}

	// A bare build hash — the shape a 0.1.30 cluster actually reports —
	// is unknown, not older: no old-build warning, and the identity line
	// names the hash.
	t.Setenv("VIRTAX_API", startVersionFake(t, "dba406df9d07b3d9", 16, false))
	diags, client = configureProvider(t, map[string]any{})
	if client == nil {
		t.Fatalf("configure against the version fake errored: %s", diags)
	}
	if hasWarning(diags, "older than what this provider is verified against") {
		t.Errorf("diags = %s, want no old-build warning for a bare build hash", diags)
	}
	if id := warningOf(diags, "Cluster identity"); !strings.Contains(id, "dba406df9d07b3d9") {
		t.Errorf("identity line = %q, want it to name the build hash", id)
	}

	// An older build warns. The warning names the verified build (0.1.30) —
	// the claim of the live runs — and says the threshold is only the
	// warning's, so the message itself never reads 0.1.26 as verified.
	t.Setenv("VIRTAX_API", startVersionFake(t, "0.1.20", 14, false))
	diags, _ = configureProvider(t, map[string]any{})
	if !hasWarning(diags, "older than what this provider is verified against") {
		t.Fatalf("diags = %s, want the old-build warning", diags)
	}
	old := warningOf(diags, "older than what this provider is verified against")
	for _, want := range []string{"0.1.20", "verified against 0.1.30"} {
		if !strings.Contains(old, want) {
			t.Errorf("old-build warning = %q, want it to name %s", old, want)
		}
	}
	if strings.Contains(old, "verified against 0.1.26") {
		t.Errorf("old-build warning = %q: 0.1.26 is the threshold, not a verified build", old)
	}
	if !strings.Contains(old, "verified or not") {
		t.Errorf("old-build warning = %q, want it to say the threshold is not a verification claim", old)
	}

	// A raise in progress warns.
	t.Setenv("VIRTAX_API", startVersionFake(t, "0.1.30", 16, true))
	diags, _ = configureProvider(t, map[string]any{})
	if !hasWarning(diags, "mid-upgrade") {
		t.Fatalf("diags = %s, want the mid-upgrade warning", diags)
	}

	// An unreachable cluster warns but still configures: the first resource
	// call will say more.
	t.Setenv("VIRTAX_API", "127.0.0.1:1")
	diags, client = configureProvider(t, map[string]any{})
	if client == nil {
		t.Fatalf("configure against a dead endpoint errored: %s", diags)
	}
	if !hasWarning(diags, "Cluster version unavailable") {
		t.Fatalf("diags = %s, want the Cluster version unavailable warning", diags)
	}
}

// warningOf returns the full summary+detail text of the warning whose
// summary contains needle ("" when absent).
func warningOf(diags *diag.Diagnostics, needle string) string {
	for _, d := range diags.Warnings() {
		if strings.Contains(d.Summary(), needle) {
			return d.Summary() + ": " + d.Detail()
		}
	}
	return ""
}

// The build comparison is numeric per component, not byte-wise: a
// string comparison would pass "0.1.9" > "0.1.26" as newer and warn on
// nothing. 0.1.9 is below the 0.1.26 threshold and must warn; builds at and
// above the threshold stay silent.
func TestClusterBuildOlderComparesSemver(t *testing.T) {
	for _, tc := range []struct {
		build string
		want  bool
	}{
		{"0.1.9", true},   // the string case: "0.1.9" > "0.1.26" byte-wise
		{"0.1.25", true},  // just below
		{"0.1.26", false}, // at the threshold
		{"0.1.27", false}, // above
		{"0.1.29", false},
		{"0.2.0", false},    // a newer minor
		{"1.0.0", false},    // a newer major
		{"0.1.26.1", false}, // a patch above
		{"0.1", true},       // a shorter build reads as older
		{"0.1.dev", true},
		{"0.1.30+dba406", false},
		{"0.1.26+dba406", false},
		{"0.1.25+dba406", true},
		{"0.1.30", false},           // the verified build
		{"dba406df9d07b3d9", false}, // a bare build hash: unknown, not older
		{"DBA406DF9D07B3D9", false}, // uppercase hash, same
		{"garbage", true},           // not hex: still warns
		{"zzzzzzz", true},           // seven non-hex letters: still warns
		{"dba406!", true},           // punctuation breaks the hash shape
		{"", true},                  // empty reads as older
	} {
		if got := clusterBuildOlder(tc.build, minimumClusterBuild); got != tc.want {
			t.Errorf("clusterBuildOlder(%q, %q) = %v, want %v", tc.build, minimumClusterBuild, got, tc.want)
		}
	}
}

// A negative timeout is refused at plan/configure time, not turned into the
// default.
func TestConfigureNegativeTimeoutsRefused(t *testing.T) {
	t.Setenv("VIRTAX_API", "127.0.0.1:1")
	t.Setenv("VIRTAX_API_KEY", "k")

	for _, attr := range []string{"wait_timeout_seconds", "call_timeout_seconds"} {
		diags, client := configureProvider(t, map[string]any{
			attr: tftypes.NewValue(tftypes.Number, -5),
		})
		if client != nil || !diags.HasError() {
			t.Fatalf("%s = -5: client %v, diags %s, want an error and no client", attr, client, diags)
		}
		if got := diags.Errors()[0].Summary(); !strings.Contains(got, "Negative timeout") && !strings.Contains(got, "Invalid value") {
			t.Errorf("%s error = %q, want a negative-timeout refusal", attr, got)
		}
	}
}
