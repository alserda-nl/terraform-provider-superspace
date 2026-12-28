package provider

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/alserda-nl/go-superspace/client"
	"github.com/alserda-nl/go-superspace/models"
	"github.com/alserda-nl/go-superspace/normalize"
)

// importID is an import ID's parts: zone/record-id, zone/name/type or zone/name/type/value.
type importID struct {
	zone, name, recordType, value, recordID string
}

// parseImportID splits id into at most four parts, so that a value may hold a slash.
func parseImportID(id string) (importID, error) {
	parts := strings.SplitN(id, "/", 4)

	// Only the name may be empty, which is the zone's root.
	if len(parts) < 2 || parts[0] == "" || parts[len(parts)-1] == "" || (len(parts) == 4 && parts[2] == "") {
		return importID{}, fmt.Errorf("%q is not an import ID: give zone/record-id, zone/name/type or zone/name/type/value", id)
	}

	switch len(parts) {
	case 2:
		return importID{zone: parts[0], recordID: parts[1]}, nil
	case 3:
		return importID{
			zone:       parts[0],
			name:       parts[1],
			recordType: parts[2],
		}, nil
	default:
		return importID{
			zone:       parts[0],
			name:       parts[1],
			recordType: parts[2],
			value:      parts[3],
		}, nil
	}
}

func (r *recordResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	summary := fmt.Sprintf("Cannot import %q", req.ID)
	id, err := parseImportID(req.ID)
	if err != nil {
		resp.Diagnostics.AddError(summary, err.Error())
		return
	}

	zone, err := r.data.zones.readByName(ctx, id.zone)
	if err != nil {
		resp.Diagnostics.AddError(summary, err.Error())
		return
	}

	record, err := r.imported(ctx, zone, id)
	if err != nil {
		resp.Diagnostics.AddError(summary, err.Error())
		return
	}

	if _, ok := recordTypeOf(record.Type.String()); !ok {
		resp.Diagnostics.AddError(summary, fmt.Sprintf("Record %s is of type %s, which this resource does not manage.", record.ID, record.Type))
		return
	}

	// The ID's own spelling stays in the state.
	prior := recordModel{Zone: types.StringValue(id.zone)}
	if id.recordID == "" {
		prior.Name = types.StringValue(id.name)
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, stored(prior, zone, record))...)
}

// imported returns the one record of zone that id names.
func (r *recordResource) imported(ctx context.Context, zone models.Zone, id importID) (models.Record, error) {
	if id.recordID != "" {
		record, err := r.find(ctx, zone, id.recordID)
		if errors.Is(err, client.ErrNotFound) {
			return models.Record{}, fmt.Errorf("zone %q holds no record with the ID %q; to import by name, give zone/name/type: %w", zone.Name, id.recordID, err)
		}

		return record, err
	}

	recordType, ok := recordTypeOf(id.recordType)
	if !ok {
		// A slash in a name moves its second half to where the type stands.
		return models.Record{}, fmt.Errorf("%q is none of %s, in capitals; a record whose name holds a slash is imported by zone/record-id", id.recordType, typeNames())
	}

	// Superspace promises no order, and the errors below list the records.
	slices.SortFunc(zone.Records, func(a, b models.Record) int {
		return cmp.Or(strings.Compare(a.Value, b.Value), strings.Compare(a.ID, b.ID))
	})

	var named, found []models.Record
	for _, record := range zone.Records {
		if record.Type != recordType || !normalize.SameName(zone.Name, id.name, record.Name) {
			continue
		}
		named = append(named, record)
		if id.value == "" || normalize.SameValue(recordType, id.value, record.Value) {
			found = append(found, record)
		}
	}

	switch {
	case len(found) == 1:
		return found[0], nil
	case len(found) > 1:
		return models.Record{}, severalRecords(zone.Name, id.value, found)
	case len(named) == 0:
		return models.Record{}, fmt.Errorf("zone %q holds no %s record %q", zone.Name, recordType, id.name)
	}

	held := make([]string, 0, len(named))
	for _, record := range named {
		held = append(held, fmt.Sprintf("%q (ID %s)", record.Value, record.ID))
	}

	return models.Record{}, fmt.Errorf(
		"zone %q holds no %s record %q with that value; it holds %s",
		zone.Name,
		recordType,
		id.name,
		strings.Join(held, ", "),
	)
}

// severalRecords returns the error for an import ID that names more than one record: with the IDs alone when it gave a value.
func severalRecords(zone, value string, found []models.Record) error {
	ids := make([]string, 0, len(found))
	valued := make([]string, 0, len(found))
	for _, record := range found {
		ids = append(ids, record.ID)
		valued = append(valued, fmt.Sprintf("%s with the value %q", record.ID, record.Value))
	}

	if value != "" {
		return fmt.Errorf(
			"zone %q holds %d such records, with the IDs %s: import one by zone/record-id",
			zone,
			len(found),
			strings.Join(ids, " and "),
		)
	}

	return fmt.Errorf(
		"zone %q holds %d such records: %s. Import one by zone/name/type/value, or by zone/record-id when they share their value too",
		zone,
		len(found),
		strings.Join(valued, ", "),
	)
}
