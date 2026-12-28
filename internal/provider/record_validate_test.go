package provider

import (
	"math"
	"net/netip"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
)

// edited returns a model of this record with edit made to it.
func edited(recordType, name, value string, edit func(*recordModel)) recordModel {
	model := modelOf(recordType, name, value)
	edit(&model)

	return model
}

func TestRecordModel_Validate(t *testing.T) {
	mx := func(value string) recordModel {
		return edited("MX", "www", value, func(m *recordModel) { m.Priority = types.Int64Value(10) })
	}
	srv := func(value string, weight int64) recordModel {
		return edited("SRV", "_sip._tcp", value, func(m *recordModel) {
			m.Priority, m.Weight, m.Port = types.Int64Value(10), types.Int64Value(weight), types.Int64Value(5060)
		})
	}
	caa := edited("CAA", "www", "ca.example.net", func(m *recordModel) {
		m.Flags, m.Tag = types.Int64Value(0), types.StringValue("issue")
	})
	ttl := func(seconds int64) recordModel {
		return edited("A", "www", "192.0.2.1", func(m *recordModel) { m.TTL = types.Int64Value(seconds) })
	}
	withEveryFieldSet := withEveryField(modelOf("A", "www", "192.0.2.1"))
	// An IPv4 address inside an IPv6 one, which the provider leaves to the API for an AAAA.
	mapped := netip.AddrFrom16(netip.MustParseAddr("192.0.2.1").As16()).String()

	cases := []struct {
		name     string
		model    recordModel
		expected []string
	}{
		{name: "a name", model: modelOf("A", "www.example.com", "192.0.2.1")},
		{
			name:     "a name with white space",
			model:    modelOf("A", "w w", "192.0.2.1"),
			expected: []string{"name"},
		},
		{
			name:     "a name with an empty label",
			model:    modelOf("A", "a..b", "192.0.2.1"),
			expected: []string{"name"},
		},
		{
			name:     "a name with a long label",
			model:    modelOf("A", strings.Repeat("a", 64), "192.0.2.1"),
			expected: []string{"name"},
		},
		{
			name:     "a name outside ASCII",
			model:    modelOf("A", "café", "192.0.2.1"),
			expected: []string{"name"},
		},
		{
			name:     "a name with a dot outside the zone",
			model:    modelOf("A", "www.", "192.0.2.1"),
			expected: []string{"name"},
		},
		{
			name:     "a name with the zone twice",
			model:    modelOf("A", "www.example.com.example.com", "192.0.2.1"),
			expected: []string{"name"},
		},
		{name: "a name in an unknown zone", model: edited("A", "w w", "192.0.2.1", func(m *recordModel) { m.Zone = types.StringUnknown() })},
		{name: "a TXT", model: modelOf("TXT", "www", `say "hello" twice`)},
		{
			name:     "a TXT with a space before",
			model:    modelOf("TXT", "www", " text"),
			expected: []string{"value"},
		},
		{
			name:     "a TXT with a tab after",
			model:    modelOf("TXT", "www", "text\t"),
			expected: []string{"value"},
		},
		{
			name:     "a TXT with a line break after",
			model:    modelOf("TXT", "www", "text\n"),
			expected: []string{"value"},
		},
		{
			name:     "a TXT in quotes",
			model:    modelOf("TXT", "www", `"text"`),
			expected: []string{"value"},
		},
		{name: "an A", model: modelOf("A", "www", "192.0.2.1")},
		{
			name:     "an A with an IPv6 address",
			model:    modelOf("A", "www", "2001:db8::1"),
			expected: []string{"value"},
		},
		{
			name:     "an A with a host name",
			model:    modelOf("A", "www", "example.org"),
			expected: []string{"value"},
		},
		{name: "an AAAA", model: modelOf("AAAA", "www", "2001:db8::1")},
		{name: "an AAAA with a mapped address", model: modelOf("AAAA", "www", mapped)},
		{
			name:     "an A with a mapped address",
			model:    modelOf("A", "www", mapped),
			expected: []string{"value"},
		},
		{
			name:     "an AAAA with an IPv4 address",
			model:    modelOf("AAAA", "www", "192.0.2.1"),
			expected: []string{"value"},
		},
		{
			name:     "an AAAA with a zone",
			model:    modelOf("AAAA", "www", "2001:db8::1%eth0"),
			expected: []string{"value"},
		},
		{name: "a CNAME with underscores", model: modelOf("CNAME", "www", "_x.validations.example.org.")},
		{
			name:     "a CNAME of one label",
			model:    modelOf("CNAME", "www", "www"),
			expected: []string{"value"},
		},
		{name: "a CNAME of a dot", model: modelOf("CNAME", "www", ".")},
		{
			name:     "a CNAME with two dots at the end",
			model:    modelOf("CNAME", "www", "example.org.."),
			expected: []string{"value"},
		},
		{
			name:     "an NS with white space",
			model:    modelOf("NS", "www", "ns 1.example.org"),
			expected: []string{"value"},
		},
		{name: "an MX of a dot", model: mx(".")},
		{
			name:     "an MX of one label",
			model:    mx("mail"),
			expected: []string{"value"},
		},
		{name: "an SRV of a dot", model: srv(".", 100)},
		{
			name:     "an SRV with an empty label",
			model:    srv("sip..example.org", 5),
			expected: []string{"value"},
		},
		{name: "an SVCB", model: modelOf("SVCB", "www", "0 svc.example.org.")},
		{
			name:     "an SVCB without a number",
			model:    modelOf("SVCB", "www", ". alpn=h2"),
			expected: []string{"value"},
		},
		{
			name:     "an HTTPS with a number too high",
			model:    modelOf("HTTPS", "www", "65536 ."),
			expected: []string{"value"},
		},
		{
			name:     "an HTTPS of a number alone",
			model:    modelOf("HTTPS", "www", "1"),
			expected: []string{"value"},
		},
		{name: "a TLSA", model: modelOf("TLSA", "www", "3  1 1 abab")},
		{
			name:     "a TLSA of three parts",
			model:    modelOf("TLSA", "www", "3 1 abab"),
			expected: []string{"value"},
		},
		{
			name:     "a TLSA of five parts",
			model:    modelOf("TLSA", "www", "3 1 1 abab cdcd"),
			expected: []string{"value"},
		},
		{name: "the lowest TTL", model: ttl(30)},
		{name: "the highest TTL", model: ttl(604799)},
		{
			name:     "a TTL too low",
			model:    ttl(29),
			expected: []string{"ttl"},
		},
		{
			name:     "a TTL too high",
			model:    ttl(604800),
			expected: []string{"ttl"},
		},
		{
			name:     "an MX without a priority",
			model:    modelOf("MX", "www", "mail.example.org"),
			expected: []string{"priority"},
		},
		{
			name:     "an SRV without its numbers",
			model:    modelOf("SRV", "www", "sip.example.org"),
			expected: []string{"priority", "weight", "port"},
		},
		{
			name:     "a weight over 100",
			model:    srv("sip.example.org", 101),
			expected: []string{"weight"},
		},
		{
			name: "numbers above 32 bits",
			model: edited("SRV", "_sip._tcp", "sip.example.org", func(m *recordModel) {
				above := types.Int64Value(math.MaxInt32 + 1)
				m.Priority, m.Weight, m.Port = above, above, above
			}),
			expected: []string{"priority", "weight", "port"},
		},
		{name: "a CAA", model: caa},
		{
			name:     "a CAA without flags and tag",
			model:    modelOf("CAA", "www", "ca.example.net"),
			expected: []string{"flags", "tag"},
		},
		{
			name:     "an A with every field",
			model:    withEveryFieldSet,
			expected: []string{"priority", "weight", "port", "flags", "tag"},
		},
		{
			name: "unknown values",
			model: edited("MX", "www", "", func(m *recordModel) {
				m.Name, m.Value = types.StringUnknown(), types.StringUnknown()
				m.TTL, m.Priority, m.Weight = types.Int64Unknown(), types.Int64Unknown(), types.Int64Unknown()
			}),
		},
		{
			name: "an unknown type",
			model: edited("", "www", " \"", func(m *recordModel) {
				m.Type, m.Priority = types.StringUnknown(), types.Int64Value(1)
			}),
		},
		{name: "a null type", model: edited("", "www", "x", func(m *recordModel) { m.Type = types.StringNull() })},
		{
			name:     "a type that is none",
			model:    modelOf("PTR", "www", "x"),
			expected: []string{"type"},
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			diagnostics := testCase.model.validate()

			var actual []string
			for _, diagnostic := range diagnostics {
				withPath, ok := diagnostic.(diag.DiagnosticWithPath)
				if assert.True(t, ok, "no attribute on %q", diagnostic.Summary()) {
					actual = append(actual, withPath.Path().String())
				}
			}

			assert.Equal(t, testCase.expected, actual, "validate() of %+v", testCase.model)
		})
	}
}
