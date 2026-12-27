package provider

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

// secretNameRe is the cluster's rule for a secret's name: a label-like token,
// since it also becomes an environment variable name or a file when used.
var secretNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)

type secretStoreResource struct{ baseResource }

type secretStoreModel struct {
	ID      types.String `tfsdk:"id"`
	Secrets types.Map    `tfsdk:"secrets"` // name -> value; sensitive, write-only
	Names   types.List   `tfsdk:"secret_names"`
	describedModel
}

func NewSecretStoreResource() resource.Resource { return &secretStoreResource{} }

func (r *secretStoreResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_secret_store"
}

func (r *secretStoreResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "A virtax secret store: named secret values that machines read as variables or " +
			"files, and that registry credentials sign in with. Values are write-only: the cluster " +
			"never returns them, so a read reports only secret_names. Changing secrets sets exactly " +
			"the given ones (Secret/SetAll); a secret left out is removed.",
		Attributes: mergeAttrs(describedAttrs(), map[string]schema.Attribute{
			"id": idAttr(),
			"secrets": schema.MapAttribute{
				Required:    true,
				Sensitive:   true,
				ElementType: types.StringType,
				Description: "Secret name to value. Every value is sensitive and never appears in plan " +
					"output; Terraform stores it in state, so encrypt the state at rest. A name must " +
					"start with a letter or _, and hold only letters, digits, _, . and -.",
			},
			"secret_names": schema.ListAttribute{
				Computed:    true,
				ElementType: types.StringType,
				PlanModifiers: []planmodifier.List{
					listplanmodifier.UseStateForUnknown(),
				},
				Description: "Names of the secrets the store holds now, as last read. Values are never returned.",
			},
		}),
	}
}

func (r *secretStoreResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientOf(req.ProviderData, &resp.Diagnostics)
}

func (r *secretStoreResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var cfg secretStoreModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() || cfg.Secrets.IsNull() || cfg.Secrets.IsUnknown() {
		return
	}
	// A value Terraform has not resolved yet (for example var.db_password) is
	// unknown inside an otherwise known map, and map[string]string cannot hold
	// it. Only the names are checked here, and a map's keys are always known,
	// so read them from the elements directly instead of converting the map.
	for name := range cfg.Secrets.Elements() {
		if !secretNameRe.MatchString(name) {
			resp.Diagnostics.AddAttributeError(path.Root("secrets"),
				"Invalid secret name",
				fmt.Sprintf("%q is not a valid secret name: start with a letter or _, then only letters, digits, _, . and -.", name))
		}
	}
}

func secretValues(ctx context.Context, m types.Map, diags *diag.Diagnostics) map[string][]byte {
	if m.IsNull() || m.IsUnknown() {
		return nil
	}
	var raw map[string]string
	diags.Append(m.ElementsAs(ctx, &raw, false)...)
	out := make(map[string][]byte, len(raw))
	for k, v := range raw {
		out[k] = []byte(v)
	}
	return out
}

func secretStoreState(ctx context.Context, s *client.SecretStore, prior *secretStoreModel) secretStoreModel {
	names := append([]string(nil), s.Secrets...)
	sort.Strings(names)
	m := secretStoreModel{
		ID:    types.StringValue(s.ID),
		Names: listValue(names),
		describedModel: describedModel{
			Name:   types.StringValue(s.Name),
			Labels: labelsValue(ctx, s.Labels),
			Tags:   listValue(s.Tags),
		},
	}
	if prior != nil {
		m.describedModel = m.describedModel.adoptEmpty(prior.describedModel)
	}
	// Values are never returned; keep what the configuration supplied.
	if prior != nil {
		m.Secrets = prior.Secrets
	} else {
		m.Secrets = types.MapNull(types.StringType)
	}
	return m
}

func (r *secretStoreResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan secretStoreModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	values := secretValues(ctx, plan.Secrets, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	s, err := r.client.CreateSecretStore(ctx, plan.toClient(ctx, &resp.Diagnostics), values)
	if err != nil {
		resp.Diagnostics.AddError("Create secret store failed", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, secretStoreState(ctx, s, &plan))...)
}

func (r *secretStoreResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state secretStoreModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// Keep the configured values (the API does not return them); refresh names.
	read(ctx, state.ID.ValueString(), r.client.GetSecretStore, "Read secret store failed",
		readState{&resp.Diagnostics, resp.State.RemoveResource, func(v any) diag.Diagnostics {
			return resp.State.Set(ctx, v.(secretStoreModel))
		}}, func(s *client.SecretStore) any { return secretStoreState(ctx, s, &state) })
}

func (r *secretStoreResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state secretStoreModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	s, err := r.client.UpdateSecretStore(ctx, plan.ID.ValueString(), plan.toClient(ctx, &resp.Diagnostics))
	if err != nil {
		resp.Diagnostics.AddError("Update secret store failed", err.Error())
		return
	}
	// Set exactly the configured secrets when the values changed.
	if !plan.Secrets.Equal(state.Secrets) {
		values := secretValues(ctx, plan.Secrets, &resp.Diagnostics)
		if resp.Diagnostics.HasError() {
			return
		}
		s, err = r.client.SetAllSecrets(ctx, plan.ID.ValueString(), values)
		if err != nil {
			resp.Diagnostics.AddError("Set secret values failed", err.Error())
			return
		}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, secretStoreState(ctx, s, &plan))...)
}

func (r *secretStoreResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state secretStoreModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	trackedDelete(ctx, state.ID.ValueString(), r.client.RemoveSecretStore, "Delete secret store failed", &resp.Diagnostics)
}

func (r *secretStoreResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

type registryCredentialResource struct{ baseResource }

type registryCredentialModel struct {
	ID          types.String `tfsdk:"id"`
	Registry    types.String `tfsdk:"registry"`
	Username    types.String `tfsdk:"username"`
	SecretStore types.String `tfsdk:"secret_store"`
	SecretName  types.String `tfsdk:"secret_name"`
	describedModel
}

func NewRegistryCredentialResource() resource.Resource { return &registryCredentialResource{} }

func (r *registryCredentialResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_registry_credential"
}

func (r *registryCredentialResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "A registry sign-in the cluster uses to pull private images. The password is not " +
			"held here: it points at a secret in a virtax_secret_store, so no password is ever in " +
			"plans or state, only the store and the secret's name.",
		Attributes: mergeAttrs(describedAttrs(), map[string]schema.Attribute{
			"id": idAttr(),
			"registry": schema.StringAttribute{
				Required:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Description:   "Registry as its images' names begin, e.g. ghcr.io or docker.io.",
			},
			"username": schema.StringAttribute{
				Required:    true,
				Validators:  []validator.String{nonEmptyString{hint: "the cluster requires a value"}},
				Description: "The user to sign in as. The cluster requires one, so it cannot be empty.",
			},
			"secret_store": schema.StringAttribute{
				Required:    true,
				Description: "ID of the virtax_secret_store that holds the password secret.",
			},
			"secret_name": schema.StringAttribute{
				Required:    true,
				Description: "Name of the secret in that store that holds the password.",
			},
		}),
	}
}

func (r *registryCredentialResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientOf(req.ProviderData, &resp.Diagnostics)
}

func registryCredentialState(ctx context.Context, c *client.RegistryCredential, prior *registryCredentialModel) registryCredentialModel {
	m := registryCredentialModel{
		ID:          types.StringValue(c.ID),
		Registry:    types.StringValue(c.Registry),
		Username:    types.StringValue(c.Username),
		SecretStore: optionalString(c.Password.Store),
		SecretName:  optionalString(c.Password.Name),
		describedModel: describedModel{
			Name:   types.StringValue(c.Name),
			Labels: labelsValue(ctx, c.Labels),
			Tags:   listValue(c.Tags),
		},
	}
	if prior != nil {
		m.describedModel = m.describedModel.adoptEmpty(prior.describedModel)
	}
	return m
}

func (r *registryCredentialResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan registryCredentialModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	ref := client.SecretRef{Store: plan.SecretStore.ValueString(), Name: plan.SecretName.ValueString()}
	c, err := r.client.CreateRegistryCredential(ctx, plan.Registry.ValueString(), plan.Username.ValueString(),
		ref, plan.toClient(ctx, &resp.Diagnostics))
	if err != nil {
		resp.Diagnostics.AddError("Create registry credential failed", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, registryCredentialState(ctx, c, &plan))...)
}

func (r *registryCredentialResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state registryCredentialModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	read(ctx, state.ID.ValueString(), r.client.GetRegistryCredential, "Read registry credential failed",
		readState{&resp.Diagnostics, resp.State.RemoveResource, func(v any) diag.Diagnostics {
			return resp.State.Set(ctx, v.(registryCredentialModel))
		}}, func(c *client.RegistryCredential) any { return registryCredentialState(ctx, c, &state) })
}

func (r *registryCredentialResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state registryCredentialModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var password *client.SecretRef
	if !plan.SecretStore.Equal(state.SecretStore) || !plan.SecretName.Equal(state.SecretName) {
		password = &client.SecretRef{Store: plan.SecretStore.ValueString(), Name: plan.SecretName.ValueString()}
	}
	var username *string
	if !plan.Username.Equal(state.Username) {
		value := plan.Username.ValueString()
		username = &value
	}
	c, err := r.client.UpdateRegistryCredential(ctx, plan.ID.ValueString(), username, password,
		plan.toClient(ctx, &resp.Diagnostics))
	if err != nil {
		resp.Diagnostics.AddError("Update registry credential failed", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, registryCredentialState(ctx, c, &plan))...)
}

func (r *registryCredentialResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state registryCredentialModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	trackedDelete(ctx, state.ID.ValueString(), r.client.RemoveRegistryCredential, "Delete registry credential failed", &resp.Diagnostics)
}

func (r *registryCredentialResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importByNameOrID(ctx, "registry credential", req.ID, r.client.ListRegistryCredentials,
		func(v *client.RegistryCredential) string { return v.ID },
		func(v *client.RegistryCredential) string { return v.Name }, resp)
}

type sshKeyResource struct{ baseResource }

type sshKeyModel struct {
	ID          types.String `tfsdk:"id"`
	GatewayID   types.String `tfsdk:"gateway_id"`
	PublicKey   types.String `tfsdk:"public_key"`
	Fingerprint types.String `tfsdk:"fingerprint"`
	Users       types.List   `tfsdk:"users"`
	Name        types.String `tfsdk:"name"`
}

func NewSSHKeyResource() resource.Resource { return &sshKeyResource{} }

func (r *sshKeyResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_ssh_key"
}

func (r *sshKeyResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "A public SSH key authorized at a virtax SSH gateway, so it may sign in to the " +
			"gateway's machine. A gateway has each key once: where the key is already there, the " +
			"resource adopts it, and destroying the resource revokes it.",
		Attributes: map[string]schema.Attribute{
			"id": idAttr(),
			"gateway_id": schema.StringAttribute{
				Optional:      true,
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Description: "ID of the SSH gateway (vx gateway create). A key belongs to the " +
					"gateway, so moving it to another gateway replaces it.",
			},
			"public_key": schema.StringAttribute{
				Required:      true,
				PlanModifiers: []planmodifier.String{publicKeyText{}, stringplanmodifier.RequiresReplace()},
				Description:   "The public key, as in id_ed25519.pub (\"ssh-ed25519 AAAA… comment\").",
			},
			"users": schema.ListAttribute{
				Optional:      true,
				Computed:      true,
				ElementType:   types.StringType,
				PlanModifiers: []planmodifier.List{requiresReplaceUnlessEmpty{}, listplanmodifier.UseStateForUnknown()},
				Description: "Users inside the machine the key may sign in as. Omit for any user. " +
					"Forces replacement when changed: the cluster fixes a key's users when it is authorized.",
			},
			"name": schema.StringAttribute{
				Optional:      true,
				Computed:      true,
				PlanModifiers: []planmodifier.String{requiresReplaceUnlessEmptyString{}, stringplanmodifier.UseStateForUnknown()},
				Description: "What to call the key. Forces replacement when changed: the cluster " +
					"fixes a key's name when it is authorized. An explicitly empty name is the " +
					"cluster's no-name and is kept, not replaced for.",
			},
			"fingerprint": schema.StringAttribute{
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
				Description:   "The key's SHA256 fingerprint, as the cluster reports it.",
			},
		},
	}
}

func (r *sshKeyResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientOf(req.ProviderData, &resp.Diagnostics)
}

// sshKeyState takes the key and its gateway_id from the cluster, not from
// prior state: the cluster returns the gateway inside the key, and import
// should write what it found rather than leave gateway_id null for the config
// to fill in (that is a non-empty plan right after an import). A configured
// (or previously read) public_key is kept as it is written, since the cluster
// trims the text and Terraform wants what the configuration holds.
func sshKeyState(ctx context.Context, k *client.SSHKey, publicKey types.String, prior *sshKeyModel) sshKeyModel {
	m := sshKeyModel{
		ID:          types.StringValue(k.ID),
		GatewayID:   types.StringValue(k.Gateway),
		PublicKey:   publicKey,
		Fingerprint: types.StringValue(k.Fingerprint),
		Users:       listValue(k.Users),
		Name:        optionalString(k.Name),
	}
	if publicKey.ValueString() == "" {
		m.PublicKey = types.StringValue(k.Key)
	}
	if prior != nil {
		// The cluster reports no users/name for "any user"/no name, which is
		// also what an explicitly empty configuration asks for; keep that.
		m.Users = adoptEmptyList(m.Users, prior.Users)
		m.Name = adoptEmptyString(m.Name, prior.Name)
	}
	return m
}

func (r *sshKeyResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan sshKeyModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	r.authorize(ctx, plan, &resp.Diagnostics, &resp.State)
}

// authorize authorizes the key, or, when the cluster already holds it (a
// gateway keeps one copy of a key and refuses another), returns the key it
// has so the resource adopts it.
func (r *sshKeyResource) authorize(ctx context.Context, plan sshKeyModel, diags *diag.Diagnostics, state *tfsdk.State) {
	gateway, key := plan.GatewayID.ValueString(), strings.TrimSpace(plan.PublicKey.ValueString())
	k, err := r.client.AuthorizeSSHKey(ctx, gateway, key, listStrings(ctx, plan.Users, diags),
		client.Described{Name: namePtr(plan.Name)})
	if err != nil && !alreadyThere(err) {
		diags.AddError("Authorize SSH key failed", err.Error())
		return
	}
	if err != nil {
		held, ferr := r.client.GetSSHKey(ctx, gateway, key)
		if ferr != nil {
			diags.AddError("Authorize SSH key failed", err.Error())
			return
		}
		k = held[0]
		diags.AddWarning("The gateway already had this key",
			fmt.Sprintf("Gateway %s held this key as %s%s, so the resource adopts it as it is: its "+
				"users and name are the cluster's, not this resource's.", k.Gateway, k.ID, keyUsers(k)))
	}
	diags.Append(state.Set(ctx, sshKeyState(ctx, k, plan.PublicKey, &plan))...)
}

// Read refreshes the key from the cluster and drops it from state when it was
// revoked with vx. It finds the key by its text at its gateway, or by its id
// across the gateways right after an import.
func (r *sshKeyResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state sshKeyModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	k, err := r.find(ctx, state)
	if gone(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Read SSH key failed", err.Error())
		return
	}
	// Keep the key text as state has it when the cluster holds that key: the
	// configuration may carry a trailing newline (file(id_ed25519.pub)) that
	// the cluster drops. An import by the key's id leaves the id here, so the
	// found key's text replaces it.
	key := state.PublicKey
	if strings.TrimSpace(key.ValueString()) != k.Key {
		key = types.StringNull()
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, sshKeyState(ctx, k, key, &state))...)
}

// find is the key at its gateway, by its text (the id is the cluster's), or,
// with no gateway to go by right after an import, by the id across gateways.
func (r *sshKeyResource) find(ctx context.Context, state sshKeyModel) (*client.SSHKey, error) {
	gateway, key := state.GatewayID.ValueString(), strings.TrimSpace(state.PublicKey.ValueString())
	if gateway != "" && key != "" && !strings.HasPrefix(key, "shk_") {
		keys, err := r.client.GetSSHKey(ctx, gateway, key)
		if err != nil {
			return nil, err
		}
		return keys[0], nil
	}
	// No key text to go by: the public_key holds the shk_ id (an import by id)
	// or state has the id, so the key is named across gateways.
	id := state.ID.ValueString()
	if id == "" && strings.HasPrefix(key, "shk_") {
		id = key
	}
	return r.client.FindSSHKey(ctx, id)
}

func (r *sshKeyResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	// A key is what the cluster stores, users and name included: the only
	// in-place change is adoption of the cluster's key again, and every other
	// change replaces the resource.
	var plan sshKeyModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	r.authorize(ctx, plan, &resp.Diagnostics, &resp.State)
}

func (r *sshKeyResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state sshKeyModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	k, err := r.find(ctx, state)
	if gone(err) {
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Delete SSH key failed", err.Error())
		return
	}
	if err := r.client.RevokeSSHKey(ctx, k.Gateway, k.ID); err != nil && !gone(err) {
		resp.Diagnostics.AddError("Revoke SSH key failed", err.Error())
	}
}

// ImportState takes "GATEWAY_ID|KEY", KEY being the key's shk_ id or its
// public key text, and writes the key as the cluster has it.
func (r *sshKeyResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	gateway, key, err := splitGatewayKey(req.ID)
	if err != nil {
		resp.Diagnostics.AddError("Import virtax_ssh_key failed", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, sshKeyModel{
		ID:          types.StringUnknown(),
		GatewayID:   types.StringValue(gateway),
		PublicKey:   types.StringValue(key),
		Fingerprint: types.StringUnknown(),
		Users:       types.ListUnknown(types.StringType),
		Name:        types.StringUnknown(),
	})...)
}

func splitGatewayKey(id string) (gateway, key string, err error) {
	for i := 0; i < len(id); i++ {
		// The public key text itself holds no "|" or ":".
		if id[i] == '|' || id[i] == ':' {
			return id[:i], id[i+1:], nil
		}
	}
	return "", "", fmt.Errorf("give GATEWAY_ID|KEY, the gateway id and the key's shk_ id or public key separated by \"|\"")
}

// alreadyThere reports a gateway that holds this key already, as the cluster
// answers it: the KeyTwice detail, which the API carries as FailedPrecondition.
func alreadyThere(err error) bool {
	return status.Code(err) == codes.FailedPrecondition
}

// publicKeyText keeps the configured spelling of the key ("… comment\n" from
// file(id_ed25519.pub)) in place of the cluster's trimmed copy, so only a
// change of key replaces it.
type publicKeyText struct{}

func (publicKeyText) Description(context.Context) string {
	return "Keeps the configured key text."
}

func (publicKeyText) MarkdownDescription(ctx context.Context) string {
	return publicKeyText{}.Description(ctx)
}

func (publicKeyText) PlanModifyString(ctx context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	if !req.StateValue.IsNull() && strings.TrimSpace(req.ConfigValue.ValueString()) == strings.TrimSpace(req.StateValue.ValueString()) {
		resp.PlanValue = req.StateValue
	}
}

func keyUsers(k *client.SSHKey) string {
	if k.Name == "" && len(k.Users) == 0 {
		return ""
	}
	return fmt.Sprintf(" (name %q, as %s)", k.Name, strings.Join(k.Users, ", "))
}
