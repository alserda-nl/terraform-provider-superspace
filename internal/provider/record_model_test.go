package provider

import (
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/alserda-nl/go-superspace/models"
)

func TestRecordTypeOf(t *testing.T) {
	cases := []struct {
		name     string
		typeName string
		expected models.RecordType
		known    bool
	}{
		{
			name:     "A",
			typeName: "A",
			expected: models.TypeA,
			known:    true,
		},
		{
			name:     "AAAA",
			typeName: "AAAA",
			expected: models.TypeAAAA,
			known:    true,
		},
		{
			name:     "CNAME",
			typeName: "CNAME",
			expected: models.TypeCNAME,
			known:    true,
		},
		{
			name:     "TXT",
			typeName: "TXT",
			expected: models.TypeTXT,
			known:    true,
		},
		{
			name:     "MX",
			typeName: "MX",
			expected: models.TypeMX,
			known:    true,
		},
		{
			name:     "SRV",
			typeName: "SRV",
			expected: models.TypeSRV,
			known:    true,
		},
		{
			name:     "CAA",
			typeName: "CAA",
			expected: models.TypeCAA,
			known:    true,
		},
		{
			name:     "NS",
			typeName: "NS",
			expected: models.TypeNS,
			known:    true,
		},
		{
			name:     "SVCB",
			typeName: "SVCB",
			expected: models.TypeSVCB,
			known:    true,
		},
		{
			name:     "HTTPS",
			typeName: "HTTPS",
			expected: models.TypeHTTPS,
			known:    true,
		},
		{
			name:     "TLSA",
			typeName: "TLSA",
			expected: models.TypeTLSA,
			known:    true,
		},
		{name: "lower case", typeName: "a"},
		{name: "mixed case", typeName: "Cname"},
		{name: "a type of the platform", typeName: "FLATTEN"},
		{name: "a type that cannot be created", typeName: "PTR"},
		{name: "no name", typeName: ""},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			actual, known := recordTypeOf(testCase.typeName)

			assert.Equal(t, testCase.expected, actual, "recordTypeOf(%q)", testCase.typeName)
			assert.Equal(t, testCase.known, known, "recordTypeOf(%q)", testCase.typeName)
		})
	}
}

// modelOf returns a model of a record in example.com with the default TTL and no field of one type only.
func modelOf(recordType, name, value string) recordModel {
	return recordModel{
		Zone:  types.StringValue("example.com"),
		Name:  types.StringValue(name),
		Type:  types.StringValue(recordType),
		Value: types.StringValue(value),
		TTL:   types.Int64Value(defaultTTL),
	}
}

// withEveryField sets each field that only some types have.
func withEveryField(model recordModel) recordModel {
	model.Priority = types.Int64Value(10)
	model.Weight = types.Int64Value(20)
	model.Port = types.Int64Value(443)
	model.Flags = types.Int64Value(128)
	model.Tag = types.StringValue("issue")

	return model
}

func TestRecordModel_Create(t *testing.T) {
	cases := []struct {
		name     string
		model    recordModel
		expected models.RecordCreate
	}{
		{
			name:  "an A named in full",
			model: withEveryField(modelOf("A", "WWW.Example.com.", "192.0.2.1")),
			expected: models.RecordCreate{
				Type:  models.TypeA,
				Name:  "www",
				Value: "192.0.2.1",
				TTL:   defaultTTL,
			},
		},
		{
			name:  "a CNAME with a dot after its host",
			model: withEveryField(modelOf("CNAME", "www", "target.example.org.")),
			expected: models.RecordCreate{
				Type:  models.TypeCNAME,
				Name:  "www",
				Value: "target.example.org",
				TTL:   defaultTTL,
			},
		},
		{
			name:  "an MX without a host",
			model: withEveryField(modelOf("MX", "@", ".")),
			expected: models.RecordCreate{
				Type:     models.TypeMX,
				Name:     "example.com",
				Value:    ".",
				TTL:      defaultTTL,
				Priority: new(10),
			},
		},
		{
			name:  "an SRV",
			model: withEveryField(modelOf("SRV", "_sip._tcp", "sip.example.org")),
			expected: models.RecordCreate{
				Type:     models.TypeSRV,
				Name:     "_sip._tcp",
				Value:    "sip.example.org",
				TTL:      defaultTTL,
				Priority: new(10),
				Weight:   new(20),
				Port:     new(443),
			},
		},
		{
			name:  "a CAA",
			model: withEveryField(modelOf("CAA", "", "ca.example.net")),
			expected: models.RecordCreate{
				Type:  models.TypeCAA,
				Name:  "example.com",
				Value: "ca.example.net",
				TTL:   defaultTTL,
				Flags: new(128),
				Tag:   new("issue"),
			},
		},
		{
			name:  "an HTTPS with its priority in the value",
			model: withEveryField(modelOf("HTTPS", "www", "1 . alpn=h2")),
			expected: models.RecordCreate{
				Type:  models.TypeHTTPS,
				Name:  "www",
				Value: "1 . alpn=h2",
				TTL:   defaultTTL,
			},
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			actual, err := testCase.model.create("example.com")

			require.NoError(t, err)
			assert.Equal(t, testCase.expected, actual, "create of %v", testCase.model)
		})
	}
}

func TestRecordModel_ChangeFrom(t *testing.T) {
	mx := withEveryField(modelOf("MX", "www", "mail.example.org"))
	srv := withEveryField(modelOf("SRV", "www", "sip.example.org"))
	caa := withEveryField(modelOf("CAA", "www", "ca.example.net"))

	cases := []struct {
		name     string
		state    recordModel
		change   func(planned *recordModel)
		expected models.RecordUpdate
		differs  bool
	}{
		{
			name:  "the value",
			state: mx,
			change: func(planned *recordModel) {
				planned.Value = types.StringValue("other.example.org.")
			},
			expected: models.RecordUpdate{Value: new("other.example.org")},
			differs:  true,
		},
		{
			name:  "the TTL",
			state: mx,
			change: func(planned *recordModel) {
				planned.TTL = types.Int64Value(600)
			},
			expected: models.RecordUpdate{TTL: new(600)},
			differs:  true,
		},
		{
			name:  "the priority",
			state: mx,
			change: func(planned *recordModel) {
				planned.Priority = types.Int64Value(0)
			},
			expected: models.RecordUpdate{Priority: new(0)},
			differs:  true,
		},
		{
			name:  "the weight",
			state: srv,
			change: func(planned *recordModel) {
				planned.Weight = types.Int64Value(30)
			},
			expected: models.RecordUpdate{Weight: new(30)},
			differs:  true,
		},
		{
			name:  "the port",
			state: srv,
			change: func(planned *recordModel) {
				planned.Port = types.Int64Value(8443)
			},
			expected: models.RecordUpdate{Port: new(8443)},
			differs:  true,
		},
		{
			name:  "the flags",
			state: caa,
			change: func(planned *recordModel) {
				planned.Flags = types.Int64Value(0)
			},
			expected: models.RecordUpdate{Flags: new(0)},
			differs:  true,
		},
		{
			name:  "the tag",
			state: caa,
			change: func(planned *recordModel) {
				planned.Tag = types.StringValue("iodef")
			},
			expected: models.RecordUpdate{Tag: new("iodef")},
			differs:  true,
		},
		{
			name:  "a value in another spelling",
			state: mx,
			change: func(planned *recordModel) {
				planned.Value = types.StringValue("Mail.Example.org.")
			},
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			planned := testCase.state
			testCase.change(&planned)

			actual, differs := planned.changeFrom(testCase.state)

			assert.Equal(t, testCase.expected, actual, "changeFrom to %v", planned)
			assert.Equal(t, testCase.differs, differs, "changeFrom to %v", planned)
		})
	}
}

func TestStored_KeepsASpellingThatMeansTheSame(t *testing.T) {
	zone := models.Zone{ID: "0b000000-0000-4000-8000-000000000001", Name: "example.com"}
	cname := models.Record{
		ID:    "0c000000-0000-4000-8000-000000000001",
		Type:  models.TypeCNAME,
		Name:  "www",
		Value: "target.example.org",
		TTL:   600,
	}
	root := models.Record{
		Type:  models.TypeA,
		Name:  "example.com",
		Value: "192.0.2.1",
	}

	cases := []struct {
		name          string
		prior         recordModel
		record        models.Record
		expectedZone  string
		expectedName  string
		expectedValue string
		expectedFQDN  string
		expectedTTL   int64
		// expectedPriority is null where a case gives none.
		expectedPriority types.Int64
	}{
		{
			name: "another spelling of all three",
			prior: recordModel{
				Zone:  types.StringValue("Example.COM."),
				Name:  types.StringValue("WWW.example.com"),
				Value: types.StringValue("Target.Example.org."),
			},
			record:        cname,
			expectedZone:  "Example.COM.",
			expectedName:  "WWW.example.com",
			expectedValue: "Target.Example.org.",
			expectedFQDN:  "www.example.com",
			expectedTTL:   600,
		},
		{
			name: "three that mean something else",
			prior: recordModel{
				Zone:  types.StringValue("example.org"),
				Name:  types.StringValue("mail"),
				Value: types.StringValue("other.example.org"),
			},
			record:        cname,
			expectedZone:  "example.com",
			expectedName:  "www",
			expectedValue: "target.example.org",
			expectedFQDN:  "www.example.com",
			expectedTTL:   600,
		},
		{
			name:          "nothing before",
			record:        cname,
			expectedZone:  "example.com",
			expectedName:  "www",
			expectedValue: "target.example.org",
			expectedFQDN:  "www.example.com",
			expectedTTL:   600,
		},
		{
			name:          "the root, with nothing before",
			record:        root,
			expectedZone:  "example.com",
			expectedName:  "example.com",
			expectedValue: "192.0.2.1",
			expectedFQDN:  "example.com",
			expectedTTL:   0,
		},
		{
			name:          "the root, written as a sign before",
			prior:         recordModel{Name: types.StringValue("@")},
			record:        root,
			expectedZone:  "example.com",
			expectedName:  "@",
			expectedValue: "192.0.2.1",
			expectedFQDN:  "example.com",
			expectedTTL:   0,
		},
		{
			name:          "a stored TTL other than the one before",
			prior:         modelOf("CNAME", "www", "target.example.org"),
			record:        cname,
			expectedZone:  "example.com",
			expectedName:  "www",
			expectedValue: "target.example.org",
			expectedFQDN:  "www.example.com",
			expectedTTL:   600,
		},
		{
			name:  "a stored priority other than the one before",
			prior: withEveryField(modelOf("MX", "mail", "mail.example.org")),
			record: models.Record{
				Type:     models.TypeMX,
				Name:     "mail",
				Value:    "mail.example.org",
				TTL:      600,
				Priority: new(30),
			},
			expectedZone:     "example.com",
			expectedName:     "mail",
			expectedValue:    "mail.example.org",
			expectedFQDN:     "mail.example.com",
			expectedTTL:      600,
			expectedPriority: types.Int64Value(30),
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			actual := stored(testCase.prior, zone, testCase.record)

			assert.Equal(t, testCase.expectedZone, actual.Zone.ValueString(), "zone of stored(%v)", testCase.prior)
			assert.Equal(t, testCase.expectedName, actual.Name.ValueString(), "name of stored(%v)", testCase.prior)
			assert.Equal(t, testCase.expectedValue, actual.Value.ValueString(), "value of stored(%v)", testCase.prior)
			assert.Equal(t, testCase.expectedFQDN, actual.FQDN.ValueString(), "fqdn of stored(%v)", testCase.prior)
			assert.Equal(t, testCase.expectedTTL, actual.TTL.ValueInt64(), "ttl of stored(%v)", testCase.prior)
			assert.Equal(t, testCase.expectedPriority, actual.Priority, "priority of stored(%v)", testCase.prior)
		})
	}
}

func TestStored_LeavesAFieldTheTypeDoesNotHaveNull(t *testing.T) {
	// The API returns a priority next to an SVCB or HTTPS value.
	record := models.Record{
		Type:     models.TypeSVCB,
		Name:     "www",
		Value:    "1 . alpn=h2",
		Priority: new(1),
	}

	actual := stored(recordModel{}, models.Zone{Name: "example.com"}, record)

	assert.Equal(t, "SVCB", actual.Type.ValueString())
	assert.True(t, actual.Priority.IsNull(), "priority")
	assert.True(t, actual.Weight.IsNull(), "weight")
	assert.True(t, actual.Port.IsNull(), "port")
	assert.True(t, actual.Flags.IsNull(), "flags")
	assert.True(t, actual.Tag.IsNull(), "tag")
}

func TestDifferences(t *testing.T) {
	sent := withEveryField(modelOf("MX", "WWW", "Mail.Example.org."))
	asSent := models.Record{
		Type:     models.TypeMX,
		Name:     "www",
		Value:    "mail.example.org",
		TTL:      defaultTTL,
		Priority: new(10),
	}

	cases := []struct {
		name     string
		change   func(record *models.Record)
		expected []string
	}{
		{
			name:   "stored as sent",
			change: func(*models.Record) {},
		},
		{
			name: "another name",
			change: func(record *models.Record) {
				record.Name = "other"
			},
			expected: []string{`name (sent "www", stored "other")`},
		},
		{
			name: "another value",
			change: func(record *models.Record) {
				record.Value = "other.example.org"
			},
			expected: []string{`value (sent "Mail.Example.org", stored "other.example.org")`},
		},
		{
			name: "another TTL",
			change: func(record *models.Record) {
				record.TTL = 600
			},
			expected: []string{"ttl (sent 14400, stored 600)"},
		},
		{
			name: "another priority",
			change: func(record *models.Record) {
				record.Priority = new(20)
			},
			expected: []string{"priority (sent 10, stored 20)"},
		},
		{
			name: "no priority and another TTL",
			change: func(record *models.Record) {
				record.TTL = 600
				record.Priority = nil
			},
			expected: []string{"ttl (sent 14400, stored 600)", "priority (sent 10, stored none)"},
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			record := asSent
			testCase.change(&record)

			actual := differences("example.com", sent, record)

			assert.Equal(t, testCase.expected, actual, "differences of %v", record)
		})
	}
}

func TestTypeNames(t *testing.T) {
	expected := "`A`, `AAAA`, `CNAME`, `TXT`, `MX`, `SRV`, `CAA`, `NS`, `SVCB`, `HTTPS` and `TLSA`"

	actual := typeNames()

	assert.Equal(t, expected, actual)
}

func TestRecordModel_Described(t *testing.T) {
	const id = "0c000000-0000-4000-8000-000000000001"
	cases := []struct {
		name     string
		model    recordModel
		expected string
	}{
		{
			name:     "with a type and a name",
			model:    modelOf("A", "www", "192.0.2.1"),
			expected: `A record "www" (ID 0c000000-0000-4000-8000-000000000001)`,
		},
		{
			name:     "before the first read",
			model:    recordModel{},
			expected: "record 0c000000-0000-4000-8000-000000000001",
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			model := testCase.model
			model.ID = types.StringValue(id)

			actual := model.described()

			assert.Equal(t, testCase.expected, actual, "described() of %v", model)
		})
	}
}

func TestRecordModel_Known(t *testing.T) {
	cases := []struct {
		name     string
		change   func(model *recordModel)
		expected bool
	}{
		{
			name:     "every field known, the optional ones not set",
			change:   func(*recordModel) {},
			expected: true,
		},
		{
			name: "an unknown zone",
			change: func(model *recordModel) {
				model.Zone = types.StringUnknown()
			},
		},
		{
			name: "an unknown type",
			change: func(model *recordModel) {
				model.Type = types.StringUnknown()
			},
		},
		{
			name: "an unknown name",
			change: func(model *recordModel) {
				model.Name = types.StringUnknown()
			},
		},
		{
			name: "an unknown value",
			change: func(model *recordModel) {
				model.Value = types.StringUnknown()
			},
		},
		{
			name: "an unknown priority",
			change: func(model *recordModel) {
				model.Priority = types.Int64Unknown()
			},
		},
		{
			name: "an unknown weight",
			change: func(model *recordModel) {
				model.Weight = types.Int64Unknown()
			},
		},
		{
			name: "an unknown port",
			change: func(model *recordModel) {
				model.Port = types.Int64Unknown()
			},
		},
		{
			name: "an unknown flags",
			change: func(model *recordModel) {
				model.Flags = types.Int64Unknown()
			},
		},
		{
			name: "an unknown tag",
			change: func(model *recordModel) {
				model.Tag = types.StringUnknown()
			},
		},
		{
			name: "an unknown ID, which Superspace decides",
			change: func(model *recordModel) {
				model.ID = types.StringUnknown()
			},
			expected: true,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			model := modelOf("A", "www", "192.0.2.1")
			testCase.change(&model)

			actual := model.known()

			assert.Equal(t, testCase.expected, actual, "known of %v", model)
		})
	}
}
