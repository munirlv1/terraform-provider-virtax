package provider

import (
	"context"
	"fmt"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

func TestParseSecretRef(t *testing.T) {
	r, err := parseSecretRef("st_1/DB_PASSWORD")
	if err != nil || r.Store != "st_1" || r.Name != "DB_PASSWORD" {
		t.Fatalf("parseSecretRef = %+v, %v", r, err)
	}
	for _, bad := range []string{"", "no-slash", "/NAME", "STORE/"} {
		if _, err := parseSecretRef(bad); err == nil {
			t.Fatalf("parseSecretRef(%q) succeeded, want an error", bad)
		}
	}
}

// m9: adoption keys off the API's status code (KeyTwice is FailedPrecondition), not the
// wording of its message.
func TestAlreadyThere(t *testing.T) {
	twice := fmt.Errorf("authorize ssh key: %w", status.Error(codes.FailedPrecondition, "the gateway has this key already"))
	if !alreadyThere(twice) {
		t.Fatal("a wrapped FailedPrecondition was not taken as the gateway already having the key")
	}
	if alreadyThere(status.Error(codes.NotFound, "the gateway has this key already")) {
		t.Fatal("the message alone was taken as the gateway already having the key")
	}
}

// m1: the import argument is GATEWAY_ID|PUBLIC_KEY (":" is accepted too), and
// a key's own text, with its "ssh-" prefix and no colon, is never split.
func TestSplitGatewayKey(t *testing.T) {
	const key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAI deploy"
	tests := []struct{ in, gateway, key string }{
		{"gtw_1|" + key, "gtw_1", key},
		{"gtw_1:" + key, "gtw_1", key},
	}
	for _, tt := range tests {
		g, k, err := splitGatewayKey(tt.in)
		if err != nil || g != tt.gateway || k != tt.key {
			t.Errorf("splitGatewayKey(%q) = %q, %q, %v", tt.in, g, k, err)
		}
	}
	if _, _, err := splitGatewayKey(key); err == nil {
		t.Error("a bare key without a separator was accepted")
	}
}

// m1: state comes from the cluster — the real shk_ id, its gateway and the
// SHA256 fingerprint — and keeps the public key as the configuration wrote it
// (file() leaves a trailing newline) rather than the cluster's trimmed copy.
func TestSSHKeyStateFromCluster(t *testing.T) {
	const text = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAI deploy"
	k := &client.SSHKey{
		ID: "shk_abc", Gateway: "gtw_1", Key: text,
		Fingerprint: "SHA256:xyz", Users: []string{"ubuntu"}, Name: "deploy",
	}

	imported := sshKeyState(context.Background(), k, types.StringNull(), nil)
	if imported.ID.ValueString() != "shk_abc" || imported.GatewayID.ValueString() != "gtw_1" {
		t.Fatalf("import state = %+v, want the cluster id and gateway", imported)
	}
	if imported.PublicKey.ValueString() != text || imported.Fingerprint.ValueString() != "SHA256:xyz" {
		t.Fatalf("import state key/fingerprint = %q/%q", imported.PublicKey.ValueString(), imported.Fingerprint.ValueString())
	}
	if imported.ID.ValueString() == "ssh:"+text[len(text)-16:] || imported.ID.ValueString() == "" {
		t.Fatalf("import synthesized an id: %q", imported.ID.ValueString())
	}

	configured := types.StringValue(text + "\n")
	read := sshKeyState(context.Background(), k, configured, nil)
	if read.PublicKey.ValueString() != text+"\n" {
		t.Fatalf("read dropped the configured newline: %q", read.PublicKey.ValueString())
	}
}

// G5: an explicitly empty users/name is the cluster's "any user"/no name, so
// state keeps the configured empty value instead of reading it back as null.
func TestSSHKeyStateEmptyUsersAndName(t *testing.T) {
	k := &client.SSHKey{ID: "shk_1", Gateway: "gtw_1", Key: "ssh-ed25519 AAAA deploy"}
	prior := &sshKeyModel{
		Users: types.ListValueMust(types.StringType, []attr.Value{}),
		Name:  types.StringValue(""),
	}
	got := sshKeyState(context.Background(), k, types.StringValue(k.Key), prior)
	if got.Users.IsNull() || len(got.Users.Elements()) != 0 {
		t.Fatalf("users = %v, want an empty list", got.Users)
	}
	if got.Name.IsNull() || got.Name.ValueString() != "" {
		t.Fatalf("name = %v, want an empty string", got.Name)
	}
	// A key that had users, now reported without them, still shows the change.
	prior.Users = types.ListValueMust(types.StringType, []attr.Value{types.StringValue("ubuntu")})
	if got := sshKeyState(context.Background(), k, types.StringValue(k.Key), prior); !got.Users.IsNull() {
		t.Fatalf("cleared users = %v, want null so the plan shows the clear", got.Users)
	}
}
