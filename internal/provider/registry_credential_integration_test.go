package provider

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
)

// The registry credential resource against the fake cluster's
// RegistryCredentialServer: the full create/read/update/import lifecycle,
// plus drift (the cluster's username changed under Terraform) and the
// read of a credential removed out of band. Before the fake grew this
// server the resource had no end-to-end test at all (the batch-1 report
// admitted it in the README).
func TestIntegrationRegistryCredentialLifecycle(t *testing.T) {
	f, c := newFakeCluster(t)
	r := NewRegistryCredentialResource()
	configure(t, r, c)
	sch := schemaOf(t, r)

	// Create: the cluster holds the credential, and state reads back the
	// secret reference (never a password).
	st := runCreate(t, r, sch, map[string]any{
		"registry":     "ghcr.io",
		"username":     "ci",
		"secret_store": "sto_1",
		"secret_name":  "password",
	})
	id := attrString(t, st, "id")
	if id == "" {
		t.Fatal("create registry credential: no id in state")
	}
	if got := attrString(t, st, "registry"); got != "ghcr.io" {
		t.Fatalf("create registry credential: registry = %q, want ghcr.io", got)
	}
	if got := attrString(t, st, "secret_store"); got != "sto_1" {
		t.Fatalf("create registry credential: secret_store = %q, want sto_1", got)
	}
	if held := f.registry(id); held == nil || held.GetUsername() != "ci" {
		t.Fatalf("create registry credential: the cluster does not hold %s as ci", id)
	}

	// Update in place: a new username and a re-pointed secret reach the
	// cluster through Update, and the registry itself is unchanged.
	st = runUpdate(t, r, sch, st, map[string]any{
		"id":           id,
		"registry":     "ghcr.io",
		"username":     "deploy",
		"secret_store": "sto_2",
		"secret_name":  "token",
	})
	if got := attrString(t, st, "username"); got != "deploy" {
		t.Fatalf("update registry credential: username = %q, want deploy", got)
	}
	held := f.registry(id)
	if held == nil || held.GetUsername() != "deploy" ||
		held.GetSecret().GetStore() != "sto_2" || held.GetSecret().GetName() != "token" {
		t.Fatalf("update registry credential: the cluster holds %+v, want deploy/sto_2/token", held)
	}

	// Drift: the cluster's username changed out of band; Read must refresh
	// state to what the cluster holds.
	held.Username = "rotated"
	st = runRead(t, r, sch, st)
	if got := attrString(t, st, "username"); got != "rotated" {
		t.Fatalf("read after drift: username = %q, want rotated", got)
	}

	// Import by ID lands the id in state (the framework fills the rest with
	// a Read of its own); a Read over the imported state materializes it.
	imp := runImport(t, r, sch, id)
	if attrString(t, imp, "id") != id {
		t.Fatalf("import registry credential: id = %q, want %q", attrString(t, imp, "id"), id)
	}
	imp = runRead(t, r, sch, imp)
	if attrString(t, imp, "registry") != "ghcr.io" || attrString(t, imp, "username") != "rotated" ||
		attrString(t, imp, "secret_name") != "token" {
		t.Fatalf("imported registry credential: registry/username/secret_name = %q/%q/%q, want the cluster's",
			attrString(t, imp, "registry"), attrString(t, imp, "username"), attrString(t, imp, "secret_name"))
	}

	// Read of a credential the cluster no longer holds removes it from
	// state, not an error.
	f.drop(id)
	st = runReadGone(t, r, sch, st)
	if !stateEmpty(t, st) {
		t.Fatal("read of a removed registry credential left state non-empty")
	}
}

// runReadGone runs one Read whose object the cluster no longer holds: the
// framework's contract is a removed resource, with no error.
func runReadGone(t *testing.T, r resource.Resource, sch schema.Schema, st tfsdk.State) tfsdk.State {
	t.Helper()
	req := resource.ReadRequest{State: st}
	resp := &resource.ReadResponse{State: tfsdk.State{Schema: sch, Raw: st.Raw}}
	r.Read(context.Background(), req, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("read gone: %s", resp.Diagnostics)
	}
	return resp.State
}

// stateEmpty reports whether a state holds a removed resource: its id is
// null again.
func stateEmpty(t *testing.T, st tfsdk.State) bool {
	t.Helper()
	var id *string
	rawAttr(t, st, "id", &id)
	return id == nil
}
