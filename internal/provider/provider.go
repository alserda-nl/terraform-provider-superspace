// Package provider is the Terraform provider for Superspace's DNS.
package provider

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"os"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/alserda-nl/go-superspace/client"
)

// The environment variables the provider block's arguments are read from when it leaves them out.
const (
	envAPIKey   = "SUPERSPACE_API_KEY" //nolint:gosec // the variable's name, not its value
	envEndpoint = "SUPERSPACE_API_URL"
)

// providerData is what the provider hands every resource and data source.
type providerData struct {
	client *client.Client
	zones  *zones
}

// superspaceProvider is the provider block and what it offers.
type superspaceProvider struct {
	version string
}

// providerModel is the provider block's arguments.
type providerModel struct {
	APIKey   types.String `tfsdk:"api_key"`
	Endpoint types.String `tfsdk:"endpoint"`
}

// New returns the provider of the given version.
func New(version string) func() provider.Provider {
	return func() provider.Provider {
		return &superspaceProvider{version: version}
	}
}

func (p *superspaceProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "superspace"
	resp.Version = p.version
}

func (p *superspaceProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "The Superspace provider manages the DNS records of zones at Superspace, one resource per record.",
		Attributes: map[string]schema.Attribute{
			"api_key": schema.StringAttribute{
				Description: fmt.Sprintf("The API key of a Superspace user. Read from `%s` when not set.", envAPIKey),
				Optional:    true,
				Sensitive:   true,
			},
			"endpoint": schema.StringAttribute{
				Description: fmt.Sprintf(
					"The address of Superspace's API with its path. Read from `%s` when not set, and Superspace's own address when that is empty too.",
					envEndpoint,
				),
				Optional: true,
			},
		},
	}
}

// Configure builds the client every resource and data source calls Superspace with.
func (p *superspaceProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var config providerModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}

	refuseUnknown(resp, "api_key", config.APIKey)
	refuseUnknown(resp, "endpoint", config.Endpoint)
	if resp.Diagnostics.HasError() {
		return
	}

	key := cmp.Or(config.APIKey.ValueString(), os.Getenv(envAPIKey))
	if key == "" {
		resp.Diagnostics.AddAttributeError(
			path.Root("api_key"),
			"No API key",
			fmt.Sprintf("Set `api_key` in the provider block, or the environment variable `%s`.", envAPIKey),
		)
		return
	}

	// With the key alone, New can only refuse the key, so the error goes on its attribute.
	if _, err := client.New(key); err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("api_key"), "The API key cannot be used", withOrigin(err, config.APIKey, envAPIKey))
		return
	}

	options := []client.Option{client.WithLogger(slog.New(tflogHandler{}))}
	if endpoint := cmp.Or(config.Endpoint.ValueString(), os.Getenv(envEndpoint)); endpoint != "" {
		options = append(options, client.WithEndpoint(endpoint))
	}

	apiClient, err := client.New(key, options...)
	if err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("endpoint"), "The endpoint cannot be used", withOrigin(err, config.Endpoint, envEndpoint))
		return
	}

	data := &providerData{client: apiClient, zones: newZones(apiClient)}
	resp.DataSourceData = data
	resp.ResourceData = data
}

func (p *superspaceProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{newRecordResource}
}

func (p *superspaceProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{newZoneDataSource}
}

// withOrigin returns err's text, and for a value the provider block did not give, the variable it came from.
func withOrigin(err error, argument types.String, variable string) string {
	if argument.ValueString() != "" {
		return err.Error()
	}

	return fmt.Sprintf("%s\n\nIt was read from the environment variable %s.", err, variable)
}

// refuseUnknown adds an error for an argument whose value Terraform does not know yet.
func refuseUnknown(resp *provider.ConfigureResponse, name string, value types.String) {
	if !value.IsUnknown() {
		return
	}

	resp.Diagnostics.AddAttributeError(
		path.Root(name),
		"Unknown value",
		fmt.Sprintf("The provider cannot be configured before `%s` is known. Give it a value that is known while planning.", name),
	)
}
