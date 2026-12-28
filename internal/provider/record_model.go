package provider

import (
	"fmt"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/alserda-nl/go-superspace/models"
	"github.com/alserda-nl/go-superspace/normalize"
)

// recordModel is a superspace_dns_record as Terraform holds it.
type recordModel struct {
	ID       types.String `tfsdk:"id"`
	ZoneID   types.String `tfsdk:"zone_id"`
	FQDN     types.String `tfsdk:"fqdn"`
	Zone     types.String `tfsdk:"zone"`
	Name     types.String `tfsdk:"name"`
	Type     types.String `tfsdk:"type"`
	Value    types.String `tfsdk:"value"`
	TTL      types.Int64  `tfsdk:"ttl"`
	Priority types.Int64  `tfsdk:"priority"`
	Weight   types.Int64  `tfsdk:"weight"`
	Port     types.Int64  `tfsdk:"port"`
	Flags    types.Int64  `tfsdk:"flags"`
	Tag      types.String `tfsdk:"tag"`
}

// recordTypeOf returns the type with this name, for a name the resource takes, in capitals only.
func recordTypeOf(name string) (models.RecordType, bool) {
	for _, recordType := range models.CreatableTypes() {
		if recordType.String() == name {
			return recordType, true
		}
	}

	return 0, false
}

// typeNames lists the types the resource takes, as a text names them.
func typeNames() string {
	creatable := models.CreatableTypes()
	names := make([]string, 0, len(creatable))
	for _, recordType := range creatable {
		names = append(names, fmt.Sprintf("`%s`", recordType))
	}

	last := len(names) - 1

	return fmt.Sprintf("%s and %s", strings.Join(names[:last], ", "), names[last])
}

// known reports whether Terraform knows every field that says which record the model describes.
func (m recordModel) known() bool {
	fields := []attr.Value{m.Zone, m.Type, m.Name, m.Value, m.Priority, m.Weight, m.Port, m.Flags, m.Tag}

	return !slices.ContainsFunc(fields, attr.Value.IsUnknown)
}

// described returns the record as an error names it: its type, its name and its ID, or the ID alone before the first read.
func (m recordModel) described() string {
	if m.Type.IsNull() || m.Name.IsNull() {
		return fmt.Sprintf("record %s", m.ID.ValueString())
	}

	return fmt.Sprintf("%s record %q (ID %s)", m.Type.ValueString(), m.Name.ValueString(), m.ID.ValueString())
}

// create returns what the model sends for a new record in zone: its name and value as normalize gives them.
func (m recordModel) create(zone string) (models.RecordCreate, error) {
	record := m.record()

	name, err := normalize.Name(zone, record.Name)
	if err != nil {
		return models.RecordCreate{}, err
	}

	return models.RecordCreate{
		Type:     record.Type,
		Name:     name,
		Value:    normalize.Value(record.Type, record.Value),
		TTL:      record.TTL,
		Priority: record.Priority,
		Weight:   record.Weight,
		Port:     record.Port,
		Flags:    record.Flags,
		Tag:      record.Tag,
	}, nil
}

// changeFrom returns the fields that differ from state, and false when none does.
func (m recordModel) changeFrom(state recordModel) (models.RecordUpdate, bool) {
	record, had := m.record(), state.record()

	change := models.RecordUpdate{
		TTL:      changed(&record.TTL, &had.TTL),
		Priority: changed(record.Priority, had.Priority),
		Weight:   changed(record.Weight, had.Weight),
		Port:     changed(record.Port, had.Port),
		Flags:    changed(record.Flags, had.Flags),
		Tag:      changed(record.Tag, had.Tag),
	}
	if !normalize.SameValue(record.Type, record.Value, had.Value) {
		value := normalize.Value(record.Type, record.Value)
		change.Value = &value
	}

	return change, change != models.RecordUpdate{}
}

// changed returns value when it is set and is not what had holds.
func changed[T comparable](value, had *T) *T {
	if value == nil || sameField(value, had) {
		return nil
	}

	return value
}

// record returns what the model means as a record, for normalize.SameRecord.
func (m recordModel) record() models.Record {
	recordType, _ := recordTypeOf(m.Type.ValueString())

	return models.Record{
		Type:     recordType,
		Name:     m.Name.ValueString(),
		Value:    m.Value.ValueString(),
		TTL:      int(m.TTL.ValueInt64()),
		Priority: number(m.Priority),
		Weight:   number(m.Weight),
		Port:     number(m.Port),
		Flags:    number(m.Flags),
		Tag:      m.Tag.ValueStringPointer(),
	}.OwnFields()
}

// stored returns the model of a stored record: prior's spelling of zone, name and value where prior
// has one that means the same, the stored one where it is null or means something else, and null
// for a field the record's type does not have.
func stored(prior recordModel, zone models.Zone, record models.Record) recordModel {
	record = record.OwnFields()
	model := recordModel{
		ID:       types.StringValue(record.ID),
		ZoneID:   types.StringValue(zone.ID),
		FQDN:     types.StringValue(normalize.FQDN(zone.Name, record.Name)),
		Zone:     types.StringValue(zone.Name),
		Name:     types.StringValue(record.Name),
		Type:     types.StringValue(record.Type.String()),
		Value:    types.StringValue(record.Value),
		TTL:      types.Int64Value(int64(record.TTL)),
		Priority: optionalNumber(record.Priority),
		Weight:   optionalNumber(record.Weight),
		Port:     optionalNumber(record.Port),
		Flags:    optionalNumber(record.Flags),
		Tag:      types.StringPointerValue(record.Tag),
	}

	if !prior.Zone.IsNull() && sameZone(prior.Zone.ValueString(), zone.Name) {
		model.Zone = prior.Zone
	}
	if !prior.Name.IsNull() && normalize.SameName(zone.Name, prior.Name.ValueString(), record.Name) {
		model.Name = prior.Name
	}
	if !prior.Value.IsNull() && normalize.SameValue(record.Type, prior.Value.ValueString(), record.Value) {
		model.Value = prior.Value
	}

	return model
}

// differences lists, for each attribute whose stored value does not mean what was sent, both values.
func differences(zone string, sent recordModel, record models.Record) []string {
	expected, actual := sent.record(), record.OwnFields()
	value := normalize.Value(expected.Type, expected.Value)
	name := expected.Name
	if sent, err := normalize.Name(zone, expected.Name); err == nil {
		name = sent
	}

	sameName := normalize.SameName(zone, expected.Name, actual.Name)
	sameValue := normalize.SameValue(expected.Type, expected.Value, actual.Value)

	checks := []attributeCheck{
		compared("name", sameName, &name, &actual.Name),
		compared("type", expected.Type == actual.Type, new(expected.Type.String()), new(actual.Type.String())),
		compared("value", sameValue, &value, &actual.Value),
		compared("ttl", expected.TTL == actual.TTL, &expected.TTL, &actual.TTL),
		compared("priority", sameField(expected.Priority, actual.Priority), expected.Priority, actual.Priority),
		compared("weight", sameField(expected.Weight, actual.Weight), expected.Weight, actual.Weight),
		compared("port", sameField(expected.Port, actual.Port), expected.Port, actual.Port),
		compared("flags", sameField(expected.Flags, actual.Flags), expected.Flags, actual.Flags),
		compared("tag", sameField(expected.Tag, actual.Tag), expected.Tag, actual.Tag),
	}

	var entries []string
	for _, check := range checks {
		if !check.same {
			entries = append(entries, fmt.Sprintf("%s (sent %s, stored %s)", check.attribute, check.sent, check.stored))
		}
	}

	return entries
}

// attributeCheck is one attribute of a sent record next to the stored one.
type attributeCheck struct {
	attribute string
	same      bool
	sent      string
	stored    string
}

// compared returns the check of one attribute, with both values as a text shows them.
func compared[T comparable](attribute string, same bool, sent, stored *T) attributeCheck {
	return attributeCheck{
		attribute: attribute,
		same:      same,
		sent:      shownField(sent),
		stored:    shownField(stored),
	}
}

// shownField returns a field as a text shows it: a text in quotes, a number without, and none for a field that is not set.
func shownField[T comparable](value *T) string {
	if value == nil {
		return "none"
	}

	return fmt.Sprintf("%#v", *value)
}

// sameField holds for two unset fields, and for two set ones of one value.
func sameField[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == b
	}

	return *a == *b
}

// number returns the value as the client takes it, nil for none.
func number(value types.Int64) *int {
	if value.IsNull() || value.IsUnknown() {
		return nil
	}

	converted := int(value.ValueInt64())

	return &converted
}

// optionalNumber returns the value as Terraform takes it, null for none.
func optionalNumber(value *int) types.Int64 {
	if value == nil {
		return types.Int64Null()
	}

	return types.Int64Value(int64(*value))
}
