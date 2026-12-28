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
	WaitTimeoutSeconds types.Int64  `tfsdk:"wait_timeout_seconds"`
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
		Description: "Manage virtax networks, disks, microVMs, points, hosts, public ports, secret stores, registry credentials, SSH keys, and net-device egress through a virtax cluster's control API.",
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
					"cluster's own CA (.virtax-state/ca.pem beside cluster.toml).",
			},
			"wait_timeout_seconds": providerschema.Int64Attribute{
				Optional: true,
				Description: "How long create/update waits for a disk, point or host to become ready and " +
					"for a machine to reach its phase. Default 600; 0 also means 600 (there is no no-wait setting).",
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
	c, err := client.DialCached(client.Config{
		Endpoint:    endpoint,
		APIKey:      apiKey,
		CACertFile:  cfg.CACertFile.ValueString(),
		WaitTimeout: wait,
	})
	if err != nil {
		resp.Diagnostics.AddError("Cannot configure virtax client", err.Error())
		return
	}
	if c.Plaintext() {
		resp.Diagnostics.AddWarning("virtax endpoint is not encrypted",
			fmt.Sprintf("Endpoint %q is not https://, so the API key and every call travel unencrypted. "+
				"That is the norm inside the cluster network; outside it, use https://host through an ingress node.", endpoint))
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
