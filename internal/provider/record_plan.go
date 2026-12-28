package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/alserda-nl/go-superspace/normalize"
)

// keepSpelling plans the state's value when same reports that the configured one means the same.
func keepSpelling(same func(ctx context.Context, req planmodifier.StringRequest) bool) planmodifier.String {
	return spellingModifier{same: same}
}

// spellingModifier is keepSpelling's plan modifier.
type spellingModifier struct {
	same func(ctx context.Context, req planmodifier.StringRequest) bool
}

func (m spellingModifier) Description(context.Context) string {
	return "Another spelling of the same value is not a change."
}

func (m spellingModifier) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (m spellingModifier) PlanModifyString(ctx context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	if req.State.Raw.IsNull() || req.StateValue.IsNull() || req.PlanValue.IsUnknown() {
		return
	}

	if m.same(ctx, req) {
		resp.PlanValue = req.StateValue
	}
}

// sameZoneSpelling reports whether the planned zone is the state's.
func sameZoneSpelling(_ context.Context, req planmodifier.StringRequest) bool {
	return sameZone(req.PlanValue.ValueString(), req.StateValue.ValueString())
}

// sameNameSpelling reports whether the planned name is the state's in the configured zone.
func sameNameSpelling(ctx context.Context, req planmodifier.StringRequest) bool {
	zone, ok := configured(ctx, req, "zone")

	return ok && normalize.SameName(zone, req.PlanValue.ValueString(), req.StateValue.ValueString())
}

// sameValueSpelling reports whether the planned value is the state's for the configured type.
func sameValueSpelling(ctx context.Context, req planmodifier.StringRequest) bool {
	name, ok := configured(ctx, req, "type")
	if !ok {
		return false
	}

	recordType, ok := recordTypeOf(name)

	return ok && normalize.SameValue(recordType, req.PlanValue.ValueString(), req.StateValue.ValueString())
}

// configured returns the configuration's text of an attribute, and false while it is unknown.
func configured(ctx context.Context, req planmodifier.StringRequest, attribute string) (string, bool) {
	var value types.String
	diagnostics := req.Config.GetAttribute(ctx, path.Root(attribute), &value)

	return value.ValueString(), !diagnostics.HasError() && !value.IsUnknown() && !value.IsNull()
}
