package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var _ datasource.DataSourceWithConfigure = (*zoneDataSource)(nil)

// zoneDataSource is superspace_dns_zone: a zone, found by its name.
type zoneDataSource struct {
	// data is the provider's data, for the run's copy of the zones.
	data *providerData
}

// zoneModel is superspace_dns_zone's argument and attributes.
type zoneModel struct {
	Name        types.String `tfsdk:"name"`
	ID          types.String `tfsdk:"id"`
	DNSSEC      types.Bool   `tfsdk:"dnssec"`
	Nameservers types.List   `tfsdk:"nameservers"`
}

func newZoneDataSource() datasource.DataSource {
	return &zoneDataSource{}
}

func (d *zoneDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_dns_zone"
}

func (d *zoneDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A zone at Superspace, found by its name.",
		Attributes: map[string]schema.Attribute{
			"name": schema.StringAttribute{
				MarkdownDescription: "The zone's name, such as `example.com`, in any case and with or without a dot at the end.",
				Required:            true,
			},
			"id": schema.StringAttribute{
				MarkdownDescription: "The zone's ID.",
				Computed:            true,
			},
			"dnssec": schema.BoolAttribute{
				MarkdownDescription: "Whether DNSSEC is on for the zone.",
				Computed:            true,
			},
			"nameservers": schema.ListAttribute{
				MarkdownDescription: "The zone's name servers.",
				ElementType:         types.StringType,
				Computed:            true,
			},
		},
	}
}

func (d *zoneDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, _ *datasource.ConfigureResponse) {
	// Nil until the provider is configured.
	d.data, _ = req.ProviderData.(*providerData)
}

func (d *zoneDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var config zoneModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}

	zone, err := d.data.zones.readByName(ctx, config.Name.ValueString())
	if err != nil {
		summary := fmt.Sprintf("Cannot read zone %q", config.Name.ValueString())
		resp.Diagnostics.AddError(summary, err.Error())
		return
	}

	nameservers, diagnostics := types.ListValueFrom(ctx, types.StringType, zone.Nameservers)
	resp.Diagnostics.Append(diagnostics...)
	if resp.Diagnostics.HasError() {
		return
	}

	config.ID = types.StringValue(zone.ID)
	config.DNSSEC = types.BoolValue(zone.DNSSEC)
	config.Nameservers = nameservers
	resp.Diagnostics.Append(resp.State.Set(ctx, config)...)
}
