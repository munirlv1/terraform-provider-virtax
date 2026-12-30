package provider

import (
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// The provider block's call_timeout_seconds reaches the client's per-RPC
// deadline: absent or 0 keeps the 300s default, a value overrides it.
func TestConfigureCallTimeoutWiring(t *testing.T) {
	t.Setenv("VIRTAX_API", "127.0.0.1:7400")
	t.Setenv("VIRTAX_API_KEY", "k")

	setTimeout := func(n int64) time.Duration {
		t.Helper()
		attrs := map[string]any{}
		if n >= 0 {
			attrs["call_timeout_seconds"] = tftypes.NewValue(tftypes.Number, n)
		}
		diags, got := configureProvider(t, attrs)
		if got == nil {
			t.Fatalf("configure errored: %s", diags)
		}
		ct, ok := got.(interface{ CallTimeout() time.Duration })
		if !ok {
			t.Fatalf("the configured client exposes no CallTimeout")
		}
		return ct.CallTimeout()
	}

	if d := setTimeout(-1); d != 300*time.Second {
		t.Errorf("default call timeout = %v, want 300s", d)
	}
	if d := setTimeout(0); d != 300*time.Second {
		t.Errorf("call timeout for 0 = %v, want 300s", d)
	}
	if d := setTimeout(42); d != 42*time.Second {
		t.Errorf("call timeout = %v, want 42s", d)
	}
}
