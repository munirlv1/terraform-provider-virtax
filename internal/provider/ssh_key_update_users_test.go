package provider

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

// Update's authorize must read users from the pinned plan, not the
// configuration: users is optional+computed with UseStateForUnknown, so
// removing users from the configuration leaves the plan carrying the state's
// list while the configuration reads null — and an empty list is the
// cluster's "any user", a grant removal never asked for. Only replacement
// may change users.

const sshKeyUpdateMaterial = "ssh-ed25519 AAAA deploy"

// sshKeyUpdateRun drives Update the way Terraform does, with a separate
// configuration and plan: the configuration omits users, the plan carries
// the list UseStateForUnknown pinned from state.
func sshKeyUpdateRun(t *testing.T, r *sshKeyResource, cfg, plan sshKeyModel) *resource.UpdateResponse {
	t.Helper()
	ctx := context.Background()
	sch := schemaOf(t, r)
	configRaw := tfsdk.Plan{Schema: sch}
	if diags := configRaw.Set(ctx, cfg); diags.HasError() {
		t.Fatalf("config: %v", diags)
	}
	planned := tfsdk.Plan{Schema: sch}
	if diags := planned.Set(ctx, plan); diags.HasError() {
		t.Fatalf("plan: %v", diags)
	}
	resp := &resource.UpdateResponse{State: tfsdk.State{
		Schema: sch,
		Raw:    tftypes.NewValue(sch.Type().TerraformType(ctx), nil),
	}}
	r.Update(ctx, resource.UpdateRequest{
		Config: tfsdk.Config{Schema: sch, Raw: configRaw.Raw},
		Plan:   planned,
	}, resp)
	return resp
}

// Removing users from the configuration of a key whose state names users
// re-authorizes with the state's users, never with an empty list.
func TestSSHKeyUpdateKeepsStateUsersWhenConfigDropsThem(t *testing.T) {
	const key = sshKeyUpdateMaterial + " keep"
	stub := &secretEdgeSSHClient{authorized: &client.SSHKey{
		ID: "shk_old", Gateway: "gtw_a", Key: key, Users: []string{"root"}, Name: "old",
	}}
	r := &sshKeyResource{baseResource: baseResource{client: stub}}
	pinned := types.ListValueMust(types.StringType, []attr.Value{types.StringValue("root")})
	plan := sshKeyModel{
		ID: types.StringValue("shk_old"), GatewayID: types.StringValue("gtw_a"),
		PublicKey: types.StringValue(key), Fingerprint: types.StringUnknown(),
		Users: pinned, Name: types.StringValue("old"),
	}
	cfg := plan
	cfg.Users = types.ListNull(types.StringType) // users removed from the configuration
	resp := sshKeyUpdateRun(t, r, cfg, plan)
	if resp.Diagnostics.HasError() {
		t.Fatalf("Update refused: %v", resp.Diagnostics)
	}
	want := []string{"authorize:gtw_a:" + key + ":root:old"}
	if !reflect.DeepEqual(stub.calls, want) {
		t.Fatalf("RPCs = %v, want authorize with the state's users %q", stub.calls, want)
	}
	if strings.Contains(stub.calls[0], "authorize:gtw_a:"+key+":/:") {
		t.Fatal("authorize carried an empty users list")
	}
}
