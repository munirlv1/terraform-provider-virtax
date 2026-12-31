package client

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	clusterpb "github.com/munirlv1/terraform-provider-virtax/internal/gen/clusterpb"
	"github.com/munirlv1/terraform-provider-virtax/internal/gen/control/gatewaypb"
	"github.com/munirlv1/terraform-provider-virtax/internal/gen/control/insidepb"
	"github.com/munirlv1/terraform-provider-virtax/internal/gen/control/registrypb"
	"github.com/munirlv1/terraform-provider-virtax/internal/gen/control/secretpb"
	"github.com/munirlv1/terraform-provider-virtax/internal/gen/machinepb"
)

func toSecretStore(s *machinepb.SecretStore) *SecretStore {
	return &SecretStore{
		ID: s.GetId(), Name: s.GetName(), Labels: s.GetLabels(), Tags: s.GetTags(),
		Secrets: s.GetSecrets(),
	}
}

func secretRef(r SecretRef) *machinepb.SecretRef {
	return &machinepb.SecretRef{Store: r.Store, Name: r.Name}
}

func (c *grpcClient) CreateSecretStore(ctx context.Context, d Described, secrets map[string][]byte) (*SecretStore, error) {
	st, err := c.secrets.CreateStore(ctx, &secretpb.CreateStoreRequest{Described: described(d), Secrets: secrets})
	if err != nil {
		return nil, wrap("create secret store", err)
	}
	return toSecretStore(st), nil
}

func (c *grpcClient) GetSecretStore(ctx context.Context, id string) (*SecretStore, error) {
	return getOne(ctx, "get secret store", retried(c.secrets.GetStore), &secretpb.GetStoreRequest{Store: id}, toSecretStore)
}

func (c *grpcClient) UpdateSecretStore(ctx context.Context, id string, d Described) (*SecretStore, error) {
	return getOne(ctx, "update secret store", grpcCall(c.secrets.UpdateStore),
		&secretpb.UpdateStoreRequest{Store: id, Described: described(d)}, toSecretStore)
}

// SetAllSecrets makes the store hold exactly these secrets; any other goes.
func (c *grpcClient) SetAllSecrets(ctx context.Context, store string, secrets map[string][]byte) (*SecretStore, error) {
	return getOne(ctx, "set secrets", grpcCall(c.secrets.SetAll),
		&secretpb.SetAllRequest{Store: store, Secrets: secrets}, toSecretStore)
}

func (c *grpcClient) RemoveSecretStore(ctx context.Context, id string) error {
	_, err := c.secrets.RemoveStore(ctx, &secretpb.RemoveStoreRequest{Store: id})
	return wrap("remove secret store", err)
}

func toRegistryCredential(r *machinepb.RegistryCredential) *RegistryCredential {
	out := &RegistryCredential{
		ID: r.GetId(), Registry: r.GetRegistry(), Username: r.GetUsername(),
		Name: r.GetName(), Labels: r.GetLabels(), Tags: r.GetTags(),
	}
	if s := r.GetSecret(); s != nil {
		out.Password = SecretRef{Store: s.GetStore(), Name: s.GetName()}
	}
	return out
}

func (c *grpcClient) CreateRegistryCredential(ctx context.Context, registry, username string, password SecretRef, d Described) (*RegistryCredential, error) {
	rc, err := c.registries.Create(ctx, &registrypb.CreateRequest{
		Registry: registry, Username: username, Password: &registrypb.CreateRequest_Secret{Secret: secretRef(password)},
		Described: described(d),
	})
	if err != nil {
		return nil, wrap("create registry credential", err)
	}
	return toRegistryCredential(rc), nil
}

func (c *grpcClient) GetRegistryCredential(ctx context.Context, id string) (*RegistryCredential, error) {
	return getOne(ctx, "get registry credential", retried(c.registries.Get),
		&registrypb.GetRequest{Credential: id}, toRegistryCredential)
}

func (c *grpcClient) ListRegistryCredentials(ctx context.Context, m *Matching) ([]*RegistryCredential, error) {
	return listAll(ctx, "list registry credentials", retried(c.registries.List),
		&registrypb.ListRequest{Matching: matching(m)}, (*registrypb.ListAnswer).GetCredentials, toRegistryCredential)
}

func (c *grpcClient) UpdateRegistryCredential(ctx context.Context, id string, username *string, password *SecretRef, d Described) (*RegistryCredential, error) {
	req := &registrypb.UpdateRequest{Credential: id, Described: described(d)}
	if username != nil {
		req.Username = username
	}
	if password != nil {
		req.Password = &registrypb.UpdateRequest_Secret{Secret: secretRef(*password)}
	}
	return getOne(ctx, "update registry credential", grpcCall(c.registries.Update), req, toRegistryCredential)
}

func (c *grpcClient) RemoveRegistryCredential(ctx context.Context, id string) error {
	_, err := c.registries.Remove(ctx, &registrypb.RemoveRequest{Credential: id})
	return wrap("remove registry credential", err)
}

func toSSHKey(k *clusterpb.SshKey, gateway string) *SSHKey {
	return &SSHKey{
		ID: k.GetId(), Gateway: gateway, Key: k.GetKey(), Fingerprint: k.GetFingerprint(),
		Users: k.GetUsers(), Name: k.GetName(),
	}
}

// AuthorizeSSHKey lets key sign in at the gateway. Authorizing a key the
// gateway already holds is not an error-free idempotent re-issue: the cluster
// answers FailedPrecondition with a KeyTwice detail, which callers handle
// (the ssh key resource adopts an existing key on import paths and refuses it
// on create); success otherwise means the key was authorized now.
func (c *grpcClient) AuthorizeSSHKey(ctx context.Context, gateway, key string, users []string, d Described) (*SSHKey, error) {
	return getOne(ctx, "authorize ssh key", grpcCall(c.gateways.Authorize),
		&gatewaypb.AuthorizeRequest{Gateway: gateway, Key: key, Users: users, Described: described(d)},
		func(k *clusterpb.SshKey) *SSHKey { return toSSHKey(k, gateway) })
}

// GetSSHKey finds a key at a gateway by its id (shk_…) or its public key
// text (as in id_ed25519.pub), or answers ErrNotFound for no key at all.
func (c *grpcClient) GetSSHKey(ctx context.Context, gateway, idOrKey string) ([]*SSHKey, error) {
	g, err := call(ctx, func() (*clusterpb.Gateway, error) {
		return c.gateways.Get(ctx, &gatewaypb.GetRequest{Gateway: gateway})
	})
	if err != nil {
		return nil, wrap("get gateway", err)
	}
	var matches []*SSHKey
	for _, k := range g.GetKeys() {
		if key := toSSHKey(k, gateway); key.ID == idOrKey || sameKey(key.Key, idOrKey) {
			matches = append(matches, key)
		}
	}
	if len(matches) == 0 {
		// idOrKey may be the full public-key text (a Read fallback): name the
		// lookup shape, never the text itself.
		return nil, fmt.Errorf("no key with %s at gateway %s: %w", describeKeyLookup(idOrKey), gateway, ErrNotFound)
	}
	return matches, nil
}

// describeKeyLookup names a key lookup without echoing the text: a shk_ id is
// safe to show, key text is summarized by type and length.
func describeKeyLookup(idOrKey string) string {
	if strings.HasPrefix(idOrKey, "shk_") {
		return "id " + idOrKey
	}
	f := strings.Fields(strings.TrimSpace(idOrKey))
	if len(f) >= 2 {
		return fmt.Sprintf("a %s key (%d chars)", f[0], len(idOrKey))
	}
	return fmt.Sprintf("a key text of %d chars", len(idOrKey))
}

// FindSSHKey finds the key with this shk_ id at any gateway, since a key's id
// alone does not name its gateway (import, and the read that follows it, have
// one before the other).
func (c *grpcClient) FindSSHKey(ctx context.Context, id string) (*SSHKey, error) {
	answer, err := call(ctx, func() (*gatewaypb.ListAnswer, error) {
		return c.gateways.List(ctx, &gatewaypb.ListRequest{})
	})
	if err != nil {
		return nil, wrap("list gateways", err)
	}
	for _, g := range answer.GetGateways() {
		for _, k := range g.GetKeys() {
			if k.GetId() == id {
				return toSSHKey(k, g.GetId()), nil
			}
		}
	}
	return nil, fmt.Errorf("key %s at no gateway: %w", id, ErrNotFound)
}

// sameKey compares public keys by type and key material, so the comment at
// the end and spacing do not matter.
func sameKey(a, b string) bool {
	head := func(s string) string {
		if f := strings.Fields(s); len(f) >= 2 {
			return f[0] + " " + f[1]
		}
		return ""
	}
	return head(a) != "" && head(a) == head(b)
}

// RevokeSSHKey stops a key signing in. keyID is the key's id (shk_…), as
// Authorize returns it; a revoke is keyed by that id, not the key's text.
func (c *grpcClient) RevokeSSHKey(ctx context.Context, gateway, keyID string) error {
	_, err := c.gateways.Revoke(ctx, &gatewaypb.RevokeRequest{Gateway: gateway, Key: keyID})
	return wrap("revoke ssh key", err)
}

func envRef(v EnvValue) *machinepb.EnvValue {
	if v.Secret != nil {
		return &machinepb.EnvValue{EnvValue: &machinepb.EnvValue_Secret{Secret: secretRef(*v.Secret)}}
	}
	return &machinepb.EnvValue{EnvValue: &machinepb.EnvValue_Value{Value: v.Value}}
}

func (e MachineEnvironment) toProto() (*machinepb.Environment, error) {
	out := &machinepb.Environment{EnvFrom: e.EnvFrom}
	if len(e.Env) > 0 {
		out.Env = make(map[string]*machinepb.EnvValue, len(e.Env))
		for k, v := range e.Env {
			out.Env[k] = envRef(v)
		}
	}
	for i, f := range e.Files {
		sf := &machinepb.SecretFile{Path: f.Path, Secret: secretRef(f.Secret)}
		if f.Mode != "" {
			m, err := strconv.ParseUint(f.Mode, 8, 32)
			if err != nil {
				// Silently dropping the mode would mount the file with the
				// cluster's default permissions instead of the asked ones.
				return nil, fmt.Errorf("secret file %d (%s) has mode %q, which is not octal such as 0400", i, f.Path, f.Mode)
			}
			mm := uint32(m)
			sf.Mode = &mm
		}
		if f.User != "" {
			sf.User = &f.User
		}
		out.Files = append(out.Files, sf)
	}
	return out, nil
}

func (c *grpcClient) SetMachineEnvironment(ctx context.Context, id string, env MachineEnvironment) (*Machine, error) {
	envProto, err := env.toProto()
	if err != nil {
		return nil, fmt.Errorf("set machine environment on %s: %w", id, err)
	}
	return getOneE(ctx, "set machine environment", grpcCall(c.insides.Environment), &insidepb.EnvironmentRequest{
		Machine: id, Environment: envProto,
	}, toMachine)
}
