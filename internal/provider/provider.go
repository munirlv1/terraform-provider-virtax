package provider

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	providerschema "github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

// minimumClusterBuild is the virtax build below which the provider warns at
// configure time. The verified build is 0.1.29 (rules 16) — that is what the
// live acceptance runs were on, and it is not claimed for anything older:
// 0.1.26 is only the warning threshold, because the 0.1.27/0.1.28 changes
// the provider's create and replace paths lean on landed by 0.1.26+
// behavior. Anything at or above 0.1.26 configures silently (verified or
// not); anything below 0.1.26 predates rules the provider's own tests
// assume and gets the warning.
const (
	minimumClusterBuild  = "0.1.26"
	verifiedClusterBuild = "0.1.30"
)

// clusterBuildOlder reports whether the cluster's build string is older than
// the threshold build. Both are dotted numeric builds (0.1.26): they are
// compared component by component as numbers — a string comparison would
// call 0.1.9 older than nothing and newer than 0.1.26 ("0.1.9" > "0.1.26"
// byte-wise). A component may carry a build-metadata suffix
// ("0.1.30+dba406"): its numeric prefix is the component, and the hash
// after it is not a version — an unknown hash is not older. A component
// with no numeric prefix at all (or an empty one) is treated as older, so
// an unparseable build warns rather than silently passing. The one
// exception is a bare build hash (isBareBuildHash): unknown, not older.
func clusterBuildOlder(build, threshold string) bool {
	if isBareBuildHash(build) {
		return false
	}
	bParts := strings.Split(build, ".")
	tParts := strings.Split(threshold, ".")
	for i := 0; i < len(bParts) || i < len(tParts); i++ {
		b, t := -1, -1
		if i < len(bParts) {
			if n, ok := numericPrefix(bParts[i]); ok {
				b = n
			}
		}
		if i < len(tParts) {
			if n, err := strconv.Atoi(strings.TrimSpace(tParts[i])); err == nil {
				t = n
			}
		}
		// A missing or non-numeric component sorts as older (-1) on the
		// build side and as newer-than-nothing (-1 reads equal) on the
		// threshold side, whose components are always numeric here.
		if b != t {
			return b < t
		}
	}
	return false
}

// numericPrefix parses the leading digits of one build component:
// "30+dba406" is 30, "30" is 30, "dba406" has no numeric prefix.
func numericPrefix(part string) (int, bool) {
	part = strings.TrimSpace(part)
	end := 0
	for end < len(part) && part[end] >= '0' && part[end] <= '9' {
		end++
	}
	if end == 0 {
		return 0, false
	}
	n, err := strconv.Atoi(part[:end])
	return n, err == nil
}

// isBareBuildHash reports whether the build string is a bare commit hash
// with no version in it at all — the shape a virtax 0.1.30 cluster
// actually reports ("dba406df9d07b3d9"). A hash carries no ordering, so it
// is unknown, not older: warning on it would fire on the verified build
// itself. The shape is kept narrow — 7 to 40 hex characters with at
// least one a-f letter — so garbage and pure numbers still warn.
func isBareBuildHash(build string) bool {
	build = strings.TrimSpace(build)
	if len(build) < 7 || len(build) > 40 {
		return false
	}
	letter := false
	for i := 0; i < len(build); i++ {
		c := build[i]
		switch {
		case c >= '0' && c <= '9':
		case c >= 'a' && c <= 'f', c >= 'A' && c <= 'F':
			letter = true
		default:
			return false
		}
	}
	return letter
}

type virtaxProvider struct {
	version string
}

type providerModel struct {
	Endpoint           types.String `tfsdk:"endpoint"`
	APIKey             types.String `tfsdk:"api_key"`
	CACertFile         types.String `tfsdk:"ca_cert_file"`
	RequireTLS         types.Bool   `tfsdk:"require_tls"`
	WaitTimeoutSeconds types.Int64  `tfsdk:"wait_timeout_seconds"`
	CallTimeoutSeconds types.Int64  `tfsdk:"call_timeout_seconds"`
}

func New(version string) func() provider.Provider {
	return func() provider.Provider {
		return &virtaxProvider{version: version}
	}
}

func (p *virtaxProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "virtax"
	resp.Version = p.version
}

func (p *virtaxProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = providerschema.Schema{
		Description: "Manage virtax networks, disks, microVMs, points, hosts, public ports, secret stores, registry credentials, SSH keys, net-device egress, and proven machine changes through a virtax cluster's control API.",
		Attributes: map[string]providerschema.Attribute{
			"endpoint": providerschema.StringAttribute{
				Optional: true,
				Description: "Cluster API address, as vx takes it: \"https://api.example.com\" for TLS on 443 " +
					"through an ingress node from outside, \"https://host:port\" for TLS on another port, a " +
					"bare host or IP for plain gRPC on 7400 to a control node inside the cluster network, " +
					"or host:port. Defaults to VIRTAX_API. gRPC dials the endpoint directly: no HTTP(S)_PROXY " +
					"or NO_PROXY variable is honored, so a tunnel must be a network-level one (wireguard, " +
					"ssh -L) rather than an HTTP proxy.",
			},
			"api_key": providerschema.StringAttribute{
				Optional:  true,
				Sensitive: true,
				Description: "API key secret (vx key create). When non-empty, sent as a Bearer token on API calls. " +
					"Defaults to VIRTAX_API_KEY.",
			},
			"ca_cert_file": providerschema.StringAttribute{
				Optional: true,
				Description: "PEM CA bundle to verify an https endpoint whose certificate comes from the " +
					"cluster's own CA (.virtax-state/ca.pem beside cluster.toml). Ignored on a " +
					"non-https endpoint; the provider warns when that is the case.",
			},
			"require_tls": providerschema.BoolAttribute{
				Optional: true,
				Description: "Refuse to run against a non-https endpoint. Set true in production so a " +
					"plaintext endpoint inside the cluster network fails configuration instead of " +
					"sending the API key unencrypted. Defaults to false.",
			},
			"wait_timeout_seconds": providerschema.Int64Attribute{
				Optional: true,
				Description: "How long create/update waits for a disk, point or host to become ready and " +
					"for a machine to reach its phase. Default 600; 0 also means 600 (there is no no-wait setting). " +
					"A negative value is refused.",
				Validators: []validator.Int64{intAtLeast{0}},
			},
			"call_timeout_seconds": providerschema.Int64Attribute{
				Optional: true,
				Description: "How long one unary RPC may take when the call carries no deadline of its own " +
					"(a Get, Create, Update or Delete that the server accepts but never answers fails the " +
					"apply instead of hanging it). Default 300; 0 also means 300. A negative value is refused.",
				Validators: []validator.Int64{intAtLeast{0}},
			},
		},
	}
}

func (p *virtaxProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var cfg providerModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	endpoint := cfg.Endpoint.ValueString()
	if endpoint == "" {
		endpoint = os.Getenv("VIRTAX_API")
	}
	apiKey := cfg.APIKey.ValueString()
	if apiKey == "" {
		apiKey = os.Getenv("VIRTAX_API_KEY")
	}
	if apiKey == "" {
		// The cluster may accept an anonymous caller, but more often an empty
		// key means a variable that did not reach Terraform, and the run then
		// fails per-call with an auth error — or worse, succeeds against the
		// wrong cluster. A warning says so before that.
		resp.Diagnostics.AddWarning("no virtax API key",
			"api_key and VIRTAX_API_KEY are both empty, so calls are sent unauthenticated. "+
				"Set the API key (vx key create) unless the cluster accepts anonymous callers.")
	}
	if endpoint == "" {
		resp.Diagnostics.AddError(
			"No virtax endpoint",
			"Set the provider endpoint attribute or the VIRTAX_API environment variable, "+
				"the same variable vx reads.",
		)
		return
	}
	// A negative timeout is a typo, not a request for the default: refuse it
	// where it is written instead of quietly waiting 600s. Zero keeps the
	// default — documented, and the only way to "unset".
	for _, t := range []struct {
		name  string
		value types.Int64
	}{
		{"wait_timeout_seconds", cfg.WaitTimeoutSeconds},
		{"call_timeout_seconds", cfg.CallTimeoutSeconds},
	} {
		if !t.value.IsNull() && !t.value.IsUnknown() && t.value.ValueInt64() < 0 {
			resp.Diagnostics.AddAttributeError(
				path.Root(t.name), "Negative timeout",
				fmt.Sprintf("%s is %d, but a timeout cannot be negative. Set it to a positive number of "+
					"seconds, or remove the attribute for the default.", t.name, t.value.ValueInt64()))
		}
	}
	if resp.Diagnostics.HasError() {
		return
	}
	wait := 600 * time.Second
	if !cfg.WaitTimeoutSeconds.IsNull() && cfg.WaitTimeoutSeconds.ValueInt64() > 0 {
		wait = time.Duration(cfg.WaitTimeoutSeconds.ValueInt64()) * time.Second
	}
	call := 300 * time.Second
	if !cfg.CallTimeoutSeconds.IsNull() && cfg.CallTimeoutSeconds.ValueInt64() > 0 {
		call = time.Duration(cfg.CallTimeoutSeconds.ValueInt64()) * time.Second
	}
	c, err := client.DialCached(client.Config{
		Endpoint:    endpoint,
		APIKey:      apiKey,
		CACertFile:  cfg.CACertFile.ValueString(),
		WaitTimeout: wait,
		CallTimeout: call,
	})
	if err != nil {
		resp.Diagnostics.AddError("Cannot configure virtax client", err.Error())
		return
	}
	// The encryption refusal lands before any RPC — including the version
	// read below. Asking a plaintext cluster to identify itself first would
	// send the API key unencrypted while the configuration said not to.
	if c.Plaintext() {
		if !cfg.RequireTLS.IsNull() && cfg.RequireTLS.ValueBool() {
			resp.Diagnostics.AddError(
				"virtax endpoint is not encrypted",
				fmt.Sprintf("require_tls is true and endpoint %q is not https://, so the API key and every "+
					"call would travel unencrypted. Use https://host (through an ingress node) or set "+
					"require_tls = false to accept a plaintext endpoint inside the cluster network.", endpoint))
			return
		}
		resp.Diagnostics.AddWarning("virtax endpoint is not encrypted",
			fmt.Sprintf("Endpoint %q is not https://, so the API key and every call travel unencrypted. "+
				"That is the norm inside the cluster network; outside it, use https://host through an ingress node.", endpoint))
	}
	if !cfg.CACertFile.IsNull() && cfg.CACertFile.ValueString() != "" && c.Plaintext() {
		// ca_cert_file only feeds the TLS verification of an https endpoint;
		// on plaintext it would silently do nothing.
		resp.Diagnostics.AddWarning("ca_cert_file is ignored on a plaintext endpoint",
			fmt.Sprintf("ca_cert_file verifies the certificate of an https:// endpoint, but endpoint %q is "+
				"plaintext, so the bundle is never used. Drop ca_cert_file or switch to an https endpoint.", endpoint))
	}
	// Ask the cluster who it is before the first resource call: a wrong
	// endpoint fails here with a version read instead of failing per-resource
	// or, worse, applying against the wrong cluster. An unreachable version
	// RPC is a warning, not an error — some smoke targets serve machines only.
	vctx, vcancel := context.WithTimeout(ctx, 10*time.Second)
	defer vcancel()
	ver, verr := c.ClusterVersion(vctx)
	if verr != nil {
		resp.Diagnostics.AddWarning("Cluster version unavailable",
			"the cluster did not answer a Version call ("+verr.Error()+"), so the provider cannot confirm "+
				"it speaks to the intended virtax cluster; the first resource call will say more.")
	} else {
		if ver.Build != "" && clusterBuildOlder(ver.Build, minimumClusterBuild) {
			resp.Diagnostics.AddWarning("virtax cluster is older than what this provider is verified against",
				fmt.Sprintf("the cluster at %q reports build %s, this provider is verified against %s and later "+
					"(builds from %s on configure without this warning, verified or not). "+
					"Older clusters may reject calls this provider makes or answer them differently.",
					endpoint, ver.Build, verifiedClusterBuild, minimumClusterBuild))
		}
		if ver.Raising {
			resp.Diagnostics.AddWarning("virtax cluster is mid-upgrade",
				fmt.Sprintf("the cluster at %q reports differing node builds (%s) with a raise in progress; "+
					"some nodes apply newer rules than others. Expect flaky answers until the upgrade settles.",
					endpoint, strings.Join(ver.Differing, ", ")))
		}
		resp.Diagnostics.AddWarning("Cluster identity",
			fmt.Sprintf("talking to virtax %s (rules %d) at %q — confirm this is the intended cluster.",
				ver.Build, ver.Rules, endpoint))
	}
	resp.ResourceData = c
	resp.DataSourceData = c
}

func (p *virtaxProvider) Resources(_ context.Context) []func() resource.Resource {
	return []func() resource.Resource{
		NewNetworkResource,
		NewDiskResource,
		NewMachineResource,
		NewHostResource,
		NewPointResource,
		NewPublicPortResource,
		NewSecretStoreResource,
		NewRegistryCredentialResource,
		NewSSHKeyResource,
		NewProvenChangeResource,
	}
}

func (p *virtaxProvider) DataSources(_ context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{
		NewMachineDataSource,
		NewNetworkDataSource,
		NewDiskDataSource,
		NewPointDataSource,
		NewHostDataSource,
		NewPublicPortDataSource,
	}
}
