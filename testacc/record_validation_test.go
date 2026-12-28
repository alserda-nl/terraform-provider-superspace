package testacc

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/stretchr/testify/assert"
)

func TestRecord_IsCheckedWhilePlanning(t *testing.T) {
	cases := []struct {
		name       string
		recordName string
		recordType string
		value      string
		extra      []string
		expected   string
	}{
		{
			name:       "name",
			recordName: "w w",
			recordType: "A",
			value:      "192.0.2.1",
			expected:   `name "w w" holds white space`,
		},
		{
			name:       "TXT",
			recordName: "www",
			recordType: "TXT",
			value:      " text",
			expected:   "A TXT value cannot start or end with",
		},
		{
			name:       "A",
			recordName: "www",
			recordType: "A",
			value:      "example.org",
			expected:   `"example.org" is not an IPv4 address.`,
		},
		{
			name:       "AAAA",
			recordName: "www",
			recordType: "AAAA",
			value:      "192.0.2.1",
			expected:   `"192.0.2.1" is not an IPv6 address without a zone.`,
		},
		{
			name:       "host name",
			recordName: "www",
			recordType: "CNAME",
			value:      "www",
			expected:   `"www" is not a host name`,
		},
		{
			name:       "MX as a zone file has it",
			recordName: "www",
			recordType: "MX",
			value:      "10 mail.example.org",
			extra:      []string{"priority = 10"},
			expected:   "and no white space. The priority goes in `priority`.",
		},
		{
			name:       "SRV as a zone file has it",
			recordName: "_sip._tcp",
			recordType: "SRV",
			value:      "10 20 5060 sip.example.org",
			extra:      []string{"priority = 10", "weight = 20", "port = 5060"},
			expected:   "and no white space. `priority`, `weight` and `port` go in their own arguments.",
		},
		{
			name:       "SVCB",
			recordName: "www",
			recordType: "SVCB",
			value:      "svc.example.org",
			expected:   `does not start with a number from 0 to 65535`,
		},
		{
			name:       "TLSA",
			recordName: "www",
			recordType: "TLSA",
			value:      "3 1 1",
			expected:   `is not the four parts of a TLSA value`,
		},
		{
			name:       "ttl",
			recordName: "www",
			recordType: "A",
			value:      "192.0.2.1",
			extra:      []string{"ttl = 29"},
			expected:   "A TTL of 29 is outside 30 to 604799.",
		},
		{
			name:       "priority missing",
			recordName: "www",
			recordType: "MX",
			value:      "mail.example.org",
			expected:   "A record of type MX needs priority.",
		},
		{
			name:       "priority on another type",
			recordName: "www",
			recordType: "A",
			value:      "192.0.2.1",
			extra:      []string{"priority = 1"},
			expected:   "A record of type A has no priority.",
		},
		{
			name:       "weight missing",
			recordName: "_sip._tcp",
			recordType: "SRV",
			value:      "sip.example.org",
			extra:      []string{"priority = 1", "port = 5060"},
			expected:   "A record of type SRV needs weight.",
		},
		{
			name:       "port on another type",
			recordName: "www",
			recordType: "A",
			value:      "192.0.2.1",
			extra:      []string{"port = 1"},
			expected:   "A record of type A has no port.",
		},
		{
			name:       "weight over 100",
			recordName: "_sip._tcp",
			recordType: "SRV",
			value:      "sip.example.org",
			extra:      []string{"priority = 1", "weight = 101", "port = 5060"},
			expected:   "A weight of 101 is over 100.",
		},
		{
			name:       "tag missing",
			recordName: "www",
			recordType: "CAA",
			value:      "ca.example.net",
			extra:      []string{"flags = 0"},
			expected:   "A record of type CAA needs tag.",
		},
		{
			name:       "flags on another type",
			recordName: "www",
			recordType: "A",
			value:      "192.0.2.1",
			extra:      []string{"flags = 0"},
			expected:   "A record of type A has no flags.",
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			b := newFake(t)

			resource.Test(t, resource.TestCase{
				ProtoV6ProviderFactories: factories(t),
				Steps: []resource.TestStep{
					{
						Config:      b.providerBlock() + b.record("test", testCase.recordName, testCase.recordType, testCase.value, testCase.extra...),
						PlanOnly:    true,
						ExpectError: shown(testCase.expected),
					},
				},
			})

			assert.Empty(t, b.bodies(t, http.MethodPost))
		})
	}
}

func TestRecord_WhatIsKnownOnlyAtApplyIsCheckedThen(t *testing.T) {
	cases := []struct {
		name     string
		argument string
		known    string
		expected string
	}{
		{
			name:     "name",
			argument: "name",
			known:    "w w",
			expected: `name "w w" holds white space`,
		},
		{
			name:     "value",
			argument: "value",
			known:    "not-an-address",
			expected: `"not-an-address" is not an IPv4 address.`,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			b := newFake(t)
			arguments := map[string]string{
				"name":  `"www"`,
				"value": `"192.0.2.1"`,
			}
			arguments[testCase.argument] = "terraform_data.known.output"
			config := b.providerBlock() +
				fmt.Sprintf("resource \"terraform_data\" \"known\" {\n  input = %q\n}\n", testCase.known) +
				recordConfig(
					"test",
					fmt.Sprintf("zone = %q", b.zone.Name),
					fmt.Sprintf("name = %s", arguments["name"]),
					`type = "A"`,
					fmt.Sprintf("value = %s", arguments["value"]),
				)
			var planned bool

			resource.Test(t, resource.TestCase{
				ProtoV6ProviderFactories: factories(t),
				Steps: []resource.TestStep{
					{
						Config: config,
						ConfigPlanChecks: resource.ConfigPlanChecks{
							PreApply: []plancheck.PlanCheck{duringPlan(func() { planned = true })},
						},
						ExpectError: shown(testCase.expected),
					},
				},
			})

			assert.True(t, planned, "the plan did not pass")
			assert.Empty(t, b.bodies(t, http.MethodPost))
		})
	}
}
