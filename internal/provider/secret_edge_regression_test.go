package provider

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
	clusterpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/clusterpb"
)

// secretEdgeClient records every secret-store RPC and can make the first
// SetAll response ambiguous before a retry succeeds.
type secretEdgeClient struct {
	client.Client
	store        *client.SecretStore
	calls        []string
	values       []map[string][]byte
	failFirstSet bool
}

func (c *secretEdgeClient) CreateSecretStore(_ context.Context, d client.Described, values map[string][]byte) (*client.SecretStore, error) {
	c.calls = append(c.calls, "create")
	c.values = append(c.values, values)
	c.store = &client.SecretStore{ID: "st_1", Name: secretEdgeStringValue(d.Name), Secrets: secretEdgeNames(values)}
	return c.store, nil
}

func (c *secretEdgeClient) snapshot() *client.SecretStore {
	copy := *c.store
	copy.Secrets = append([]string(nil), c.store.Secrets...)
	return &copy
}

func (c *secretEdgeClient) GetSecretStore(context.Context, string) (*client.SecretStore, error) {
	c.calls = append(c.calls, "get")
	return c.snapshot(), nil
}

func (c *secretEdgeClient) UpdateSecretStore(_ context.Context, _ string, d client.Described) (*client.SecretStore, error) {
	c.calls = append(c.calls, "update")
	if d.Name != nil {
		c.store.Name = *d.Name
	}
	return c.snapshot(), nil
}

func (c *secretEdgeClient) SetAllSecrets(_ context.Context, _ string, values map[string][]byte) (*client.SecretStore, error) {
	c.calls = append(c.calls, "set")
	c.values = append(c.values, values)
	c.store.Secrets = secretEdgeNames(values)
	if c.failFirstSet {
		c.failFirstSet = false
		return nil, errors.New("injected ambiguous SetAll failure")
	}
	return c.snapshot(), nil
}

func secretEdgeStringValue(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

func secretEdgeNames(values map[string][]byte) []string {
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func secretEdgeStoreModel(secrets map[string]string, names []string) secretStoreModel {
	model := secretStoreTestModel(secrets, names)
	model.ID = types.StringValue("st_1")
	model.Name = types.StringValue("store")
	return model
}

func secretEdgeRunCreate(t *testing.T, r *secretStoreResource, plan secretStoreModel) (secretStoreModel, *resource.CreateResponse) {
	t.Helper()
	ctx := context.Background()
	sch := secretStoreTestSchema(t)
	raw := secretStoreTestRaw(t, sch, plan)
	resp := &resource.CreateResponse{State: tfsdk.State{
		Schema: sch,
		Raw:    tftypes.NewValue(sch.Type().TerraformType(ctx), nil),
	}}
	r.Create(ctx, resource.CreateRequest{
		Config: tfsdk.Config{Schema: sch, Raw: raw},
		Plan:   tfsdk.Plan{Schema: sch, Raw: raw},
	}, resp)
	var got secretStoreModel
	if !resp.State.Raw.IsNull() {
		if diags := resp.State.Get(ctx, &got); diags.HasError() {
			t.Fatalf("resulting state: %v", diags)
		}
	}
	return got, resp
}

func secretEdgeRunUpdate(t *testing.T, r *secretStoreResource, prior, plan secretStoreModel) (secretStoreModel, *resource.UpdateResponse) {
	t.Helper()
	ctx := context.Background()
	sch := secretStoreTestSchema(t)
	priorRaw := secretStoreTestRaw(t, sch, prior)
	planRaw := secretStoreTestRaw(t, sch, plan)
	resp := &resource.UpdateResponse{State: tfsdk.State{Schema: sch, Raw: priorRaw}}
	r.Update(ctx, resource.UpdateRequest{
		Config: tfsdk.Config{Schema: sch, Raw: planRaw},
		Plan:   tfsdk.Plan{Schema: sch, Raw: planRaw},
		State:  tfsdk.State{Schema: sch, Raw: priorRaw},
	}, resp)
	var got secretStoreModel
	if diags := resp.State.Get(ctx, &got); diags.HasError() {
		t.Fatalf("resulting state: %v", diags)
	}
	return got, resp
}

func TestSecretEdgeEmptyMapCreatesAndClears(t *testing.T) {
	t.Run("create", func(t *testing.T) {
		stub := &secretEdgeClient{}
		r := &secretStoreResource{baseResource: baseResource{client: stub}}
		got, resp := secretEdgeRunCreate(t, r, secretEdgeStoreModel(map[string]string{}, nil))
		if resp.Diagnostics.HasError() {
			t.Fatalf("Create: %v", resp.Diagnostics)
		}
		if len(stub.values) != 1 || stub.values[0] == nil || len(stub.values[0]) != 0 {
			t.Fatalf("CreateSecretStore values = %#v, want one non-nil empty map", stub.values)
		}
		if got.Secrets.IsNull() || got.Secrets.IsUnknown() || len(got.Secrets.Elements()) != 0 {
			t.Fatalf("state secrets = %v, want known empty", got.Secrets)
		}
	})

	t.Run("clear", func(t *testing.T) {
		stub := &secretEdgeClient{store: &client.SecretStore{ID: "st_1", Name: "store", Secrets: []string{"OLD"}}}
		r := &secretStoreResource{baseResource: baseResource{client: stub}}
		prior := secretEdgeStoreModel(map[string]string{"OLD": "old"}, []string{"OLD"})
		got, resp := secretEdgeRunUpdate(t, r, prior, secretEdgeStoreModel(map[string]string{}, nil))
		if resp.Diagnostics.HasError() {
			t.Fatalf("Update: %v", resp.Diagnostics)
		}
		if len(stub.values) != 1 || stub.values[0] == nil || len(stub.values[0]) != 0 {
			t.Fatalf("SetAllSecrets values = %#v, want one non-nil empty map", stub.values)
		}
		if got.Secrets.IsNull() || got.Secrets.IsUnknown() || len(got.Secrets.Elements()) != 0 {
			t.Fatalf("state secrets = %v, want known empty", got.Secrets)
		}
		if !got.Names.IsNull() {
			t.Fatalf("state names = %v, want the API's no names", got.Names)
		}
		if got := strings.Join(stub.calls, ","); got != "update,set" {
			t.Fatalf("RPCs = %s, want update,set", got)
		}
	})
}

func TestSecretEdgeNullUnknownMapsAndValuesMakeNoRPC(t *testing.T) {
	for _, operation := range []string{"create", "update"} {
		for _, tt := range []struct {
			name    string
			secrets types.Map
		}{
			{name: "null map", secrets: types.MapNull(types.StringType)},
			{name: "unknown map", secrets: types.MapUnknown(types.StringType)},
			{name: "null value", secrets: types.MapValueMust(types.StringType, map[string]attr.Value{"TOKEN": types.StringNull()})},
			{name: "unknown value", secrets: types.MapValueMust(types.StringType, map[string]attr.Value{"TOKEN": types.StringUnknown()})},
		} {
			t.Run(operation+"/"+tt.name, func(t *testing.T) {
				stub := &reviewCallClient{t: t}
				r := &secretStoreResource{}
				configure(t, r, stub)
				plan := secretEdgeStoreModel(nil, nil)
				plan.Secrets = tt.secrets
				if operation == "create" {
					_, resp := secretEdgeRunCreate(t, r, plan)
					if !resp.Diagnostics.HasError() {
						t.Fatal("Create accepted unresolved secret values")
					}
				} else {
					prior := secretEdgeStoreModel(map[string]string{"OLD": "old"}, []string{"OLD"})
					_, resp := secretEdgeRunUpdate(t, r, prior, plan)
					if !resp.Diagnostics.HasError() {
						t.Fatal("Update accepted unresolved secret values")
					}
				}
				if len(stub.calls) != 0 {
					t.Fatalf("RPCs after invalid secret values: %v", stub.calls)
				}
			})
		}
	}
}

func TestSecretEdgeValidateNamesWithUnresolvedValues(t *testing.T) {
	ctx := context.Background()
	sch := secretStoreTestSchema(t)
	object := sch.Type().TerraformType(ctx).(tftypes.Object)
	for _, tt := range []struct {
		name    string
		secrets tftypes.Value
		wantErr bool
	}{
		{name: "null map", secrets: tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, nil)},
		{name: "unknown map", secrets: tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, tftypes.UnknownValue)},
		{name: "unknown value with valid name", secrets: tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, map[string]tftypes.Value{"TOKEN": tftypes.NewValue(tftypes.String, tftypes.UnknownValue)})},
		{name: "unknown value with invalid name", secrets: tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, map[string]tftypes.Value{"9BAD": tftypes.NewValue(tftypes.String, tftypes.UnknownValue)}), wantErr: true},
		{name: "null value with invalid name", secrets: tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, map[string]tftypes.Value{"9BAD": tftypes.NewValue(tftypes.String, nil)}), wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			config := secretStoreObjectValue(t, object, map[string]tftypes.Value{"secrets": tt.secrets})
			resp := &resource.ValidateConfigResponse{}
			(&secretStoreResource{}).ValidateConfig(ctx, resource.ValidateConfigRequest{
				Config: tfsdk.Config{Raw: config, Schema: sch},
			}, resp)
			if resp.Diagnostics.HasError() != tt.wantErr {
				t.Fatalf("diagnostics = %v, want error %t", resp.Diagnostics, tt.wantErr)
			}
		})
	}
}

func TestSecretEdgeNullAndUnknownPriorNames(t *testing.T) {
	ctx := context.Background()
	sch := secretStoreTestSchema(t)
	unknownNames := tftypes.NewValue(tftypes.List{ElementType: tftypes.String}, tftypes.UnknownValue)
	for _, tt := range []struct {
		name           string
		secrets        map[string]string
		names          tftypes.Value
		wantCorrection bool
	}{
		{name: "null names are drift for non-empty config", secrets: map[string]string{"TOKEN": "configured"}, names: tftypes.NewValue(tftypes.List{ElementType: tftypes.String}, nil), wantCorrection: true},
		{name: "null names converge for empty config", secrets: map[string]string{}, names: tftypes.NewValue(tftypes.List{ElementType: tftypes.String}, nil)},
		{name: "unknown names are left alone", secrets: map[string]string{"TOKEN": "configured"}, names: unknownNames},
		{name: "matching names converge", secrets: map[string]string{"TOKEN": "configured"}, names: secretStoreTestNames("TOKEN")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			configRaw := secretStoreTestValue(t, sch, secretStoreTestMap(tt.secrets), tftypes.NewValue(tftypes.List{ElementType: tftypes.String}, nil))
			stateRaw := secretStoreTestValue(t, sch, secretStoreTestMap(tt.secrets), tt.names)
			resp := &resource.ModifyPlanResponse{Plan: tfsdk.Plan{Schema: sch, Raw: stateRaw}}
			r := &secretStoreResource{}
			r.ModifyPlan(ctx, resource.ModifyPlanRequest{
				Config: tfsdk.Config{Schema: sch, Raw: configRaw},
				State:  tfsdk.State{Schema: sch, Raw: stateRaw},
				Plan:   tfsdk.Plan{Schema: sch, Raw: stateRaw},
			}, resp)
			if resp.Diagnostics.HasError() {
				t.Fatalf("ModifyPlan: %v", resp.Diagnostics)
			}
			var planned secretStoreModel
			if diags := resp.Plan.Get(ctx, &planned); diags.HasError() {
				t.Fatalf("read plan: %v", diags)
			}
			if tt.wantCorrection && !planned.Names.IsUnknown() {
				t.Fatalf("planned names = %v, want unknown for drift", planned.Names)
			}
			if !tt.wantCorrection && !resp.Plan.Raw.Equal(stateRaw) {
				t.Fatalf("plan changed without confirmed drift: %v", planned.Names)
			}
		})
	}
}

func TestSecretEdgeSameKeyRotationIsAlwaysWritten(t *testing.T) {
	stub := &secretEdgeClient{store: &client.SecretStore{ID: "st_1", Name: "store", Secrets: []string{"TOKEN"}}}
	r := &secretStoreResource{baseResource: baseResource{client: stub}}
	prior := secretEdgeStoreModel(map[string]string{"TOKEN": "old"}, []string{"TOKEN"})
	plan := secretEdgeStoreModel(map[string]string{"TOKEN": "new"}, []string{"TOKEN"})
	got, resp := secretEdgeRunUpdate(t, r, prior, plan)
	if resp.Diagnostics.HasError() {
		t.Fatalf("Update: %v", resp.Diagnostics)
	}
	want := map[string][]byte{"TOKEN": []byte("new")}
	if len(stub.values) != 1 || !reflect.DeepEqual(stub.values[0], want) {
		t.Fatalf("SetAllSecrets values = %#v, want %#v", stub.values, want)
	}
	if got.Secrets.Elements()["TOKEN"].(types.String).ValueString() != "new" {
		t.Fatalf("state secrets = %v, want rotated value", got.Secrets)
	}
}

func TestSecretEdgeAmbiguousSetAllRetryConverges(t *testing.T) {
	stub := &secretEdgeClient{
		store:        &client.SecretStore{ID: "st_1", Name: "store", Secrets: []string{"TOKEN"}},
		failFirstSet: true,
	}
	r := &secretStoreResource{baseResource: baseResource{client: stub}}
	prior := secretEdgeStoreModel(map[string]string{"TOKEN": "old"}, []string{"TOKEN"})
	plan := secretEdgeStoreModel(map[string]string{"TOKEN": "new"}, []string{"TOKEN"})

	partial, resp := secretEdgeRunUpdate(t, r, prior, plan)
	if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Detail(), "refresh before retrying") {
		t.Fatalf("diagnostics = %v, want ambiguous-write guidance", resp.Diagnostics)
	}
	if !partial.Secrets.IsNull() {
		t.Fatalf("partial secrets = %v, want null because names cannot confirm a rotated value", partial.Secrets)
	}

	// Retry with the null values left by the failed apply and the resolved
	// configuration, not with the stale pre-failure value.
	converged, resp := secretEdgeRunUpdate(t, r, partial, plan)
	if resp.Diagnostics.HasError() {
		t.Fatalf("retry Update: %v", resp.Diagnostics)
	}
	if got := converged.Secrets.Elements()["TOKEN"].(types.String).ValueString(); got != "new" {
		t.Fatalf("retry secrets = %v, want new value", converged.Secrets)
	}
	if !secretNamesEqual(converged.Secrets, converged.Names) {
		t.Fatalf("retry names = %v, want configured keys", converged.Names)
	}
	wantValues := []map[string][]byte{{"TOKEN": []byte("new")}, {"TOKEN": []byte("new")}}
	if !reflect.DeepEqual(stub.values, wantValues) {
		t.Fatalf("SetAllSecrets values = %#v, want %#v", stub.values, wantValues)
	}
	wantCalls := "update,set,get,update,set"
	if got := strings.Join(stub.calls, ","); got != wantCalls {
		t.Fatalf("RPCs = %s, want %s", got, wantCalls)
	}
}

func TestSecretEdgeNestedUnknownSecretFilesR19(t *testing.T) {
	ctx := context.Background()
	fileType := secretFileObjectType().(types.ObjectType).AttrTypes
	attributes := func(user types.String) map[string]attr.Value {
		return map[string]attr.Value{
			"path": types.StringValue("/run/secrets/token"), "secret": types.StringValue("st_1/TOKEN"),
			"mode": types.StringNull(), "user": user,
		}
	}
	state := types.ListValueMust(secretFileObjectType(), []attr.Value{
		types.ObjectValueMust(fileType, attributes(types.StringValue(""))),
	})
	plans := map[string]types.List{
		"unknown object": types.ListValueMust(secretFileObjectType(), []attr.Value{types.ObjectUnknown(fileType)}),
	}
	for _, attribute := range []string{"path", "secret", "mode", "user"} {
		attrs := attributes(types.StringNull())
		attrs[attribute] = types.StringUnknown()
		plans["unknown "+attribute] = types.ListValueMust(secretFileObjectType(), []attr.Value{
			types.ObjectValueMust(fileType, attrs),
		})
	}
	for name, plan := range plans {
		t.Run(name, func(t *testing.T) {
			if secretFilesDifferOnlyByEmptyUser(plan, state) {
				t.Fatal("nested-unknown files were treated as differing only by an empty user")
			}
			resp := &planmodifier.ListResponse{PlanValue: plan}
			requiresReplaceUnlessEmptyOrEmptyUser{}.PlanModifyList(ctx, planmodifier.ListRequest{
				StateValue: state, ConfigValue: plan, PlanValue: plan, State: machineObject(true),
			}, resp)
			if !resp.RequiresReplace {
				t.Fatal("nested-unknown secret_files planned an in-place update")
			}
		})
	}
}

func secretEdgeMachinePlan(ctx context.Context) machineModel {
	plan := machineState(ctx, &client.Machine{
		ID: "mch_1", Kind: "oci", Phase: "running", WantedPhase: "running",
		CPUs: 1, MemoryBytes: 1024, BootDiskID: "dsk_1",
	}, nil, nil)
	plan.ID = types.StringNull()
	plan.Phase = types.StringNull()
	plan.On = types.StringNull()
	plan.IPAddress = types.StringNull()
	plan.Name = types.StringNull()
	plan.Labels = types.MapNull(types.StringType)
	plan.Tags = types.ListNull(types.StringType)
	plan.MaxCPUs = types.Int64Null()
	plan.MaxMemory = types.Int64Null()
	plan.EgressAll = types.BoolValue(true)
	plan.EgressRules = types.ListNull(egressRuleObjectType())
	return plan
}

func secretEdgeRunMachineCreate(t *testing.T, r *machineResource, plan machineModel) *resource.CreateResponse {
	t.Helper()
	ctx := context.Background()
	sch := schemaOf(t, r)
	planned := tfsdk.Plan{Schema: sch}
	if diags := planned.Set(ctx, plan); diags.HasError() {
		t.Fatalf("plan: %v", diags)
	}
	resp := &resource.CreateResponse{State: tfsdk.State{
		Schema: sch,
		Raw:    tftypes.NewValue(sch.Type().TerraformType(ctx), nil),
	}}
	r.Create(ctx, resource.CreateRequest{
		Config: tfsdk.Config{Schema: sch, Raw: planned.Raw},
		Plan:   planned,
	}, resp)
	return resp
}

func TestSecretEdgeInvalidNestedSecretFilesMakeNoRPC(t *testing.T) {
	fileType := secretFileObjectType().(types.ObjectType).AttrTypes
	for _, tt := range []struct {
		name        string
		secret      types.String
		wantSummary string
	}{
		{name: "unknown reference", secret: types.StringUnknown()},
		{name: "null reference", secret: types.StringNull()},
		{name: "malformed reference", secret: types.StringValue("not-a-reference"), wantSummary: "Invalid secret reference"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			plan := secretEdgeMachinePlan(context.Background())
			plan.SecretFiles = types.ListValueMust(secretFileObjectType(), []attr.Value{types.ObjectValueMust(fileType, map[string]attr.Value{
				"path": types.StringValue("/run/secrets/token"), "secret": tt.secret,
				"mode": types.StringNull(), "user": types.StringNull(),
			})})
			stub := &reviewCallClient{t: t}
			r := &machineResource{}
			configure(t, r, stub)
			resp := secretEdgeRunMachineCreate(t, r, plan)
			if !resp.Diagnostics.HasError() {
				t.Fatal("Create accepted invalid nested secret_files")
			}
			if tt.wantSummary != "" && !strings.Contains(resp.Diagnostics.Errors()[0].Summary(), tt.wantSummary) {
				t.Fatalf("diagnostics = %v, want %q", resp.Diagnostics, tt.wantSummary)
			}
			if len(stub.calls) != 0 {
				t.Fatalf("RPCs after invalid nested secret_files: %v", stub.calls)
			}
		})
	}
}

// secretEdgeSSHClient records authorize and both lookup scopes. Create must
// never turn a duplicate into an adoption lookup.
type secretEdgeSSHClient struct {
	client.Client
	calls        []string
	authorizeErr error
	authorized   *client.SSHKey
	held         []*client.SSHKey
	heldErr      error
	revokeErr    error
	revoked      []string
}

func (c *secretEdgeSSHClient) RevokeSSHKey(_ context.Context, gateway, id string) error {
	c.calls = append(c.calls, "revoke:"+gateway+":"+id)
	if c.revokeErr != nil {
		return c.revokeErr
	}
	c.revoked = append(c.revoked, id)
	return nil
}

func (c *secretEdgeSSHClient) AuthorizeSSHKey(_ context.Context, gateway, key string, users []string, d client.Described) (*client.SSHKey, error) {
	c.calls = append(c.calls, "authorize:"+gateway+":"+key+":"+strings.Join(users, ",")+":"+secretEdgeStringValue(d.Name))
	if c.authorizeErr != nil {
		return c.authorized, c.authorizeErr
	}
	if c.authorized != nil {
		return c.authorized, nil
	}
	return &client.SSHKey{ID: "shk_new", Gateway: gateway, Key: key, Users: users, Name: secretEdgeStringValue(d.Name)}, nil
}

func (c *secretEdgeSSHClient) GetSSHKey(_ context.Context, gateway, idOrKey string) ([]*client.SSHKey, error) {
	c.calls = append(c.calls, "get:"+gateway+":"+idOrKey)
	if c.heldErr != nil {
		return nil, c.heldErr
	}
	return c.held, nil
}

func (c *secretEdgeSSHClient) FindSSHKey(_ context.Context, id string) (*client.SSHKey, error) {
	c.calls = append(c.calls, "find:"+id)
	return nil, errors.New("unexpected cross-gateway lookup")
}

func secretEdgeDuplicateError(t *testing.T) error {
	t.Helper()
	return secretEdgeDuplicateErrorWithID(t, "shk_old")
}

func secretEdgeDuplicateErrorWithID(t *testing.T, id string) error {
	t.Helper()
	st := status.New(codes.FailedPrecondition, "duplicate key")
	withDetail, err := st.WithDetails(&clusterpb.KeyTwice{Key: id})
	if err != nil {
		t.Fatalf("add KeyTwice detail: %v", err)
	}
	return fmt.Errorf("authorize ssh key: %w", withDetail.Err())
}

func secretEdgeSSHPlan(key string, users []string, name types.String) sshKeyModel {
	userValues := make([]attr.Value, len(users))
	for i, user := range users {
		userValues[i] = types.StringValue(user)
	}
	return sshKeyModel{
		ID: types.StringUnknown(), GatewayID: types.StringValue("gtw_a"), PublicKey: types.StringValue(key),
		Fingerprint: types.StringUnknown(), Users: types.ListValueMust(types.StringType, userValues), Name: name,
	}
}

func secretEdgeRunSSHCreate(t *testing.T, r *sshKeyResource, plan sshKeyModel) *resource.CreateResponse {
	t.Helper()
	ctx := context.Background()
	sch := schemaOf(t, r)
	planned := tfsdk.Plan{Schema: sch}
	if diags := planned.Set(ctx, plan); diags.HasError() {
		t.Fatalf("plan: %v", diags)
	}
	resp := &resource.CreateResponse{State: tfsdk.State{
		Schema: sch,
		Raw:    tftypes.NewValue(sch.Type().TerraformType(ctx), nil),
	}}
	r.Create(ctx, resource.CreateRequest{
		Config: tfsdk.Config{Schema: sch, Raw: planned.Raw},
		Plan:   planned,
	}, resp)
	return resp
}

// secretEdgeRunSSHUpdate drives Update the way secretEdgeRunSSHCreate drives
// Create: the Update path's authorize behaves like create's, with adoption.
func secretEdgeRunSSHUpdate(t *testing.T, r *sshKeyResource, plan sshKeyModel) *resource.UpdateResponse {
	t.Helper()
	ctx := context.Background()
	sch := schemaOf(t, r)
	planned := tfsdk.Plan{Schema: sch}
	if diags := planned.Set(ctx, plan); diags.HasError() {
		t.Fatalf("plan: %v", diags)
	}
	resp := &resource.UpdateResponse{State: tfsdk.State{
		Schema: sch,
		Raw:    tftypes.NewValue(sch.Type().TerraformType(ctx), nil),
	}}
	r.Update(ctx, resource.UpdateRequest{
		Config: tfsdk.Config{Schema: sch, Raw: planned.Raw},
		Plan:   planned,
	}, resp)
	return resp
}

func TestSecretEdgeSSHCreateRefusesDuplicateWithoutAdoption(t *testing.T) {
	const material = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAI"
	for _, tt := range []struct {
		name    string
		key     string
		users   []string
		keyName types.String
	}{
		{name: "comment-only identity", key: material + " new-comment", users: []string{"ubuntu"}, keyName: types.StringValue("old")},
		{name: "users change with same material", key: material + " deploy", users: []string{"root"}, keyName: types.StringValue("old")},
		{name: "name change with same material", key: material + " deploy", users: []string{"ubuntu"}, keyName: types.StringValue("new")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if !samePublicKey(tt.key, material+" predecessor-comment") {
				t.Fatal("test keys do not have identical type and material")
			}
			stub := &secretEdgeSSHClient{
				authorizeErr: secretEdgeDuplicateError(t),
				held:         []*client.SSHKey{{ID: "shk_old", Gateway: "gtw_a", Key: material + " old-comment"}},
			}
			r := &sshKeyResource{baseResource: baseResource{client: stub}}
			resp := secretEdgeRunSSHCreate(t, r, secretEdgeSSHPlan(tt.key, tt.users, tt.keyName))
			if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Detail(), "Refusing to adopt it during create") {
				t.Fatalf("diagnostics = %v, want create duplicate refusal", resp.Diagnostics)
			}
			detail := resp.Diagnostics.Errors()[0].Detail()
			for _, want := range []string{"shk_old", "gtw_a|shk_old", "Verify that you own", "no predecessor still needs it", "Alternatively, import"} {
				if !strings.Contains(detail, want) {
					t.Errorf("diagnostic %q does not contain %q", detail, want)
				}
			}
			if !resp.State.Raw.IsNull() {
				t.Fatal("duplicate create wrote state")
			}
			wantCall := "authorize:gtw_a:" + tt.key + ":" + strings.Join(tt.users, ",") + ":" + tt.keyName.ValueString()
			if !reflect.DeepEqual(stub.calls, []string{wantCall}) {
				t.Fatalf("RPCs = %v, want only %q and no adoption lookup", stub.calls, wantCall)
			}
		})
	}
}

func TestSecretEdgeSSHCreateDuplicateGuidanceAndGatewayIdentity(t *testing.T) {
	const key = "ssh-ed25519 AAAA deploy"
	t.Run("empty duplicate ID uses generic refusal", func(t *testing.T) {
		stub := &secretEdgeSSHClient{authorizeErr: secretEdgeDuplicateErrorWithID(t, "")}
		r := &sshKeyResource{baseResource: baseResource{client: stub}}
		resp := secretEdgeRunSSHCreate(t, r, secretEdgeSSHPlan(key, nil, types.StringNull()))
		if !resp.Diagnostics.HasError() {
			t.Fatal("duplicate create succeeded")
		}
		detail := resp.Diagnostics.Errors()[0].Detail()
		if !strings.Contains(detail, "Refusing to adopt it during create") || strings.Contains(detail, "|") || strings.Contains(detail, "import the existing key with ID") {
			t.Fatalf("empty-ID diagnostic = %q, want generic refusal without malformed import ID", detail)
		}
		if !resp.State.Raw.IsNull() || len(stub.calls) != 1 || !strings.HasPrefix(stub.calls[0], "authorize:gtw_a:") {
			t.Fatalf("state/RPCs = %v/%v, want null state and authorize only", resp.State.Raw, stub.calls)
		}
	})

	t.Run("gateway is passed unchanged", func(t *testing.T) {
		stub := &secretEdgeSSHClient{}
		r := &sshKeyResource{baseResource: baseResource{client: stub}}
		plan := secretEdgeSSHPlan("  "+key+"\n", nil, types.StringNull())
		plan.GatewayID = types.StringValue(" gtw_a ")
		resp := secretEdgeRunSSHCreate(t, r, plan)
		if resp.Diagnostics.HasError() {
			t.Fatalf("Create: %v", resp.Diagnostics)
		}
		want := []string{"authorize: gtw_a :" + key + "::"}
		if !reflect.DeepEqual(stub.calls, want) {
			t.Fatalf("RPCs = %q, want exact gateway and existing public-key trimming %q", stub.calls, want)
		}
		var got sshKeyModel
		if diags := resp.State.Get(context.Background(), &got); diags.HasError() {
			t.Fatalf("state: %v", diags)
		}
		if got.GatewayID.ValueString() != " gtw_a " {
			t.Fatalf("state gateway = %q, want unchanged RPC gateway", got.GatewayID.ValueString())
		}
		if got.PublicKey.ValueString() != "  "+key+"\n" {
			t.Fatalf("state public key = %q, want configured text preserved", got.PublicKey.ValueString())
		}
	})
}

func secretEdgeRunSSHAuthorize(t *testing.T, r *sshKeyResource, plan sshKeyModel, allowAdopt bool) *resource.UpdateResponse {
	t.Helper()
	ctx := context.Background()
	sch := schemaOf(t, r)
	planned := tfsdk.Plan{Schema: sch}
	if diags := planned.Set(ctx, plan); diags.HasError() {
		t.Fatalf("plan: %v", diags)
	}
	resp := &resource.UpdateResponse{State: tfsdk.State{Schema: sch, Raw: planned.Raw}}
	r.authorize(ctx, plan, plan, &resp.Diagnostics, &resp.State, allowAdopt)
	return resp
}

func TestSecretEdgeSSHAuthorizeIdentityGuards(t *testing.T) {
	const key = "ssh-ed25519 AAAA deploy"
	for _, tt := range []struct {
		name       string
		authorized *client.SSHKey
		held       []*client.SSHKey
		authorize  error
		plan       func(sshKeyModel) sshKeyModel
		want       string
	}{
		{
			name:       "update returned a different ID",
			authorized: &client.SSHKey{ID: "shk_other", Gateway: "gtw_a", Key: key},
			plan:       func(p sshKeyModel) sshKeyModel { p.ID = types.StringValue("shk_expected"); return p },
			want:       "planned shk_expected",
		},
		{
			name: "adoption users conflict", authorize: secretEdgeDuplicateError(t),
			held: []*client.SSHKey{{ID: "shk_old", Gateway: "gtw_a", Key: key, Users: []string{"root"}}},
			want: "SSH key adoption conflict",
		},
		{
			name: "adoption name conflict", authorize: secretEdgeDuplicateError(t),
			held: []*client.SSHKey{{ID: "shk_old", Gateway: "gtw_a", Key: key, Users: []string{"ubuntu"}, Name: "other"}},
			want: "SSH key adoption conflict",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			plan := secretEdgeSSHPlan(key, []string{"ubuntu"}, types.StringValue("deploy"))
			plan.ID = types.StringValue("shk_old")
			if tt.plan != nil {
				plan = tt.plan(plan)
			}
			stub := &secretEdgeSSHClient{authorized: tt.authorized, held: tt.held, authorizeErr: tt.authorize}
			r := &sshKeyResource{baseResource: baseResource{client: stub}}
			resp := secretEdgeRunSSHAuthorize(t, r, plan, true)
			if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Detail()+resp.Diagnostics.Errors()[0].Summary(), tt.want) {
				t.Fatalf("diagnostics = %v, want %q", resp.Diagnostics, tt.want)
			}
		})
	}

	t.Run("matching adoption succeeds", func(t *testing.T) {
		plan := secretEdgeSSHPlan(key, []string{"ubuntu"}, types.StringValue("deploy"))
		plan.ID = types.StringValue("shk_old")
		stub := &secretEdgeSSHClient{
			authorizeErr: secretEdgeDuplicateError(t),
			held:         []*client.SSHKey{{ID: "shk_old", Gateway: "gtw_a", Key: key, Users: []string{"ubuntu"}, Name: "deploy"}},
		}
		r := &sshKeyResource{baseResource: baseResource{client: stub}}
		resp := secretEdgeRunSSHAuthorize(t, r, plan, true)
		if resp.Diagnostics.HasError() {
			t.Fatalf("matching adoption: %v", resp.Diagnostics)
		}
		var got sshKeyModel
		if diags := resp.State.Get(context.Background(), &got); diags.HasError() || got.ID.ValueString() != "shk_old" {
			t.Fatalf("state = %+v, %v", got, diags)
		}
	})
}

func TestSecretEdgeSSHLookupStaysAtConfiguredGateway(t *testing.T) {
	stub := &secretEdgeSSHClient{held: []*client.SSHKey{{ID: "shk_a", Gateway: "gtw_a", Key: "ssh-ed25519 AAAA deploy"}}}
	r := &sshKeyResource{baseResource: baseResource{client: stub}}
	state := secretEdgeSSHPlan("ssh-ed25519 AAAA deploy", nil, types.StringNull())
	state.ID = types.StringValue("shk_a")
	got, err := r.find(context.Background(), state)
	if err != nil || got.ID != "shk_a" {
		t.Fatalf("find = %+v, %v, want scoped key", got, err)
	}
	if !reflect.DeepEqual(stub.calls, []string{"get:gtw_a:shk_a"}) {
		t.Fatalf("RPCs = %v, want the stored ID at the configured gateway", stub.calls)
	}

	// Import-shaped state may carry an ID-shaped public_key field rather than
	// key text; it must still use the gateway-scoped ID lookup, never the
	// cross-gateway search.
	stub.calls = nil
	state.PublicKey = types.StringValue("shk_a")
	got, err = r.find(context.Background(), state)
	if err != nil || got.ID != "shk_a" {
		t.Fatalf("find by ID = %+v, %v, want scoped key", got, err)
	}
	if !reflect.DeepEqual(stub.calls, []string{"get:gtw_a:shk_a"}) {
		t.Fatalf("RPCs = %v, want only gateway-scoped ID lookup", stub.calls)
	}
}

// An authorize that errored *after* the cluster created the key must not
// orphan that key: it is revoked before the error is reported, so a retry
// starts from a gateway that holds no half-made grant. When the revoke
// itself fails, the error names the key and the gateway to clean up.
func TestSecretEdgeSSHAuthorizeFailureRevokesMadeKey(t *testing.T) {
	const key = "ssh-ed25519 AAAA orphan-test"
	run := func(t *testing.T, revokeErr error) (*diag.Diagnostics, *secretEdgeSSHClient) {
		t.Helper()
		stub := &secretEdgeSSHClient{
			authorizeErr: errors.New("authorize accepted, but the answer was lost"),
			authorized:   &client.SSHKey{ID: "shk_halfmade", Gateway: "gtw_a", Key: key},
			revokeErr:    revokeErr,
		}
		r := &sshKeyResource{baseResource: baseResource{client: stub}}
		resp := secretEdgeRunSSHCreate(t, r, secretEdgeSSHPlan(key, []string{"deploy"}, types.StringValue("deploy")))
		return &resp.Diagnostics, stub
	}

	t.Run("revoke succeeds", func(t *testing.T) {
		diags, stub := run(t, nil)
		if !diags.HasError() {
			t.Fatal("create reported no error, want the authorize failure")
		}
		if !slices.Contains(stub.calls, "revoke:gtw_a:shk_halfmade") {
			t.Fatalf("RPCs = %v, want the half-made key revoked", stub.calls)
		}
		summary := diags.Errors()[0].Detail()
		if !strings.Contains(summary, "revoked") {
			t.Errorf("error detail = %q, want it to say the made key was revoked", summary)
		}
	})

	t.Run("revoke fails", func(t *testing.T) {
		diags, _ := run(t, errors.New("gateway busy"))
		if !diags.HasError() {
			t.Fatal("create reported no error, want the authorize failure")
		}
		summary := diags.Errors()[0].Detail()
		if !strings.Contains(summary, "shk_halfmade") || !strings.Contains(summary, "gtw_a") {
			t.Errorf("error detail = %q, want it to name the orphaned key and gateway", summary)
		}
	})
}

// A plain authorize failure (the cluster created nothing) revokes nothing:
// there is no key to clean up, and the error is the plain one.
func TestSecretEdgeSSHAuthorizePlainFailureRevokesNothing(t *testing.T) {
	const key = "ssh-ed25519 AAAA plain-fail"
	stub := &secretEdgeSSHClient{authorizeErr: errors.New("refused: bad key")}
	stub.authorized = nil
	r := &sshKeyResource{baseResource: baseResource{client: stub}}
	resp := secretEdgeRunSSHCreate(t, r, secretEdgeSSHPlan(key, []string{"deploy"}, types.StringValue("deploy")))
	if !resp.Diagnostics.HasError() {
		t.Fatal("create reported no error, want the authorize failure")
	}
	if slices.Contains(stub.calls, "revoke:gtw_a:shk_halfmade") || len(stub.revoked) != 0 {
		t.Errorf("RPCs = %v, want no revoke on a plain failure", stub.calls)
	}
}

// The Update path adopts a duplicate key out of the gateway; when that key
// was revoked out of band between plan and apply, the lookup answers
// NotFound — the error names the situation, not a retry loop, and never
// echoes the key text back.
func TestSecretEdgeSSHUpdateOldKeyMissingOutOfBand(t *testing.T) {
	const key = "ssh-ed25519 AAAA out-of-band"
	stub := &secretEdgeSSHClient{
		authorizeErr: secretEdgeDuplicateError(t),                       // gateway says: already there
		heldErr:      fmt.Errorf("get ssh key: %w", client.ErrNotFound), // ...but the key is gone now
	}
	r := &sshKeyResource{baseResource: baseResource{client: stub}}
	resp := secretEdgeRunSSHUpdate(t, r, secretEdgeSSHPlan(key, []string{"deploy"}, types.StringValue("deploy")))
	if !resp.Diagnostics.HasError() {
		t.Fatal("update reported no error, want the missing-key failure")
	}
	detail := resp.Diagnostics.Errors()[0].Detail()
	if strings.Contains(detail, key) {
		t.Errorf("error detail echoes the key text: %q", detail)
	}
	if !strings.Contains(detail, "revoked out of band") {
		t.Errorf("error detail = %q, want it to name the out-of-band revocation", detail)
	}
}

// The find error never carries the public key text: an error quoting a
// (possibly private-adjacent) key material would land in CI logs.
func TestSecretEdgeSSHFindErrorHoldsNoKeyText(t *testing.T) {
	const key = "ssh-ed25519 AAAA secret-material"
	stub := &secretEdgeSSHClient{held: []*client.SSHKey{
		{ID: "shk_a", Gateway: "gtw_a", Key: key},
		{ID: "shk_b", Gateway: "gtw_a", Key: key},
	}}
	r := &sshKeyResource{baseResource: baseResource{client: stub}}
	state := secretEdgeSSHPlan(key, nil, types.StringNull())
	state.ID = types.StringValue("shk_a")
	_, err := r.find(context.Background(), state)
	if err == nil {
		t.Fatal("find over two matching keys reported no error")
	}
	if strings.Contains(err.Error(), key) {
		t.Errorf("find error echoes the key text: %q", err)
	}
}
