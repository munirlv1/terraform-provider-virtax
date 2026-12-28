package provider

import (
	"context"
	"fmt"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
	clusterpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/clusterpb"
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

// Adoption keys off the typed KeyTwice detail, not merely FailedPrecondition
// or the wording of its message.
func TestAlreadyThere(t *testing.T) {
	st := status.New(codes.FailedPrecondition, "the gateway has this key already")
	withDetail, err := st.WithDetails(&clusterpb.KeyTwice{Key: "shk_1"})
	if err != nil {
		t.Fatalf("add KeyTwice detail: %v", err)
	}
	twice := fmt.Errorf("authorize ssh key: %w", withDetail.Err())
	if !alreadyThere(twice) {
		t.Fatal("a wrapped KeyTwice was not taken as the gateway already having the key")
	}
	unrelated := status.Error(codes.FailedPrecondition, "the gateway has this key already")
	if alreadyThere(unrelated) {
		t.Fatal("an unrelated FailedPrecondition was taken as a duplicate key")
	}
	if alreadyThere(status.Error(codes.NotFound, "the gateway has this key already")) {
		t.Fatal("the message alone was taken as the gateway already having the key")
	}
}

// The import argument is GATEWAY_ID|PUBLIC_KEY (":" is accepted too), and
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
	for _, bad := range []string{key, "", "|" + key, "gtw_1|", "   |" + key, "gtw_1| \t\n", ":", " : "} {
		if _, _, err := splitGatewayKey(bad); err == nil {
			t.Errorf("splitGatewayKey(%q) succeeded, want an error", bad)
		}
	}
}

// State comes from the cluster — the real shk_ id, its gateway and the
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

// An explicitly empty users/name is the cluster's "any user"/no name, so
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

// A comment-only change to a public key is the same key: same type and
// material. It must not force a replacement that could adopt then revoke.
func TestSamePublicKey(t *testing.T) {
	const material = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAI"
	tests := []struct {
		name string
		a, b string
		want bool
	}{
		{"identical", material + " deploy", material + " deploy", true},
		{"comment only differs", material + " old-comment", material + " new-comment", true},
		{"trailing newline", material + " deploy\n", material + " deploy", true},
		{"extra whitespace", "  " + material + "   deploy  ", material + " deploy", true},
		{"different material", material + " deploy", "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAJ deploy", false},
		{"different type", material + " deploy", "ssh-rsa AAAAC3NzaC1lZDI1NTE5AAAAI deploy", false},
		{"empty", "", "", false},
		{"one empty", material + " deploy", "", false},
	}
	for _, tt := range tests {
		if got := samePublicKey(tt.a, tt.b); got != tt.want {
			t.Errorf("%s: samePublicKey(%q, %q) = %v, want %v", tt.name, tt.a, tt.b, got, tt.want)
		}
	}
}

// The schema's ordered publicKeyText and RequiresReplace modifiers must run
// together: comment-only edits retain prior text, material changes replace.
func TestPublicKeyTextPlanModifier(t *testing.T) {
	const material = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAI"
	ctx := context.Background()
	r := &sshKeyResource{}
	sch := schemaOf(t, r)
	attribute := sch.Attributes["public_key"].(schema.StringAttribute)
	for _, tt := range []struct {
		name            string
		configured      string
		wantPlan        string
		wantReplacement bool
	}{
		{name: "comment only", configured: material + " new-comment", wantPlan: material + " old-comment"},
		{name: "material change", configured: "ssh-ed25519 BBBB new", wantPlan: "ssh-ed25519 BBBB new", wantReplacement: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			stateModel := secretEdgeSSHPlan(material+" old-comment", nil, types.StringNull())
			stateModel.ID = types.StringValue("shk_1")
			planModel := stateModel
			planModel.PublicKey = types.StringValue(tt.configured)
			state := tfsdk.State{Schema: sch}
			plan := tfsdk.Plan{Schema: sch}
			if diags := state.Set(ctx, stateModel); diags.HasError() {
				t.Fatalf("state: %v", diags)
			}
			if diags := plan.Set(ctx, planModel); diags.HasError() {
				t.Fatalf("plan: %v", diags)
			}
			config := tfsdk.Config{Schema: sch, Raw: plan.Raw}
			req := planmodifier.StringRequest{
				State: state, Plan: plan, Config: config,
				StateValue: stateModel.PublicKey, ConfigValue: planModel.PublicKey, PlanValue: planModel.PublicKey,
			}
			planValue := planModel.PublicKey
			requiresReplace := false
			for _, modifier := range attribute.PlanModifiers {
				resp := &planmodifier.StringResponse{PlanValue: planValue}
				modifier.PlanModifyString(ctx, req, resp)
				if resp.Diagnostics.HasError() {
					t.Fatalf("modifier: %v", resp.Diagnostics)
				}
				planValue = resp.PlanValue
				req.PlanValue = planValue
				requiresReplace = requiresReplace || resp.RequiresReplace
			}
			if planValue.ValueString() != tt.wantPlan {
				t.Fatalf("plan = %q, want %q", planValue.ValueString(), tt.wantPlan)
			}
			if requiresReplace != tt.wantReplacement {
				t.Fatalf("RequiresReplace = %t, want %t", requiresReplace, tt.wantReplacement)
			}
		})
	}
}

func TestSSHKeyBlankLookupMakesNoRPC(t *testing.T) {
	for _, tt := range []struct {
		name  string
		state sshKeyModel
	}{
		{name: "blank gateway", state: secretEdgeSSHPlan("ssh-ed25519 AAAA deploy", nil, types.StringNull())},
		{name: "blank key", state: secretEdgeSSHPlan(" \t\n", nil, types.StringNull())},
		{name: "blank id and key without gateway", state: secretEdgeSSHPlan("", nil, types.StringNull())},
	} {
		t.Run(tt.name, func(t *testing.T) {
			stub := &secretEdgeSSHClient{}
			r := &sshKeyResource{baseResource: baseResource{client: stub}}
			state := tt.state
			switch tt.name {
			case "blank gateway":
				state.GatewayID = types.StringValue(" \t")
			case "blank id and key without gateway":
				state.GatewayID = types.StringNull()
			}
			state.ID = types.StringValue(" ")
			sch := schemaOf(t, r)
			raw := tfsdk.State{Schema: sch}
			if diags := raw.Set(context.Background(), state); diags.HasError() {
				t.Fatalf("state: %v", diags)
			}
			resp := &resource.ReadResponse{State: raw}
			r.Read(context.Background(), resource.ReadRequest{State: raw}, resp)
			if !resp.Diagnostics.HasError() {
				t.Fatal("Read accepted blank lookup input")
			}
			if len(stub.calls) != 0 {
				t.Fatalf("lookup RPCs = %v, want none", stub.calls)
			}
		})
	}
}

func TestSSHKeyCreateRejectsBlankIdentityBeforeRPC(t *testing.T) {
	for _, tt := range []struct {
		name    string
		gateway string
		key     string
	}{
		{name: "blank gateway", gateway: " \t\n", key: "ssh-ed25519 AAAA deploy"},
		{name: "blank public key", gateway: "gtw_a", key: " \t\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			stub := &secretEdgeSSHClient{}
			r := &sshKeyResource{baseResource: baseResource{client: stub}}
			plan := secretEdgeSSHPlan(tt.key, nil, types.StringNull())
			plan.GatewayID = types.StringValue(tt.gateway)
			resp := secretEdgeRunSSHCreate(t, r, plan)
			if !resp.Diagnostics.HasError() {
				t.Fatal("Create accepted a blank SSH identity")
			}
			if len(stub.calls) != 0 {
				t.Fatalf("authorize RPCs = %v, want none", stub.calls)
			}
		})
	}
}

func TestNonEmptyStringRejectsWhitespace(t *testing.T) {
	for _, value := range []string{"", " ", "\t\n"} {
		resp := &validator.StringResponse{}
		nonEmptyString{}.ValidateString(context.Background(), validator.StringRequest{
			ConfigValue: types.StringValue(value),
		}, resp)
		if !resp.Diagnostics.HasError() {
			t.Errorf("nonEmptyString accepted %q", value)
		}
	}
	resp := &validator.StringResponse{}
	nonEmptyString{}.ValidateString(context.Background(), validator.StringRequest{
		ConfigValue: types.StringValue(" gtw_a "),
	}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("nonEmptyString rejected a non-blank value: %v", resp.Diagnostics)
	}
}

func TestSSHKeyImportRejectsBlankComponents(t *testing.T) {
	for _, id := range []string{"|shk_1", "gtw_1|", " \t|shk_1", "gtw_1| \n"} {
		t.Run(id, func(t *testing.T) {
			stub := &secretEdgeSSHClient{}
			r := &sshKeyResource{baseResource: baseResource{client: stub}}
			sch := schemaOf(t, r)
			resp := &resource.ImportStateResponse{State: tfsdk.State{
				Schema: sch,
				Raw:    tftypes.NewValue(sch.Type().TerraformType(context.Background()), nil),
			}}
			r.ImportState(context.Background(), resource.ImportStateRequest{ID: id}, resp)
			if !resp.Diagnostics.HasError() {
				t.Fatalf("ImportState(%q) succeeded, want an error", id)
			}
			if len(stub.calls) != 0 {
				t.Fatalf("lookup RPCs = %v, want none", stub.calls)
			}
		})
	}
}
