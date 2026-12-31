package provider

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// configureProvider runs the provider's Configure over the given attributes
// and returns the diagnostics and the configured client (nil on error).
func configureProvider(t *testing.T, attrs map[string]any) (*diag.Diagnostics, any) {
	t.Helper()
	p := &virtaxProvider{}
	resp := &provider.SchemaResponse{}
	p.Schema(context.Background(), provider.SchemaRequest{}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("provider schema: %s", resp.Diagnostics)
	}
	sch := resp.Schema
	object := sch.Type().TerraformType(context.Background()).(tftypes.Object)
	values := map[string]tftypes.Value{}
	for name, attrType := range object.AttributeTypes {
		if v, ok := attrs[name]; ok {
			values[name] = v.(tftypes.Value)
		} else {
			values[name] = tftypes.NewValue(attrType, nil)
		}
	}
	raw := tftypes.NewValue(object, values)
	cfgReq := provider.ConfigureRequest{Config: tfsdk.Config{Schema: sch, Raw: raw}}
	cfgResp := &provider.ConfigureResponse{Diagnostics: diag.Diagnostics{}}
	p.Configure(context.Background(), cfgReq, cfgResp)
	var client any
	if !cfgResp.Diagnostics.HasError() {
		client = cfgResp.ResourceData
	}
	return &cfgResp.Diagnostics, client
}

func cfgStr(s string) tftypes.Value { return tftypes.NewValue(tftypes.String, s) }
func cfgBool(b bool) tftypes.Value  { return tftypes.NewValue(tftypes.Bool, b) }

// A plaintext endpoint warns (the norm inside the cluster network) unless
// require_tls refuses it.
func TestConfigurePlaintextWarnings(t *testing.T) {
	t.Setenv("VIRTAX_API", "127.0.0.1:7400")
	t.Setenv("VIRTAX_API_KEY", "")

	diags, client := configureProvider(t, map[string]any{})
	if client == nil {
		t.Fatalf("plaintext endpoint errored: %s", diags)
	}
	if !hasWarning(diags, "virtax endpoint is not encrypted") {
		t.Fatalf("diagnostics = %s, want the plaintext warning", diags)
	}
	if !hasWarning(diags, "no virtax API key") {
		t.Fatalf("diagnostics = %s, want the empty api_key warning", diags)
	}

	// require_tls = true turns the warning into an error and dials nothing.
	diags, client = configureProvider(t, map[string]any{"require_tls": cfgBool(true)})
	if client != nil || !diags.HasError() {
		t.Fatalf("require_tls with plaintext = client %v, diags %s, want an error and no client", client, diags)
	}
	if !strings.Contains(diags.Errors()[0].Summary(), "not encrypted") {
		t.Fatalf("error = %s, want the require_tls refusal", diags.Errors()[0].Summary())
	}
	if hasWarning(diags, "Cluster identity") || hasWarning(diags, "Cluster version unavailable") {
		t.Fatalf("diagnostics = %s, the require_tls refusal must land before any Version RPC", diags)
	}

	// require_tls = false on the same endpoint is fine again.
	diags, client = configureProvider(t, map[string]any{"require_tls": cfgBool(false)})
	if client == nil || diags.HasError() {
		t.Fatalf("require_tls=false errored: %s", diags)
	}
}

// ca_cert_file on a plaintext endpoint does nothing; the provider must say so
// instead of silently ignoring the bundle.
func TestConfigureCACertOnPlaintextWarns(t *testing.T) {
	t.Setenv("VIRTAX_API", "127.0.0.1:7400")
	t.Setenv("VIRTAX_API_KEY", "vk_test")

	diags, client := configureProvider(t, map[string]any{"ca_cert_file": cfgStr("/tmp/unused-ca.pem")})
	if client == nil {
		t.Fatalf("plaintext endpoint errored: %s", diags)
	}
	if !hasWarning(diags, "ca_cert_file is ignored") {
		t.Fatalf("diagnostics = %s, want the ca_cert_file warning", diags)
	}
	if hasWarning(diags, "no virtax API key") {
		t.Fatalf("diagnostics = %s, an empty api_key was reported with a key set", diags)
	}
}

func hasWarning(diags *diag.Diagnostics, summary string) bool {
	for _, d := range diags.Warnings() {
		if strings.Contains(d.Summary(), summary) {
			return true
		}
	}
	return false
}
