package provider

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"

	"github.com/alserda-nl/go-superspace/client"
	"github.com/alserda-nl/go-superspace/models"
	"github.com/alserda-nl/go-superspace/normalize"
)

var (
	_ resource.ResourceWithConfigure      = (*recordResource)(nil)
	_ resource.ResourceWithModifyPlan     = (*recordResource)(nil)
	_ resource.ResourceWithValidateConfig = (*recordResource)(nil)
	_ resource.ResourceWithImportState    = (*recordResource)(nil)
)

// defaultTTL is the TTL the API itself gives a record that names none.
const defaultTTL = 14400

// redirectCode is the API's code for a change or a delete of a redirect's record.
const redirectCode = "record_managed_by_redirect"

// existsLead opens the plan's warning: the apply passes when the record is gone before the create looks.
const existsLead = "The apply fails when the record below is still in the zone when Terraform creates this one. " +
	"It passes when the apply removes or changes that record first, " +
	"as when it replaces this same resource without `create_before_destroy`."

// recordResource is superspace_dns_record: one record of a zone.
type recordResource struct {
	// data is the provider's data, for the client and the run's copy of the zones.
	data *providerData
}

func newRecordResource() resource.Resource {
	return &recordResource{}
}

func (r *recordResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_dns_record"
}

func (r *recordResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "One DNS record in a zone at Superspace.",
		Attributes: map[string]schema.Attribute{
			"id":      computedText("The record's ID."),
			"zone_id": computedText("The zone's ID."),
			"fqdn":    computedText("The record's full name, in lower case and without a dot at the end."),
			"zone": schema.StringAttribute{
				MarkdownDescription: "The zone's name, such as `example.com`. Another zone replaces the record.",
				Required:            true,
				PlanModifiers: []planmodifier.String{
					keepSpelling(sameZoneSpelling),
					stringplanmodifier.RequiresReplace(),
				},
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "The record's name, relative to the zone or in full; `@` or an empty text for the zone's root. Another name replaces the record.",
				Required:            true,
				PlanModifiers: []planmodifier.String{
					keepSpelling(sameNameSpelling),
					stringplanmodifier.RequiresReplace(),
				},
			},
			"type": schema.StringAttribute{
				MarkdownDescription: fmt.Sprintf("One of %s, in capitals. Another type replaces the record.", typeNames()),
				Required:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"value": schema.StringAttribute{
				MarkdownDescription: "The record's value. For `SVCB` and `HTTPS` the whole text with its priority in front, such as `1 . alpn=h2`; " +
					"for `SRV` the target host only; for `TXT` the text without quotes around it.",
				Required:      true,
				PlanModifiers: []planmodifier.String{keepSpelling(sameValueSpelling)},
			},
			"ttl": schema.Int64Attribute{
				MarkdownDescription: fmt.Sprintf("The TTL in seconds, from %d to %d; %d when left out.", minTTL, maxTTL, defaultTTL),
				Optional:            true,
				Computed:            true,
				Default:             int64default.StaticInt64(defaultTTL),
			},
			"priority": optionalInteger("The priority of an `MX` or `SRV` record: required for those types, not allowed for others."),
			"weight":   optionalInteger(fmt.Sprintf("The weight of an `SRV` record, at most %d: required for that type, not allowed for others.", maxWeight)),
			"port":     optionalInteger("The port of an `SRV` record: required for that type, not allowed for others."),
			"flags":    optionalInteger("The flags of a `CAA` record: required for that type, not allowed for others."),
			"tag": schema.StringAttribute{
				MarkdownDescription: "The tag of a `CAA` record: required for that type, not allowed for others.",
				Optional:            true,
			},
		},
	}
}

// computedText is an attribute Superspace decides, which a change leaves as it is.
func computedText(description string) schema.StringAttribute {
	return schema.StringAttribute{
		MarkdownDescription: description,
		Computed:            true,
		PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
	}
}

// optionalInteger is a number that only some types of record have.
func optionalInteger(description string) schema.Int64Attribute {
	return schema.Int64Attribute{
		MarkdownDescription: description,
		Optional:            true,
	}
}

func (r *recordResource) Configure(_ context.Context, req resource.ConfigureRequest, _ *resource.ConfigureResponse) {
	// Nil until the provider is configured.
	r.data, _ = req.ProviderData.(*providerData)
}

func (r *recordResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var config recordModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(config.validate()...)
}

// ModifyPlan warns of a create that will find its record in the zone, before the apply deletes anything.
func (r *recordResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if r.data == nil || r.data.zones.planLookFailed.Load() || !req.State.Raw.IsNull() || req.Plan.Raw.IsNull() {
		return
	}

	var plan recordModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || !plan.known() {
		return
	}

	// A plan works without this look, and the apply reports what is wrong.
	zone, err := r.data.zones.readByName(ctx, plan.Zone.ValueString())
	if err != nil {
		// Each further look would try the API again, with all the client's retries.
		r.data.zones.planLookFailed.Store(true)
		return
	}

	record := plan.record()
	if existing, ok := standsInTheWay(zone, record); ok {
		resp.Diagnostics.AddWarning(
			"The record to create is already in the zone",
			fmt.Sprintf("%s\n\n%s", existsLead, existsDetail(zone.Name, record, existing)),
		)
	}
}

func (r *recordResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var config, plan recordModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(config.validate()...)
	if resp.Diagnostics.HasError() {
		return
	}

	ctx = tflog.SetField(ctx, "record", fmt.Sprintf("%s %s", plan.Type.ValueString(), plan.Name.ValueString()))
	summary := fmt.Sprintf("Cannot create record %q in zone %q", plan.Name.ValueString(), plan.Zone.ValueString())
	listed, err := r.data.zones.byName(ctx, plan.Zone.ValueString())
	if err != nil {
		resp.Diagnostics.AddError(summary, err.Error())
		return
	}

	sent, err := plan.create(listed.Name)
	if err != nil {
		resp.Diagnostics.AddError(summary, err.Error())
		return
	}

	unlock, err := r.data.zones.lockCreates(ctx, listed.ID)
	if err != nil {
		resp.Diagnostics.AddError(summary, err.Error())
		return
	}
	defer unlock()

	zone, err := r.data.zones.read(ctx, listed.ID)
	if err != nil {
		resp.Diagnostics.AddError(summary, err.Error())
		return
	}

	if existing, ok := standsInTheWay(zone, plan.record()); ok {
		resp.Diagnostics.AddError("The record exists already", existsDetail(zone.Name, plan.record(), existing))
		return
	}

	made, err := r.data.client.Records.Create(ctx, zone.ID, sent)
	if err != nil {
		// The API may have stored the record.
		r.data.zones.drop(zone.ID)
		resp.Diagnostics.AddError(summary, createFailure(err))
		return
	}

	r.data.zones.put(zone.ID, *made)

	plan.ID, plan.ZoneID = types.StringValue(made.ID), types.StringValue(zone.ID)
	plan.FQDN = types.StringValue(normalize.FQDN(zone.Name, made.Name))
	warnDifferences(&resp.Diagnostics, zone.Name, plan, *made)
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

// standsInTheWay returns the record of zone that is the one to create, and without one any CNAME on the name
// of a new CNAME. Superspace accepts a second CNAME on a name, which no resolver can use.
func standsInTheWay(zone models.Zone, record models.Record) (models.Record, bool) {
	same := func(other models.Record) bool {
		return normalize.SameRecord(zone.Name, record, other)
	}
	alias := func(other models.Record) bool {
		return record.Type == models.TypeCNAME && other.Type == models.TypeCNAME &&
			normalize.SameName(zone.Name, record.Name, other.Name)
	}

	for _, matches := range []func(models.Record) bool{same, alias} {
		if i := slices.IndexFunc(zone.Records, matches); i >= 0 {
			return zone.Records[i], true
		}
	}

	return models.Record{}, false
}

// existsDetail says what to do about a create of record that finds existing in the zone.
func existsDetail(zone string, record, existing models.Record) string {
	found := fmt.Sprintf(
		"Zone %q already holds the %s record %q with this value, as record %s.",
		zone,
		existing.Type,
		existing.Name,
		existing.ID,
	)
	if existing.Type == models.TypeCNAME && !normalize.SameValue(record.Type, record.Value, existing.Value) {
		found = fmt.Sprintf(
			"Zone %q already holds a CNAME record on %q with the value %q, as record %s, and a name takes one CNAME.",
			zone,
			existing.Name,
			existing.Value,
			existing.ID,
		)
	}

	return fmt.Sprintf(
		"%s\n\nWhen no resource manages that record, import it with the ID %s/%s.\n\n"+
			"When another resource of this configuration manages it and this apply changes or deletes it there, "+
			"as after renaming a resource without a `moved` block or after putting a list in another order, "+
			"import nothing: that record may be gone after this apply, and the next apply creates this one. "+
			"For a rename, a `moved` block before the apply avoids both.\n\n"+
			"When two resources of this configuration describe the same record, remove one of them.",
		found,
		zone,
		existing.ID,
	)
}

// createFailure returns the detail of a failed create, with what to do when the record may be stored.
func createFailure(err error) string {
	if !errors.Is(err, client.ErrMaybeStored) {
		return err.Error()
	}

	return fmt.Sprintf("%s\n\nThe next apply looks in the zone first, and gives the import ID when the record is there.", err)
}

func (r *recordResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var prior recordModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}

	summary := fmt.Sprintf("Cannot read %s in zone %q", prior.described(), prior.Zone.ValueString())
	zone, err := r.data.zones.readByName(ctx, prior.Zone.ValueString())
	if errors.Is(err, client.ErrZoneNotFound) {
		resp.Diagnostics.AddError(summary, fmt.Sprintf("%s\n\nWhen the zone is gone for good, `terraform state rm` takes its records out of the state.", err))
		return
	}
	if err != nil {
		resp.Diagnostics.AddError(summary, err.Error())
		return
	}

	// Only the record's own 404 takes it out of the state.
	record, err := r.find(ctx, zone, prior.ID.ValueString())
	if errors.Is(err, client.ErrNotFound) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError(summary, err.Error())
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, stored(prior, zone, record))...)
}

// find returns the record from the zone's copy. A zone's answer can lack a record, so one that is
// missing there is asked for by itself and kept in the copy.
func (r *recordResource) find(ctx context.Context, zone models.Zone, recordID string) (models.Record, error) {
	i := slices.IndexFunc(zone.Records, func(record models.Record) bool {
		return record.ID == recordID
	})
	if i >= 0 {
		return zone.Records[i], nil
	}

	record, err := r.data.client.Records.Get(ctx, zone.ID, recordID)
	if err != nil {
		return models.Record{}, err
	}

	r.data.zones.put(zone.ID, *record)

	return *record, nil
}

func (r *recordResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var config, plan, state recordModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(config.validate()...)
	if resp.Diagnostics.HasError() {
		return
	}

	change, differs := plan.changeFrom(state)
	if !differs {
		resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
		return
	}

	zoneID, recordID := state.ZoneID.ValueString(), state.ID.ValueString()
	summary := fmt.Sprintf("Cannot change %s in zone %q", state.described(), state.Zone.ValueString())
	if err := r.data.client.Records.Update(ctx, zoneID, recordID, change); err != nil {
		r.data.zones.drop(zoneID)
		resp.Diagnostics.AddError(summary, writeFailure(err))
		return
	}

	record, err := r.data.client.Records.Get(ctx, zoneID, recordID)
	if err != nil {
		r.data.zones.drop(zoneID)
		resp.Diagnostics.AddError(
			fmt.Sprintf("Changed %s in zone %q, but could not read it back", state.described(), state.Zone.ValueString()),
			fmt.Sprintf(
				"%s\n\nSuperspace accepted the change. The state keeps the old values; the next plan reads the record again, "+
					"and is empty when the change is stored as configured.",
				err,
			),
		)
		return
	}

	r.data.zones.put(zoneID, *record)
	warnDifferences(&resp.Diagnostics, plan.Zone.ValueString(), plan, *record)
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

func (r *recordResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state recordModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	zoneID, recordID := state.ZoneID.ValueString(), state.ID.ValueString()
	err := r.data.client.Records.Delete(ctx, zoneID, recordID)
	if err != nil && !errors.Is(err, client.ErrNotFound) {
		r.data.zones.drop(zoneID)
		resp.Diagnostics.AddError(
			fmt.Sprintf("Cannot delete %s in zone %q", state.described(), state.Zone.ValueString()),
			writeFailure(err),
		)
		return
	}

	r.data.zones.remove(zoneID, recordID)
}

// writeFailure returns the detail of a failed change or delete.
func writeFailure(err error) string {
	var apiError *client.APIError
	if errors.As(err, &apiError) && apiError.Code == redirectCode {
		return fmt.Sprintf("%s\n\nThe record belongs to a redirect in Superspace and is changed there.", err)
	}

	return err.Error()
}

// warnDifferences adds a warning when what Superspace stored does not mean what was sent.
func warnDifferences(diagnostics *diag.Diagnostics, zone string, sent recordModel, record models.Record) {
	entries := differences(zone, sent, record)
	if len(entries) == 0 {
		return
	}

	diagnostics.AddWarning(
		fmt.Sprintf("The stored %s record %q (ID %s) differs", record.Type, record.Name, record.ID),
		fmt.Sprintf(
			"Superspace stored record %s with another %s.\n\nThe next plan shows the difference as a change.",
			record.ID,
			strings.Join(entries, ", "),
		),
	)
}
