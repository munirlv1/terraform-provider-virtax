package provider

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	providerschema "github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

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
					"or host:port. Defaults to VIRTAX_API.",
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
					"for a machine to reach its phase. Default 600; 0 also means 600 (there is no no-wait setting).",
			},
			"call_timeout_seconds": providerschema.Int64Attribute{
				Optional: true,
				Description: "How long one unary RPC may take when the call carries no deadline of its own " +
					"(a Get, Create, Update or Delete that the server accepts but never answers fails the " +
					"apply instead of hanging it). Default 300; 0 also means 300.",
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
