package testacc

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/alserda-nl/go-superspace/models"
	"github.com/alserda-nl/go-superspace/normalize"
)

// recordAddress is the address of the record labelled "test".
const recordAddress = "superspace_dns_record.test"

// recordConfig returns a superspace_dns_record block with arguments, one a line.
func recordConfig(label string, arguments ...string) string {
	return fmt.Sprintf("resource \"superspace_dns_record\" %q {\n  %s\n}\n", label, strings.Join(arguments, "\n  "))
}

// record returns the block of a record in the backend's zone, with extra arguments after the value.
func (b *backend) record(label, name, recordType, value string, extra ...string) string {
	arguments := append(
		[]string{
			fmt.Sprintf("zone = %q", b.zone.Name),
			fmt.Sprintf("name = %q", b.name(name)),
			fmt.Sprintf("type = %q", recordType),
			fmt.Sprintf("value = %q", value),
		},
		extra...,
	)

	return recordConfig(label, arguments...)
}

// records returns the records the zone holds under name with this type.
func (b *backend) records(t *testing.T, name string, recordType models.RecordType) []models.Record {
	t.Helper()

	zone, err := b.client.Zones.Get(t.Context(), b.zone.ID)
	require.NoError(t, err)

	return slices.DeleteFunc(zone.Records, func(record models.Record) bool {
		return record.Type != recordType || !normalize.SameName(b.zone.Name, record.Name, b.name(name))
	})
}

// onlyRecord returns the one record the zone holds under name with this type.
func (b *backend) onlyRecord(t *testing.T, name string, recordType models.RecordType) models.Record {
	t.Helper()

	found := b.records(t, name, recordType)
	require.Len(t, found, 1, "records of %s %q", recordType, name)

	return found[0]
}

// stores checks that the zone holds one record of expected's name and type, and that it is expected.
func (b *backend) stores(t *testing.T, name string, expected models.Record) resource.TestCheckFunc {
	return func(*terraform.State) error {
		expected.Name = b.name(name)
		actual := b.onlyRecord(t, name, expected.Type)
		if !normalize.SameRecord(b.zone.Name, expected, actual) {
			return fmt.Errorf("the zone holds %+v, want %+v", actual, expected)
		}

		return nil
	}
}

// bodies returns the bodies of the requests of this method that the fake got.
func (b *backend) bodies(t *testing.T, method string) []string {
	t.Helper()

	var bodies []string
	for _, request := range b.requestsSince(t, 0) {
		if request.Method == method {
			bodies = append(bodies, string(request.Body))
		}
	}

	return bodies
}

func TestRecord_EveryTypeIsCreatedChangedAndDeleted(t *testing.T) {
	cases := []struct {
		name       string
		recordName string
		created    models.Record
		changed    models.Record
	}{
		{
			name:       "A",
			recordName: "a",
			created:    models.Record{Type: models.TypeA, Value: "192.0.2.1"},
			changed:    models.Record{Type: models.TypeA, Value: "192.0.2.2"},
		},
		{
			name:       "AAAA",
			recordName: "aaaa",
			created:    models.Record{Type: models.TypeAAAA, Value: "2001:db8::1"},
			changed:    models.Record{Type: models.TypeAAAA, Value: "2001:db8::2"},
		},
		{
			name:       "CNAME",
			recordName: "cname",
			created:    models.Record{Type: models.TypeCNAME, Value: "target.example.org"},
			changed:    models.Record{Type: models.TypeCNAME, Value: "other.example.org"},
		},
		{
			name:       "TXT",
			recordName: "txt",
			created:    models.Record{Type: models.TypeTXT, Value: "v=spf1 -all"},
			changed:    models.Record{Type: models.TypeTXT, Value: "v=spf1 ~all"},
		},
		{
			name:       "MX",
			recordName: "mx",
			created: models.Record{
				Type:     models.TypeMX,
				Value:    "mail.example.org",
				Priority: new(10),
			},
			changed: models.Record{
				Type:     models.TypeMX,
				Value:    "mail2.example.org",
				Priority: new(20),
			},
		},
		{
			name:       "SRV",
			recordName: "_sip._tcp",
			created: models.Record{
				Type:     models.TypeSRV,
				Value:    "sip.example.org",
				Priority: new(10),
				Weight:   new(20),
				Port:     new(5060),
			},
			changed: models.Record{
				Type:     models.TypeSRV,
				Value:    "sip2.example.org",
				Priority: new(30),
				Weight:   new(40),
				Port:     new(5061),
			},
		},
		{
			name:       "CAA",
			recordName: "caa",
			created: models.Record{
				Type:  models.TypeCAA,
				Value: "ca.example.net",
				Flags: new(0),
				Tag:   new("issue"),
			},
			changed: models.Record{
				Type:  models.TypeCAA,
				Value: "mailto:security@example.com",
				Flags: new(128),
				Tag:   new("iodef"),
			},
		},
		{
			name:       "NS",
			recordName: "sub",
			created:    models.Record{Type: models.TypeNS, Value: "ns1.example.net"},
			changed:    models.Record{Type: models.TypeNS, Value: "ns2.example.net"},
		},
		{
			name:       "SVCB",
			recordName: "_svc",
			created:    models.Record{Type: models.TypeSVCB, Value: "1 svc.example.net alpn=h2"},
			changed:    models.Record{Type: models.TypeSVCB, Value: "2 svc2.example.net alpn=h3"},
		},
		{
			name:       "HTTPS",
			recordName: "https",
			created:    models.Record{Type: models.TypeHTTPS, Value: "1 . alpn=h2"},
			changed:    models.Record{Type: models.TypeHTTPS, Value: "2 . alpn=h3"},
		},
		{
			name:       "TLSA",
			recordName: "_443._tcp",
			created:    models.Record{Type: models.TypeTLSA, Value: fmt.Sprintf("3 1 1 %s", strings.Repeat("ab", 32))},
			changed:    models.Record{Type: models.TypeTLSA, Value: fmt.Sprintf("3 1 1 %s", strings.Repeat("cd", 32))},
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			b := newBackend(t)
			block := func(record models.Record) string {
				var extra []string
				for _, field := range []struct {
					name  string
					value *int
				}{
					{name: "priority", value: record.Priority},
					{name: "weight", value: record.Weight},
					{name: "port", value: record.Port},
					{name: "flags", value: record.Flags},
				} {
					if field.value != nil {
						extra = append(extra, fmt.Sprintf("%s = %d", field.name, *field.value))
					}
				}
				if record.Tag != nil {
					extra = append(extra, fmt.Sprintf("tag = %q", *record.Tag))
				}

				return b.providerBlock() + b.record("test", testCase.recordName, record.Type.String(), record.Value, extra...)
			}

			resource.Test(t, resource.TestCase{
				ProtoV6ProviderFactories: factories(t),
				CheckDestroy: func(*terraform.State) error {
					if left := b.records(t, testCase.recordName, testCase.created.Type); len(left) > 0 {
						return fmt.Errorf("the zone still holds %+v", left)
					}

					return nil
				},
				Steps: []resource.TestStep{
					{
						Config: block(testCase.created),
						Check:  b.stores(t, testCase.recordName, testCase.created),
					},
					{
						Config: block(testCase.changed),
						ConfigPlanChecks: resource.ConfigPlanChecks{
							PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(recordAddress, plancheck.ResourceActionUpdate)},
						},
						Check: b.stores(t, testCase.recordName, testCase.changed),
					},
				},
			})
		})
	}
}

func TestRecord_ATypeInLowerCaseIsRefused(t *testing.T) {
	b := newFake(t)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config:      b.providerBlock() + b.record("test", "www", "a", "192.0.2.1"),
				PlanOnly:    true,
				ExpectError: shown("is none of `A`, `AAAA`, `CNAME`"),
			},
		},
	})

	assert.Empty(t, b.bodies(t, http.MethodPost))
}

func TestRecord_AChangeOutsideTerraformIsPutBack(t *testing.T) {
	b := newBackend(t)
	config := b.providerBlock() + b.record("test", "www", "A", "192.0.2.1")

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config: config,
			},
			{
				PreConfig: func() {
					record := b.onlyRecord(t, "www", models.TypeA)
					change := models.RecordUpdate{
						Value: new("198.51.100.1"),
						TTL:   new(600),
					}
					require.NoError(t, b.client.Records.Update(t.Context(), b.zone.ID, record.ID, change))
				},
				Config: config,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(recordAddress, plancheck.ResourceActionUpdate)},
				},
				Check: b.stores(t, "www", models.Record{
					Type:  models.TypeA,
					Value: "192.0.2.1",
					TTL:   14400,
				}),
			},
		},
	})
}

func TestRecord_TheTTLIs14400WhenLeftOut(t *testing.T) {
	b := newBackend(t)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config: b.providerBlock() + b.record("test", "www", "A", "192.0.2.1"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(recordAddress, "ttl", "14400"),
					func(*terraform.State) error {
						assert.Equal(t, 14400, b.onlyRecord(t, "www", models.TypeA).TTL)
						return nil
					},
				),
			},
		},
	})
}

func TestRecord_TheDefaultTTLIsSent(t *testing.T) {
	b := newFake(t)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config: b.providerBlock() + b.record("test", "www", "A", "192.0.2.1"),
			},
		},
	})

	posts := b.bodies(t, http.MethodPost)
	require.Len(t, posts, 1)
	assert.Contains(t, posts[0], `"ttl":14400`)
}

func TestRecord_AChangeSendsOnlyWhatChanged(t *testing.T) {
	b := newFake(t)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config: b.providerBlock() + b.record("test", "www", "A", "192.0.2.1"),
			},
			{
				Config: b.providerBlock() + b.record("test", "www", "A", "192.0.2.1", "ttl = 600"),
			},
		},
	})

	patches := b.bodies(t, http.MethodPatch)
	require.Len(t, patches, 1)
	assert.JSONEq(t, `{"dns_record":{"ttl":600}}`, patches[0])
}

func TestRecord_AChangeThatTurnsOutToBeASpellingSendsNothing(t *testing.T) {
	b := newFake(t)
	// The value is unknown while planning, as the output of a changed terraform_data is.
	config := func(host string) string {
		return b.providerBlock() +
			fmt.Sprintf("resource \"terraform_data\" \"host\" {\n  input = %q\n}\n", host) +
			recordConfig(
				"test",
				fmt.Sprintf("zone = %q", b.zone.Name),
				`name = "www"`,
				`type = "CNAME"`,
				`value = terraform_data.host.output`,
			)
	}

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config: config("target.example.org"),
			},
			{
				Config: config("target.example.org."),
				// Terraform plans again once the value is known, and then the state's spelling stays.
				Check: resource.TestCheckResourceAttr(recordAddress, "value", "target.example.org"),
			},
		},
	})

	assert.Empty(t, b.bodies(t, http.MethodPatch))
}

func TestRecord_TwoValuesOnOneNameAreTwoRecords(t *testing.T) {
	b := newBackend(t)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config: b.providerBlock() +
					b.record("first", "www", "A", "192.0.2.1") +
					b.record("second", "www", "A", "192.0.2.2") +
					b.record("primary", "mail", "MX", "mail.example.org", "priority = 10") +
					b.record("backup", "mail", "MX", "mail.example.org", "priority = 20"),
				Check: func(*terraform.State) error {
					assert.Len(t, b.records(t, "www", models.TypeA), 2)
					assert.Len(t, b.records(t, "mail", models.TypeMX), 2)

					return nil
				},
			},
		},
	})
}

func TestRecord_AnotherNameOrTypeMakesANewRecord(t *testing.T) {
	cases := []struct {
		name       string
		recordName string
		recordType string
		value      string
	}{
		{
			name:       "another name",
			recordName: "mail",
			recordType: "A",
			value:      "192.0.2.1",
		},
		{
			name:       "another type",
			recordName: "www",
			recordType: "TXT",
			value:      "192.0.2.1",
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			b := newBackend(t)

			resource.Test(t, resource.TestCase{
				ProtoV6ProviderFactories: factories(t),
				Steps: []resource.TestStep{
					{
						Config: b.providerBlock() + b.record("test", "www", "A", "192.0.2.1"),
					},
					{
						Config: b.providerBlock() + b.record("test", testCase.recordName, testCase.recordType, testCase.value),
						ConfigPlanChecks: resource.ConfigPlanChecks{
							PreApply: []plancheck.PlanCheck{
								plancheck.ExpectResourceAction(recordAddress, plancheck.ResourceActionDestroyBeforeCreate),
							},
						},
					},
				},
			})
		})
	}
}

func TestRecord_AnotherZoneMakesANewRecord(t *testing.T) {
	b := newFake(t)
	b.fake.SeedZone("example.org")
	config := func(zone string) string {
		return b.providerBlock() + recordConfig(
			"test",
			fmt.Sprintf("zone = %q", zone),
			`name = "www"`,
			`type = "A"`,
			`value = "192.0.2.1"`,
		)
	}

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config: config(b.zone.Name),
			},
			{
				Config: config("example.org"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(recordAddress, plancheck.ResourceActionDestroyBeforeCreate),
					},
				},
				Check: resource.TestCheckResourceAttr(recordAddress, "fqdn", "www.example.org"),
			},
		},
	})
}

func TestRecord_AChangeOfTTLLeavesARecordThatPointsAtItAlone(t *testing.T) {
	b := newBackend(t)
	alias := recordConfig(
		"alias",
		fmt.Sprintf("zone = %q", b.zone.Name),
		fmt.Sprintf("name = %q", b.name("alias")),
		`type = "CNAME"`,
		`value = superspace_dns_record.test.fqdn`,
	)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config: b.providerBlock() + b.record("test", "www", "A", "192.0.2.1") + alias,
				Check: func(*terraform.State) error {
					fullName := fmt.Sprintf("%s.%s", b.name("www"), b.zone.Name)
					actual := b.onlyRecord(t, "alias", models.TypeCNAME).Value
					assert.True(t, normalize.SameValue(models.TypeCNAME, fullName, actual), "the CNAME points at %q, want %q", actual, fullName)

					return nil
				},
			},
			{
				Config: b.providerBlock() + b.record("test", "www", "A", "192.0.2.1", "ttl = 600") + alias,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("superspace_dns_record.alias", plancheck.ResourceActionNoop),
					},
				},
			},
		},
	})
}

func TestRecord_APlanOfManyRecordsReadsEachZoneOnce(t *testing.T) {
	b := newFake(t)
	second := b.fake.SeedZone("example.org")
	config := b.providerBlock()
	for i := range 6 {
		for _, zone := range []string{b.zone.Name, second.Name} {
			config += recordConfig(
				fmt.Sprintf("%s_%d", strings.ReplaceAll(zone, ".", "_"), i),
				fmt.Sprintf("zone = %q", zone),
				fmt.Sprintf(`name = "host%d"`, i),
				`type = "A"`,
				`value = "192.0.2.1"`,
			)
		}
	}
	var count int

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config: config,
			},
			{
				PreConfig: func() {
					count = len(b.fake.Requests())
				},
				Config: config,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{duringPlan(func() {
						assert.ElementsMatch(
							t,
							[]string{
								"/api/dns_zones",
								zonePath(b.zone.ID),
								zonePath(second.ID),
							},
							b.pathsSince(t, count),
						)
					})},
				},
			},
		},
	})
}
