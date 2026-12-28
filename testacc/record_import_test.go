package testacc

import (
	"fmt"
	"path"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/stretchr/testify/assert"

	"github.com/alserda-nl/go-superspace/models"
)

// importBlock returns an import block that brings id into the record labelled "test".
func importBlock(id string) string {
	return fmt.Sprintf("import {\n  to = %s\n  id = %q\n}\n", recordAddress, id)
}

// emptyPlan are the plan checks of a step that must change nothing.
func emptyPlan() resource.ConfigPlanChecks {
	return resource.ConfigPlanChecks{
		PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
	}
}

// createdAndImported are the steps that create config's records, import the one labelled "test" by id and expect no change.
func createdAndImported(config, id string) []resource.TestStep {
	return []resource.TestStep{
		{
			Config: config,
		},
		{
			ResourceName:      recordAddress,
			ImportState:       true,
			ImportStateId:     id,
			ImportStateVerify: true,
		},
		{
			Config:           config,
			ConfigPlanChecks: emptyPlan(),
		},
	}
}

func TestRecordImport_EveryType(t *testing.T) {
	cases := []struct {
		name       string
		recordName string
		recordType string
		value      string
		extra      []string
	}{
		{
			name:       "A",
			recordName: "a",
			recordType: "A",
			value:      "192.0.2.1",
		},
		{
			name:       "AAAA",
			recordName: "aaaa",
			recordType: "AAAA",
			value:      "2001:db8::1",
		},
		{
			name:       "CNAME",
			recordName: "cname",
			recordType: "CNAME",
			value:      "target.example.org",
		},
		{
			name:       "TXT",
			recordName: "txt",
			recordType: "TXT",
			value:      "v=spf1 -all",
		},
		{
			name:       "MX",
			recordName: "mx",
			recordType: "MX",
			value:      "mail.example.org",
			extra:      []string{"priority = 10"},
		},
		{
			name:       "SRV",
			recordName: "_sip._tcp",
			recordType: "SRV",
			value:      "sip.example.org",
			extra:      []string{"priority = 10", "weight = 20", "port = 5060"},
		},
		{
			name:       "CAA",
			recordName: "caa",
			recordType: "CAA",
			value:      "ca.example.net",
			extra:      []string{"flags = 0", `tag = "issue"`},
		},
		{
			name:       "NS",
			recordName: "sub",
			recordType: "NS",
			value:      "ns1.example.net",
		},
		{
			name:       "SVCB",
			recordName: "_svc",
			recordType: "SVCB",
			value:      "1 svc.example.net. alpn=h2",
		},
		{
			name:       "HTTPS",
			recordName: "https",
			recordType: "HTTPS",
			value:      "1 . alpn=h2",
		},
		{
			name:       "TLSA",
			recordName: "_443._tcp",
			recordType: "TLSA",
			value:      fmt.Sprintf("3 1 1 %s", strings.Repeat("ab", 32)),
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			b := newBackend(t)
			config := b.providerBlock() + b.record("test", testCase.recordName, testCase.recordType, testCase.value, testCase.extra...)
			id := fmt.Sprintf("%s/%s/%s", b.zone.Name, b.name(testCase.recordName), testCase.recordType)

			resource.Test(t, resource.TestCase{
				ProtoV6ProviderFactories: factories(t),
				Steps:                    createdAndImported(config, id),
			})
		})
	}
}

func TestRecordImport_ByValue(t *testing.T) {
	b := newBackend(t)
	config := b.providerBlock() +
		b.record("test", "www", "A", "192.0.2.1") +
		b.record("other", "www", "A", "192.0.2.2")
	id := fmt.Sprintf("%s/%s/A/192.0.2.1", b.zone.Name, b.name("www"))

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps:                    createdAndImported(config, id),
	})
}

func TestRecordImport_ByID(t *testing.T) {
	b := newBackend(t)
	config := b.providerBlock() +
		b.record("test", "www", "A", "192.0.2.1") +
		b.record("other", "www", "A", "192.0.2.2")
	steps := createdAndImported(config, "")
	// terraform-plugin-testing imports by the resource's ID, here with the zone's name in front.
	steps[1].ImportStateIdPrefix = fmt.Sprintf("%s/", b.zone.Name)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps:                    steps,
	})
}

func TestRecordImport_ByIDAsksForNoRecordTheZonesReadHolds(t *testing.T) {
	b := newFake(t)
	made := b.makeRecord(t, models.RecordCreate{
		Type:  models.TypeA,
		Name:  b.name("www"),
		Value: "192.0.2.1",
	})
	var count int

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				PreConfig: func() {
					count = len(b.fake.Requests())
				},
				Config: b.providerBlock() +
					b.record("test", "www", "A", "192.0.2.1") +
					importBlock(fmt.Sprintf("%s/%s", b.zone.Name, made.ID)),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						duringPlan(func() {
							assert.ElementsMatch(
								t,
								[]string{"/api/dns_zones", path.Join("/api/dns_zones", b.zone.ID)},
								b.pathsSince(t, count),
							)
						}),
						plancheck.ExpectEmptyPlan(),
					},
				},
			},
		},
	})
}

func TestRecordImport_TheRootByAtByAnEmptyNameAndByID(t *testing.T) {
	cases := []struct {
		name string
		id   func(zone, recordID string) string
	}{
		{name: "by @", id: func(zone, _ string) string {
			return fmt.Sprintf("%s/@/TXT", zone)
		}},
		{name: "by an empty name", id: func(zone, _ string) string {
			return fmt.Sprintf("%s//TXT", zone)
		}},
		{name: "by ID", id: func(zone, recordID string) string {
			return fmt.Sprintf("%s/%s", zone, recordID)
		}},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			b := newFake(t)
			made := b.makeRecord(t, models.RecordCreate{
				Type:  models.TypeTXT,
				Name:  "@",
				Value: "text",
			})
			config := b.providerBlock() + recordConfig(
				"test",
				fmt.Sprintf("zone = %q", b.zone.Name),
				`name = "@"`,
				`type = "TXT"`,
				`value = "text"`,
			)

			resource.Test(t, resource.TestCase{
				ProtoV6ProviderFactories: factories(t),
				Steps: []resource.TestStep{
					{
						Config:           config + importBlock(testCase.id(b.zone.Name, made.ID)),
						ConfigPlanChecks: emptyPlan(),
					},
				},
			})
		})
	}
}

func TestRecordImport_SeveralRecordsFailWithTheirIDs(t *testing.T) {
	b := newBackend(t)
	// The error lists the records by value, in whatever order Superspace gives them.
	second := b.makeRecord(t, models.RecordCreate{
		Type:  models.TypeA,
		Name:  b.name("www"),
		Value: "192.0.2.2",
	})
	first := b.makeRecord(t, models.RecordCreate{
		Type:  models.TypeA,
		Name:  b.name("www"),
		Value: "192.0.2.1",
	})
	config := b.providerBlock() + b.record("test", "www", "A", "192.0.2.1")

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config: config + importBlock(fmt.Sprintf("%s/%s/A", b.zone.Name, b.name("www"))),
				ExpectError: shown(fmt.Sprintf(
					`holds 2 such records: %s with the value "192.0.2.1", %s with the value "192.0.2.2". `+
						"Import one by zone/name/type/value, or by zone/record-id when they share their value too",
					first.ID,
					second.ID,
				)),
			},
		},
	})
}

func TestRecordImport_SaysWhatIsWrongWithAnID(t *testing.T) {
	const unknownID = "0c000000-0000-4000-8000-0000000000aa"
	cases := []struct {
		name string
		// values are the A records on www before the import.
		values   []string
		id       string
		expected func(ids []string) string
	}{
		{
			name: "a record ID the zone lacks",
			id:   unknownID,
			expected: func([]string) string {
				return fmt.Sprintf("zone %q holds no record with the ID %q; to import by name, give zone/name/type: ", zoneName, unknownID)
			},
		},
		{
			name: "a name with a slash",
			id:   "a/b/A",
			expected: func([]string) string {
				return "in capitals; a record whose name holds a slash is imported by zone/record-id"
			},
		},
		{
			name:   "another value",
			values: []string{"192.0.2.2", "192.0.2.1"},
			id:     "www/A/192.0.2.9",
			expected: func(ids []string) string {
				return fmt.Sprintf(
					`zone %q holds no A record "www" with that value; it holds "192.0.2.1" (ID %s), "192.0.2.2" (ID %s)`,
					zoneName,
					ids[1],
					ids[0],
				)
			},
		},
		{
			name: "no record of the name",
			id:   "www/A/192.0.2.9",
			expected: func([]string) string {
				return fmt.Sprintf(`zone %q holds no A record "www"`, zoneName)
			},
		},
		{
			name:   "two records of one value",
			values: []string{"192.0.2.1", "192.0.2.1"},
			id:     "www/A/192.0.2.1",
			expected: func(ids []string) string {
				return fmt.Sprintf("zone %q holds 2 such records, with the IDs %s and %s: import one by zone/record-id", zoneName, ids[0], ids[1])
			},
		},
		{
			name:   "two records of a name and a type",
			values: []string{"192.0.2.1", "192.0.2.2"},
			id:     "www/A",
			expected: func(ids []string) string {
				return fmt.Sprintf(
					`zone %q holds 2 such records: %s with the value "192.0.2.1", %s with the value "192.0.2.2". `+
						"Import one by zone/name/type/value, or by zone/record-id when they share their value too",
					zoneName,
					ids[0],
					ids[1],
				)
			},
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			b := newFake(t)
			var ids []string
			for _, value := range testCase.values {
				made := b.makeRecord(t, models.RecordCreate{
					Type:  models.TypeA,
					Name:  b.name("www"),
					Value: value,
				})
				ids = append(ids, made.ID)
			}
			config := b.providerBlock() + b.record("test", "www", "A", "192.0.2.1")

			resource.Test(t, resource.TestCase{
				ProtoV6ProviderFactories: factories(t),
				Steps: []resource.TestStep{
					{
						Config:      config + importBlock(fmt.Sprintf("%s/%s", b.zone.Name, testCase.id)),
						ExpectError: shown(testCase.expected(ids)),
					},
				},
			})
		})
	}
}

// A pull zone's record is as Superspace's API documentation describes it.
func TestRecordImport_ARecordOnlyThePlatformMakesIsRefused(t *testing.T) {
	b := newFake(t)
	made := b.fake.SeedRecord(b.zone.ID, models.Record{
		Type:  models.TypePullZone,
		Name:  "cdn",
		Value: "target.example.org",
		TTL:   300,
	})
	config := b.providerBlock() + b.record("test", "cdn", "CNAME", "target.example.org")

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config:      config + importBlock(fmt.Sprintf("%s/%s", b.zone.Name, made.ID)),
				ExpectError: shown("is of type PullZone, which this resource does not manage."),
			},
		},
	})
}

func TestRecordImport_ThePlanIsEmptyInAnotherSpelling(t *testing.T) {
	b := newBackend(t)
	b.makeRecord(t, models.RecordCreate{
		Type:  models.TypeCNAME,
		Name:  b.name("www"),
		Value: "target.example.org",
	})
	config := b.providerBlock() + recordConfig(
		"test",
		fmt.Sprintf("zone = %q", fmt.Sprintf("%s.", strings.ToUpper(b.zone.Name))),
		fmt.Sprintf("name = %q", fmt.Sprintf("%s.%s", strings.ToUpper(b.name("www")), b.zone.Name)),
		`type = "CNAME"`,
		`value = "Target.Example.ORG."`,
	)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config:           config + importBlock(fmt.Sprintf("%s/%s/CNAME", b.zone.Name, b.name("www"))),
				ConfigPlanChecks: emptyPlan(),
			},
		},
	})
}

func TestRecordImport_TheStateKeepsTheSpellingOfTheID(t *testing.T) {
	b := newBackend(t)
	b.makeRecord(t, models.RecordCreate{
		Type:  models.TypeA,
		Name:  b.name("www"),
		Value: "192.0.2.1",
	})
	zone, name := strings.ToUpper(b.zone.Name), strings.ToUpper(b.name("www"))
	config := b.providerBlock() + b.record("test", "www", "A", "192.0.2.1")

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config:           config + importBlock(fmt.Sprintf("%s/%s/A", zone, name)),
				ConfigPlanChecks: emptyPlan(),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(recordAddress, tfjsonpath.New("zone"), knownvalue.StringExact(zone)),
					statecheck.ExpectKnownValue(recordAddress, tfjsonpath.New("name"), knownvalue.StringExact(name)),
				},
			},
		},
	})
}

func TestRecordImport_ANameStoredWithADotCanStillChange(t *testing.T) {
	b := newBackend(t)
	// The API keeps the dot of a full name that ends in one.
	made := b.makeRecord(t, models.RecordCreate{
		Type:  models.TypeA,
		Name:  fmt.Sprintf("%s.%s.", b.name("host"), b.zone.Name),
		Value: "192.0.2.1",
	})
	config := b.providerBlock() + b.record("test", "host", "A", "192.0.2.1")

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config:           config + importBlock(fmt.Sprintf("%s/%s", b.zone.Name, made.ID)),
				ConfigPlanChecks: emptyPlan(),
				Check:            resource.TestCheckResourceAttr(recordAddress, "name", fmt.Sprintf("%s.", b.name("host"))),
			},
			{
				Config: b.providerBlock() + b.record("test", "host", "A", "192.0.2.1", "ttl = 600"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(recordAddress, plancheck.ResourceActionUpdate)},
				},
			},
		},
	})
}

func TestRecordImport_ImportBlocksWithForEach(t *testing.T) {
	b := newBackend(t)
	first := b.makeRecord(t, models.RecordCreate{
		Type:  models.TypeA,
		Name:  b.name("www"),
		Value: "192.0.2.1",
	})
	second := b.makeRecord(t, models.RecordCreate{
		Type:  models.TypeA,
		Name:  b.name("www"),
		Value: "192.0.2.2",
	})
	config := b.providerBlock() +
		fmt.Sprintf(
			"import {\n  for_each = { first = %q, second = %q }\n  to = superspace_dns_record.test[each.key]\n  id = \"%s/${each.value}\"\n}\n",
			first.ID,
			second.ID,
			b.zone.Name,
		) +
		recordConfig(
			"test",
			`for_each = { first = "192.0.2.1", second = "192.0.2.2" }`,
			fmt.Sprintf("zone = %q", b.zone.Name),
			fmt.Sprintf("name = %q", b.name("www")),
			`type = "A"`,
			`value = each.value`,
		)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config:           config,
				ConfigPlanChecks: emptyPlan(),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(`superspace_dns_record.test["first"]`, tfjsonpath.New("id"), knownvalue.StringExact(first.ID)),
					statecheck.ExpectKnownValue(`superspace_dns_record.test["second"]`, tfjsonpath.New("id"), knownvalue.StringExact(second.ID)),
				},
			},
			// terraform-plugin-testing cannot read a state with for_each keys once the test ends, so the records go here.
			{
				Config: b.providerBlock(),
			},
		},
	})
}
