package provider

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	clusterpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/clusterpb"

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
	Secrets types.Map    `tfsdk:"secrets"` // name -> value; sensitive; stored in state, never returned by the cluster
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
				Description: "Secret name to value. Every value is sensitive and hidden from Terraform's " +
					"normal plan/output rendering; Terraform stores it in state, so encrypt the state at rest. A name must " +
					"start with a letter or _, and hold only letters, digits, _, . and -.",
			},
			"secret_names": schema.ListAttribute{
				Computed:    true,
				ElementType: types.StringType,
				Description: "Names of the secrets the store holds now, as last read. Values are never returned. " +
					"Left unknown on an update that can change the key set, so the apply result is not " +
					"pinned to the old list; stable membership is reported as a sorted known list.",
			},
		}),
	}
}

func (r *secretStoreResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientOf(req.ProviderData, &resp.Diagnostics)
}

// ModifyPlan leaves secret_names unknown when the configured key set can
// change. With stable known membership, it restores the canonical configured
// names so a value rotation or metadata update does not leave them unknown.
func (r *secretStoreResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() || req.State.Raw.IsNull() {
		return
	}
	var cfg, state secretStoreModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	stable := !cfg.Secrets.IsNull() && !cfg.Secrets.IsUnknown() &&
		!state.Secrets.IsNull() && !state.Secrets.IsUnknown() &&
		!state.Names.IsUnknown() &&
		secretKeysEqual(cfg.Secrets, state.Secrets) && secretNamesEqual(cfg.Secrets, state.Names)
	var plan secretStoreModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !stable {
		plan.Names = types.ListUnknown(types.StringType)
	} else {
		names := make([]string, 0, len(cfg.Secrets.Elements()))
		for name := range cfg.Secrets.Elements() {
			names = append(names, name)
		}
		sort.Strings(names)
		plan.Names = listValue(names)
	}
	resp.Diagnostics.Append(resp.Plan.Set(ctx, &plan)...)
}

// secretKeysEqual reports whether two secret maps hold the same key set.
// Values are write-only toward the cluster: it never returns them, so reads
// and plans can compare names only. They do live in Terraform state (the
// schema marks them Sensitive, not ephemeral), so encrypt the state at rest.
func secretKeysEqual(a, b types.Map) bool {
	ka, kb := mapKeys(a), mapKeys(b)
	if len(ka) != len(kb) {
		return false
	}
	for k := range ka {
		if _, ok := kb[k]; !ok {
			return false
		}
	}
	return true
}

func mapKeys(m types.Map) map[string]struct{} {
	out := make(map[string]struct{}, len(m.Elements()))
	for k := range m.Elements() {
		out[k] = struct{}{}
	}
	return out
}

func secretNamesEqual(secrets types.Map, names types.List) bool {
	want := mapKeys(secrets)
	if names.IsNull() {
		return len(want) == 0
	}
	held := names.Elements()
	if len(want) != len(held) {
		return false
	}
	seen := make(map[string]struct{}, len(held))
	for _, value := range held {
		name, ok := value.(types.String)
		if !ok || name.IsNull() || name.IsUnknown() {
			return false
		}
		if _, ok := want[name.ValueString()]; !ok {
			return false
		}
		if _, duplicate := seen[name.ValueString()]; duplicate {
			return false
		}
		seen[name.ValueString()] = struct{}{}
	}
	return true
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
		diags.AddAttributeError(path.Root("secrets"), "Invalid secret values",
			"secrets must be a known map before any create or update RPC; a known empty map clears the store.")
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
		m.describedModel = m.adoptEmpty(prior.describedModel)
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
	described := plan.toClient(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	s, err := r.client.CreateSecretStore(ctx, described, values)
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
		}}, func(s *client.SecretStore) any {
			out := secretStoreState(ctx, s, &state)
			// Values are write-only and stay in state; refreshed names alone
			// make ModifyPlan schedule exact-set reconciliation on drift.
			if !state.Secrets.IsNull() && !state.Secrets.IsUnknown() &&
				!secretNamesEqual(state.Secrets, out.Names) {
				resp.Diagnostics.AddWarning("Secret store membership drift",
					"The cluster's secret names differ from the configuration. The next apply restores exactly the configured secrets; secret values themselves cannot be compared because the cluster never returns them.")
			}
			return out
		})
}

func (r *secretStoreResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state secretStoreModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	described := plan.toClient(ctx, &resp.Diagnostics)
	// Set exactly the configured secrets on every update, not only when the
	// values changed: the cluster may hold extra or missing secrets from an
	// out-of-band change, and SetAll is what reconciles membership. Values
	// alone cannot be compared because the cluster never returns them.
	values := secretValues(ctx, plan.Secrets, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	s, err := r.client.UpdateSecretStore(ctx, plan.ID.ValueString(), described)
	if err != nil {
		resp.Diagnostics.AddError("Update secret store failed", err.Error())
		return
	}
	updated, err := r.client.SetAllSecrets(ctx, plan.ID.ValueString(), values)
	if err != nil {
		// The error is ambiguous: SetAll may have applied before its response
		// was lost. Re-read for the latest confirmed membership, falling back
		// to the metadata response if that read fails.
		confirmed := s
		fresh, readErr := r.client.GetSecretStore(ctx, plan.ID.ValueString())
		if readErr == nil && fresh != nil {
			confirmed = fresh
		}
		partial := secretStoreState(ctx, confirmed, &state)
		// Names cannot confirm values: SetAll may have applied a same-name
		// rotation before its response was lost. Never retain an old value as
		// though it were confirmed after an ambiguous write.
		partial.Secrets = types.MapNull(types.StringType)
		resp.Diagnostics.Append(resp.State.Set(ctx, partial)...)
		detail := err.Error() + ". Metadata was updated, but secret values remain unconfirmed; refresh before retrying."
		if readErr != nil || fresh == nil {
			detail += " The follow-up read also failed, so names are from before SetAllSecrets."
		}
		resp.Diagnostics.AddError("Set secret values failed", detail)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, secretStoreState(ctx, updated, &plan))...)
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
		Description: "A registry sign-in the cluster uses to pull private images. This resource stores " +
			"only the secret store and secret name references, not the password. A referenced " +
			"virtax_secret_store retains its configured values in its own state.",
		Attributes: mergeAttrs(describedAttrs(), map[string]schema.Attribute{
			"id": idAttr(),
			"registry": schema.StringAttribute{
				Required:      true,
				Validators:    []validator.String{nonEmptyString{hint: "the registry images are pulled from, e.g. ghcr.io"}},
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
				Validators:  []validator.String{nonEmptyString{hint: "ID of the virtax_secret_store that holds the password secret"}},
				Description: "ID of the virtax_secret_store that holds the password secret.",
			},
			"secret_name": schema.StringAttribute{
				Required:    true,
				Validators:  []validator.String{nonEmptyString{hint: "name of the password secret in that store"}},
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
		m.describedModel = m.adoptEmpty(prior.describedModel)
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
	described := plan.toClient(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	c, err := r.client.CreateRegistryCredential(ctx, plan.Registry.ValueString(), plan.Username.ValueString(),
		ref, described)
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
	// The CONFIG carries what the user set; the plan also carries values
	// inherited from prior state through Optional+Computed, and resending
	// those would revert an out-of-band rename or resurrect labels someone
	// removed between plan and apply. Merge the config's fields onto the
	// object as the cluster holds it now (see host Update).
	var cfg registryCredentialModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	described := cfg.toClient(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	fresh, gerr := r.client.GetRegistryCredential(ctx, plan.ID.ValueString())
	if gerr != nil {
		resp.Diagnostics.AddError("Update registry credential failed", gerr.Error())
		return
	}
	merged := applyDescribed(&client.Described{
		Name:   &fresh.Name,
		Labels: fresh.Labels,
		Tags:   fresh.Tags,
	}, described)
	c, err := r.client.UpdateRegistryCredential(ctx, plan.ID.ValueString(), username, password,
		*merged)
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
			"gateway's machine. Create refuses an already-authorized key so a replacement cannot " +
			"adopt and then revoke its predecessor's key; import an existing key instead. Destroying " +
			"the resource revokes it.",
		Attributes: map[string]schema.Attribute{
			"id": idAttr(),
			"gateway_id": schema.StringAttribute{
				Required:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators:    []validator.String{nonEmptyString{hint: "the key is authorized at this gateway"}},
				Description: "ID of the SSH gateway (vx gateway create). A key belongs to the " +
					"gateway, so moving it to another gateway replaces it.",
			},
			"public_key": schema.StringAttribute{
				Required:      true,
				PlanModifiers: []planmodifier.String{publicKeyText{}, stringplanmodifier.RequiresReplace()},
				Validators:    []validator.String{nonEmptyString{hint: "a public key is required"}, noPrivateKey{}},
				Description:   "The public key, as in id_ed25519.pub (\"ssh-ed25519 AAAA… comment\").",
			},
			"users": schema.ListAttribute{
				Optional:      true,
				Computed:      true,
				ElementType:   types.StringType,
				Validators:    []validator.List{nonNullStringElements{}},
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
	var plan, cfg sshKeyModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	r.authorize(ctx, plan, cfg, &resp.Diagnostics, &resp.State, false)
}

// authorize authorizes the key. Update may re-adopt the key it already owns
// when the cluster reports it; Create refuses that case so a replacement
// cannot adopt its predecessor's key and have destroy revoke it. The config
// rides along because an unknown an omitted optional+computed attribute plans
// is the cluster's choice, while an unknown the configuration names is a
// value Terraform has not resolved — only the config tells the two apart.
func (r *sshKeyResource) authorize(ctx context.Context, plan, cfg sshKeyModel, diags *diag.Diagnostics, state *tfsdk.State, allowAdopt bool) {
	gateway, key := plan.GatewayID.ValueString(), strings.TrimSpace(plan.PublicKey.ValueString())
	// Values the CONFIGURATION names but Terraform has not resolved must
	// never reach the authorize RPC, and the guards must run before any
	// conversion: an unknown configured name would authorize a nameless key,
	// and an unknown configured users list would authorize the key for ANY
	// user — a grant the configuration never asked for. An unknown an
	// OMITTED optional+computed attribute plans is the cluster's
	// "any user"/no-name, and is fine: users is sent as empty and the name
	// omitted.
	if unknownString(plan.PublicKey) || unknownString(plan.GatewayID) || unknownString(cfg.Name) {
		diags.AddError("Authorize SSH key failed",
			"gateway_id, public_key and name must be known before the authorize RPC; no key was sent.")
		return
	}
	if unknownList(cfg.Users) {
		// A configured but unresolved users list is not an omitted one:
		// sending it as empty would authorize the key for ANY user, a grant
		// the configuration never asked for. Refuse until Terraform resolves
		// it.
		diags.AddError("Authorize SSH key failed",
			"users must be known before the authorize RPC; an empty or unresolved list would "+
				"authorize the key for any user, so no key was sent.")
		return
	}
	// The plan resolves the users on an update: users is optional+computed
	// with UseStateForUnknown, so the plan carries the pinned state list
	// where the configuration omits it. Reading the configuration instead
	// sent an empty list — the cluster's "any user" — for a key the
	// configuration had pinned to named users, a grant the removal never
	// asked for (only replacement may change users). On a create an omitted
	// users is the documented any-user ask, and on an update of a key whose
	// state holds no users the plan stays unknown: both fall back to the
	// configuration, whose omission converts to empty.
	usersValue := cfg.Users
	if allowAdopt && !plan.Users.IsUnknown() {
		usersValue = plan.Users
	}
	users := listStrings(ctx, usersValue, diags)
	if diags.HasError() {
		// Never send an authorize with a users list that failed to convert:
		// an empty users list means "any user" to the cluster.
		return
	}
	if strings.TrimSpace(gateway) == "" || key == "" {
		diags.AddError("Authorize SSH key failed", "gateway_id and public_key are required and must not be blank")
		return
	}
	k, err := r.client.AuthorizeSSHKey(ctx, gateway, key, users,
		client.Described{Name: namePtr(plan.Name)})
	if err != nil && !alreadyThere(err) {
		// A key the authorize *did* create before its error (a readiness or
		// translation failure after the create held) must not be orphaned:
		// revoke it before erroring, so a retry starts from a gateway that
		// holds no half-made grant.
		if k != nil && k.ID != "" {
			if rerr := r.client.RevokeSSHKey(ctx, k.Gateway, k.ID); rerr != nil && !gone(rerr) {
				diags.AddError("Authorize SSH key failed",
					err.Error()+"\nthe cluster also holds the key this authorize made ("+k.ID+
						" at "+k.Gateway+"), and revoking it failed: remove it with vx before retrying.")
				return
			}
			diags.AddError("Authorize SSH key failed",
				err.Error()+"\nthe key this authorize made ("+k.ID+") was revoked; the gateway holds none.")
			return
		}
		diags.AddError("Authorize SSH key failed", err.Error())
		return
	}
	if err != nil {
		if !allowAdopt {
			diags.AddError("Authorize SSH key failed", duplicateCreateDetail(gateway, err))
			return
		}
		held, ferr := r.client.GetSSHKey(ctx, gateway, key)
		if ferr != nil {
			// The duplicate report and the lookup disagree: the gateway said
			// "already there", but the key cannot be found any more — it was
			// revoked out of band between plan and apply. The error says so,
			// without echoing the key text back.
			if gone(ferr) {
				diags.AddError("Authorize SSH key failed",
					"the gateway reported this key as already present, but it holds no such key now: "+
						"it was revoked out of band. Apply again to authorize it fresh.")
				return
			}
			diags.AddError("Authorize SSH key failed", err.Error())
			return
		}
		if len(held) != 1 {
			diags.AddError("Authorize SSH key failed",
				fmt.Sprintf("gateway %s holds %d keys matching this key text, want exactly one to adopt", gateway, len(held)))
			return
		}
		k = held[0]
		conflict := ""
		switch {
		case k.Gateway != gateway:
			conflict = fmt.Sprintf("gateway %q, planned %q", k.Gateway, gateway)
		case !plan.Users.IsNull() && !plan.Users.IsUnknown() && !equalStrings(k.Users, users):
			conflict = fmt.Sprintf("users %v, planned %v", k.Users, users)
		case !plan.Name.IsNull() && !plan.Name.IsUnknown() && k.Name != plan.Name.ValueString():
			conflict = fmt.Sprintf("name %q, planned %q", k.Name, plan.Name.ValueString())
		}
		if conflict != "" {
			diags.AddError("SSH key adoption conflict",
				fmt.Sprintf("The gateway holds this key as %s with %s. Refusing to adopt different known values; import that ID explicitly or revoke it before retrying.", k.ID, conflict))
			return
		}
		diags.AddWarning("The gateway already had this key",
			fmt.Sprintf("Gateway %s held this key as %s%s, so the resource adopts the matching key.", k.Gateway, k.ID, keyUsers(k)))
	}
	if k == nil {
		diags.AddError("Authorize SSH key failed", "the cluster returned no key")
		return
	}
	if !plan.ID.IsNull() && !plan.ID.IsUnknown() && plan.ID.ValueString() != "" && k.ID != plan.ID.ValueString() {
		diags.AddError("Authorize SSH key failed",
			fmt.Sprintf("the cluster returned key ID %s, planned %s; refresh or import the returned ID explicitly before retrying", k.ID, plan.ID.ValueString()))
		return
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

// find is the key at its gateway, by its text or its shk_ id. The gateway
// scope is always honoured when known: an import of GATEWAY_A|shk_X must not
// read a key that only exists at gateway B. Only when the gateway is truly
// unknown (a bare shk_ id import with no gateway) does it search across
// gateways.
func (r *sshKeyResource) find(ctx context.Context, state sshKeyModel) (*client.SSHKey, error) {
	gateway, key := state.GatewayID.ValueString(), strings.TrimSpace(state.PublicKey.ValueString())
	id := state.ID.ValueString()
	if strings.TrimSpace(id) == "" {
		id = ""
	}
	if id == "" && strings.HasPrefix(key, "shk_") {
		id = key
	}
	if gateway != "" {
		if strings.TrimSpace(gateway) == "" {
			return nil, fmt.Errorf("gateway_id must not be blank")
		}
		if id == "" && key == "" {
			return nil, fmt.Errorf("gateway %s has no key id or public key to look up", gateway)
		}
		// The stored ID is authoritative: key text can contain a comment edit
		// and must never select a different object during Read or Delete.
		look := id
		if look == "" {
			look = key
		}
		keys, err := r.client.GetSSHKey(ctx, gateway, look)
		if err != nil {
			return nil, err
		}
		if len(keys) != 1 {
			return nil, fmt.Errorf("gateway %s holds %d keys matching this key, want exactly one", gateway, len(keys))
		}
		if keys[0].ID != id && id != "" {
			return nil, fmt.Errorf("gateway %s returned key ID %s, want %s", gateway, keys[0].ID, id)
		}
		return keys[0], nil
	}
	// No gateway to go by: the key is named across gateways.
	if id == "" {
		return nil, fmt.Errorf("SSH key id is required when gateway_id is blank")
	}
	return r.client.FindSSHKey(ctx, id)
}

func (r *sshKeyResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	// A key is what the cluster stores, users and name included: the only
	// in-place change is adoption of the cluster's key again, and every other
	// change replaces the resource.
	var plan, cfg sshKeyModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	r.authorize(ctx, plan, cfg, &resp.Diagnostics, &resp.State, true)
}

func (r *sshKeyResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state sshKeyModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// Revoke from state alone: the stored ID is the authoritative identity
	// Read and Update already use, and a lookup here adds an RPC whose only
	// failure mode is refusing to revoke a key the state can still name.
	gateway, id := state.GatewayID.ValueString(), strings.TrimSpace(state.ID.ValueString())
	if id == "" && strings.HasPrefix(strings.TrimSpace(state.PublicKey.ValueString()), "shk_") {
		id = strings.TrimSpace(state.PublicKey.ValueString())
	}
	if gateway == "" || id == "" {
		resp.Diagnostics.AddError("Delete SSH key failed",
			"state names no gateway and key to revoke; the key may still sign in. Revoke it explicitly with vx gateway revoke.")
		return
	}
	if err := r.client.RevokeSSHKey(ctx, gateway, id); err != nil && !gone(err) {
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
	// The same guard the schema runs for a configured key: an import that
	// carries private key material fails here, before any read sends it to
	// the cluster.
	vresp := &validator.StringResponse{}
	noPrivateKey{}.ValidateString(ctx, validator.StringRequest{
		ConfigValue: types.StringValue(key), Path: path.Root("public_key"),
	}, vresp)
	resp.Diagnostics.Append(vresp.Diagnostics...)
	if resp.Diagnostics.HasError() {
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
			gateway, key = id[:i], id[i+1:]
			if strings.TrimSpace(gateway) == "" || strings.TrimSpace(key) == "" {
				return "", "", fmt.Errorf("give GATEWAY_ID|KEY with non-blank gateway id and key")
			}
			return gateway, key, nil
		}
	}
	return "", "", fmt.Errorf("give GATEWAY_ID|KEY, the gateway id and the key's shk_ id or public key separated by \"|\"")
}

// keyTwice returns the typed duplicate-key detail, if the cluster supplied it.
func keyTwice(err error) *clusterpb.KeyTwice {
	if status.Code(err) != codes.FailedPrecondition {
		return nil
	}
	for _, detail := range status.Convert(err).Details() {
		if twice, ok := detail.(*clusterpb.KeyTwice); ok {
			return twice
		}
	}
	return nil
}

// alreadyThere reports a gateway that holds this key already, as the cluster
// answers it: the KeyTwice detail, which the API carries as FailedPrecondition.
func alreadyThere(err error) bool {
	return keyTwice(err) != nil
}

func duplicateCreateDetail(gateway string, err error) string {
	const refusal = "The gateway already holds this key. Refusing to adopt it during create: a replacement could otherwise adopt the predecessor's key and then revoke it during destroy."
	twice := keyTwice(err)
	if twice == nil || twice.Key == "" {
		return refusal + " Import the existing key, or revoke it explicitly before applying."
	}
	return fmt.Sprintf("%s Verify that you own key %s and that no predecessor still needs it before explicitly revoking it. Alternatively, import the existing key with ID %s|%s.", refusal, twice.Key, gateway, twice.Key)
}

// publicKeyText keeps the configured spelling of the key ("… comment\n" from
// file(id_ed25519.pub)) in place of the cluster's trimmed copy. Identity is
// the key type and material, not the comment: a comment-only edit is the same
// key and must not force a replacement (which could adopt then revoke it).
type publicKeyText struct{}

func (publicKeyText) Description(context.Context) string {
	return "Keeps the configured key text; compares keys by type and material, not comment."
}

func (publicKeyText) MarkdownDescription(ctx context.Context) string {
	return publicKeyText{}.Description(ctx)
}

func (publicKeyText) PlanModifyString(ctx context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	if req.StateValue.IsNull() || req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if samePublicKey(req.ConfigValue.ValueString(), req.StateValue.ValueString()) {
		resp.PlanValue = req.StateValue
	}
}

// samePublicKey reports whether two public key texts are the same key: same
// type and key material, ignoring the comment and surrounding whitespace.
func samePublicKey(a, b string) bool {
	head := func(s string) string {
		f := strings.Fields(strings.TrimSpace(s))
		if len(f) >= 2 {
			return f[0] + " " + f[1]
		}
		return ""
	}
	ha, hb := head(a), head(b)
	return ha != "" && ha == hb
}

func keyUsers(k *client.SSHKey) string {
	if k.Name == "" && len(k.Users) == 0 {
		return ""
	}
	return fmt.Sprintf(" (name %q, as %s)", k.Name, strings.Join(k.Users, ", "))
}
