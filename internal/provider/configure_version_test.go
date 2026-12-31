package provider

import (
	"context"
	"net"
	"strings"
	"testing"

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

	// A cluster at the verified build (0.1.29) and one at the warning
	// threshold (0.1.26): no old-build warning, but the identity line is
	// there. The threshold stays below the verified build — see the
	// minimumClusterBuild comment — so both shapes are pinned.
	t.Setenv("VIRTAX_API", startVersionFake(t, "0.1.29", 16, false))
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

	// An older build warns.
	t.Setenv("VIRTAX_API", startVersionFake(t, "0.1.20", 14, false))
	diags, _ = configureProvider(t, map[string]any{})
	if !hasWarning(diags, "older than what this provider is verified against") {
		t.Fatalf("diags = %s, want the old-build warning", diags)
	}

	// A raise in progress warns.
	t.Setenv("VIRTAX_API", startVersionFake(t, "0.1.29", 16, true))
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
