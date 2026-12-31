package provider

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// validateStringWith runs one string validator over a value and returns the
// summaries of every diagnostic it raises.
func validateStringWith(t *testing.T, v validator.String, value string) []string {
	t.Helper()
	resp := &validator.StringResponse{}
	v.ValidateString(context.Background(),
		validator.StringRequest{ConfigValue: types.StringValue(value), Path: path.Root("x")}, resp)
	var got []string
	for _, d := range resp.Diagnostics {
		got = append(got, d.Summary())
	}
	return got
}

// validateMapKeysWith runs a map validator over a map built from the given
// keys (values do not matter to the key checks) and returns the diagnostic
// summaries.
func validateMapKeysWith(t *testing.T, v validator.Map, keys ...string) []string {
	t.Helper()
	elements := map[string]attr.Value{}
	for _, k := range keys {
		elements[k] = types.StringValue("x")
	}
	resp := &validator.MapResponse{}
	v.ValidateMap(context.Background(),
		validator.MapRequest{ConfigValue: types.MapValueMust(types.StringType, elements), Path: path.Root("x")}, resp)
	var got []string
	for _, d := range resp.Diagnostics {
		got = append(got, d.Summary())
	}
	return got
}

func TestIPv4CIDRValidator(t *testing.T) {
	v := ipv4CIDR{}
	for _, good := range []string{"10.30.0.0/24", "10.64.0.0/10", "0.0.0.0/0"} {
		if got := validateStringWith(t, v, good); len(got) != 0 {
			t.Errorf("ipv4CIDR rejected %q: %v", good, got)
		}
	}
	for _, bad := range []string{"banana", "10.0.0.999/32", "fd00::/8", "10.0.0.1"} {
		got := validateStringWith(t, v, bad)
		if len(got) != 1 || got[0] != "Invalid CIDR block" {
			t.Errorf("ipv4CIDR accepted %q: got %v", bad, got)
		}
	}
}

func TestCIDROrIPValidator(t *testing.T) {
	v := cidrOrIP{}
	for _, good := range []string{"203.0.113.0/24", "10.1.2.3", "fd00::1", "fd00::/8", "0.0.0.0/0"} {
		if got := validateStringWith(t, v, good); len(got) != 0 {
			t.Errorf("cidrOrIP rejected %q: %v", good, got)
		}
	}
	for _, bad := range []string{"banana", "10.0.0.999/32", "10.0.0.0/", "203.0.113.0/33"} {
		got := validateStringWith(t, v, bad)
		if len(got) != 1 || got[0] != "Invalid source" {
			t.Errorf("cidrOrIP accepted %q: got %v", bad, got)
		}
	}
}

func TestHostnameValidator(t *testing.T) {
	v := hostname{}
	for _, good := range []string{
		"app.example.com", "a.b", "x1.example.com", "*.preview.example.com", "App.Example.COM",
	} {
		if got := validateStringWith(t, v, good); len(got) != 0 {
			t.Errorf("hostname rejected %q: %v", good, got)
		}
	}
	for _, bad := range []string{
		"BAD HOST", "", "-lead.example.com", "trail-.example.com", "under_score.example.com",
		"a..b", "x*.example.com", "exa mple.com",
	} {
		got := validateStringWith(t, v, bad)
		if len(got) != 1 || got[0] != "Invalid hostname" {
			t.Errorf("hostname accepted %q: got %v", bad, got)
		}
	}
	// Past the 253-character name limit.
	long := strings.Repeat("a.", 127) + "c" // 255 characters
	if got := validateStringWith(t, v, long); len(got) != 1 {
		t.Errorf("hostname accepted a %d-character name: %v", len(long), got)
	}
}

func TestHTTPSURLValidator(t *testing.T) {
	v := httpsURL{}
	for _, good := range []string{"https://example.com/boot.qcow2", "https://example.com"} {
		if got := validateStringWith(t, v, good); len(got) != 0 {
			t.Errorf("httpsURL rejected %q: %v", good, got)
		}
	}
	for _, bad := range []string{"ftp://example.com/boot.qcow2", "example.com/boot.qcow2", "http://example.com/a"} {
		got := validateStringWith(t, v, bad)
		if len(got) != 1 || got[0] != "Invalid image URL" {
			t.Errorf("httpsURL accepted %q: got %v", bad, got)
		}
	}
	// A credential in the userinfo is redacted from the error, not quoted.
	leak := "https://user:s3cret@example.com/boot.qcow2"
	got := validateStringWith(t, v, leak)
	for _, d := range got {
		if strings.Contains(d, "s3cret") {
			t.Errorf("httpsURL error leaks credentials: %v", got)
		}
	}
	// A valid URL with credentials is still a valid URL.
	if got := validateStringWith(t, v, leak); len(got) != 0 {
		t.Errorf("httpsURL rejected a userinfo URL: %v", got)
	}
}

func TestNoPrivateKeyValidator(t *testing.T) {
	v := noPrivateKey{}
	if got := validateStringWith(t, v, "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIB me@host"); len(got) != 0 {
		t.Errorf("noPrivateKey rejected a public key: %v", got)
	}
	priv := "-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAA\n-----END OPENSSH PRIVATE KEY-----"
	got := validateStringWith(t, v, priv)
	if len(got) != 1 || got[0] != "Invalid public key" {
		t.Errorf("noPrivateKey accepted a private key: %v", got)
	}
}

func TestEnvVarNameValidator(t *testing.T) {
	v := envVarName{}
	if got := validateMapKeysWith(t, v, "FOO", "DB_2", "_X"); len(got) != 0 {
		t.Errorf("envVarName rejected valid names: %v", got)
	}
	for _, bad := range []string{"sp ace", "2bad", "A_1.b", "a-b", "=x"} {
		got := validateMapKeysWith(t, v, bad)
		if len(got) != 1 || got[0] != "Invalid environment variable name" {
			t.Errorf("envVarName accepted %q: %v", bad, got)
		}
	}
}

func TestEachStringRunsInnerValidator(t *testing.T) {
	v := eachString{inner: cidrOrIP{}}
	elements := []attr.Value{types.StringValue("203.0.113.0/24"), types.StringValue("banana")}
	resp := &validator.ListResponse{}
	v.ValidateList(context.Background(),
		validator.ListRequest{
			ConfigValue: types.ListValueMust(types.StringType, elements),
			Path:        path.Root("from"),
		}, resp)
	if n := len(resp.Diagnostics); n != 1 {
		t.Fatalf("eachString raised %d diagnostics for one bad element: %v", n, resp.Diagnostics)
	}
	d := resp.Diagnostics[0]
	if d.Summary() != "Invalid source" {
		t.Errorf("eachString diagnostic = %q, want Invalid source for the bad element", d.Summary())
	}
}
