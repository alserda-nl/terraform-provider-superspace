package testacc

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/alserda-nl/go-superspace/models"
)

func TestRecord_ACreateOfARecordThatExistsFailsWithItsImportID(t *testing.T) {
	cases := []struct {
		name  string
		value string
		// spelled is the name the configuration asks for.
		spelled string
		// found is the error's first paragraph, given the zone and the name and the ID of the record in the way.
		found string
	}{
		{
			name:    "the same record",
			spelled: "www",
			value:   "target.example.org",
			found:   "Zone %q already holds the CNAME record %q with this value, as record %s.",
		},
		{
			name:    "the same record in another spelling",
			spelled: "WWW",
			value:   "Target.Example.org.",
			found:   "Zone %q already holds the CNAME record %q with this value, as record %s.",
		},
		{
			name:    "a second CNAME on the name",
			spelled: "www",
			value:   "other.example.org",
			found: `Zone %q already holds a CNAME record on %q with the value "target.example.org", as record %s, ` +
				"and a name takes one CNAME.",
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			b := newBackend(t)
			made := b.makeRecord(t, models.RecordCreate{
				Type:  models.TypeCNAME,
				Name:  b.name("www"),
				Value: "target.example.org",
			})

			expected := fmt.Sprintf(
				"%s When no resource manages that record, import it with the ID %s/%s. "+
					"When another resource of this configuration manages it and this apply changes or deletes it there, "+
					"as after renaming a resource without a `moved` block or after putting a list in another order, "+
					"import nothing: that record may be gone after this apply, and the next apply creates this one. "+
					"For a rename, a `moved` block before the apply avoids both. "+
					"When two resources of this configuration describe the same record, remove one of them.",
				fmt.Sprintf(testCase.found, b.zone.Name, made.Name, made.ID),
				b.zone.Name,
				made.ID,
			)

			resource.Test(t, resource.TestCase{
				ProtoV6ProviderFactories: factories(t),
				Steps: []resource.TestStep{
					{
						Config:      b.providerBlock() + b.record("test", testCase.spelled, "CNAME", testCase.value),
						ExpectError: shown(expected),
					},
				},
			})
		})
	}
}

func TestRecord_TwoResourcesOfOneRecordDoNotBothPass(t *testing.T) {
	b := newBackend(t)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config: b.providerBlock() +
					b.record("first", "www", "A", "192.0.2.1") +
					b.record("second", "www", "A", "192.0.2.1"),
				ExpectError: shown("The record exists already"),
			},
			{
				PreConfig: func() {
					assert.Len(t, b.records(t, "www", models.TypeA), 1)
				},
				Config: b.providerBlock(),
			},
		},
	})
}

func TestRecord_ACreateThatFailedAfterTheAPIStoredItIsNotMadeTwice(t *testing.T) {
	b := newFake(t)
	b.answerOnceAfter(t, matching(http.MethodPost, "/records"), http.StatusInternalServerError)
	stored := fmt.Sprintf(
		"%s.*%s",
		shown("the API may have stored the record"),
		shown("The next apply looks in the zone first, and gives the import ID when the record is there."),
	)
	exists := fmt.Sprintf("%s.*%s/0c000000-", shown("The record exists already"), regexp.QuoteMeta(b.zone.Name))

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config: b.providerBlock() +
					b.record("first", "www", "A", "192.0.2.1") +
					b.record("second", "www", "A", "192.0.2.1"),
				// The two errors come in either order.
				ExpectError: regexp.MustCompile(fmt.Sprintf("(?s)(%[1]s.*%[2]s|%[2]s.*%[1]s)", stored, exists)),
			},
			{
				PreConfig: func() {
					assert.Len(t, b.records(t, "www", models.TypeA), 1)
				},
				Config: b.providerBlock(),
			},
		},
	})
}

func TestRecord_ACNAMEBesideAnotherRecordShowsTheAPIsText(t *testing.T) {
	b := newBackend(t)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config: b.providerBlock() + b.record("test", "www", "A", "192.0.2.1"),
			},
			{
				Config: b.providerBlock() +
					b.record("test", "www", "A", "192.0.2.1") +
					b.record("alias", "www", "CNAME", "target.example.org"),
				// Nothing follows the API's text: a refused create stored nothing.
				ExpectError: regexp.MustCompile(fmt.Sprintf(`%s\s*$`, shown("The record with the same name already exists."))),
			},
		},
	})
}

func TestRecord_RecordsOutsideTheConfigurationStayAsTheyAre(t *testing.T) {
	b := newFake(t)
	// A site and a type only the platform makes, as Superspace's API documentation describes them.
	seeded := []models.Record{
		b.fake.SeedRecord(b.zone.ID, models.Record{
			Type:  models.TypeA,
			Name:  "site",
			Value: "192.0.2.10",
			Site:  json.RawMessage(`{"id":"0d000000-0000-4000-8000-000000000001"}`),
		}),
		b.fake.SeedRecord(b.zone.ID, models.Record{
			Type:  models.TypePullZone,
			Name:  "cdn",
			Value: "cdn.example.net",
		}),
		b.fake.SeedRecord(b.zone.ID, models.Record{
			Type:  models.TypeA,
			Name:  "redirect",
			Value: "192.0.2.11",
		}),
		b.fake.SeedRecord(b.zone.ID, models.Record{
			Type:  models.TypeA,
			Name:  "www",
			Value: "192.0.2.12",
		}),
	}
	b.fake.LockForRedirect(b.zone.ID, seeded[2].ID)
	before, err := b.client.Zones.Get(t.Context(), b.zone.ID)
	require.NoError(t, err)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config: b.providerBlock() + b.record("test", "www", "A", "192.0.2.1"),
			},
			{
				Config: b.providerBlock() + b.record("test", "www", "A", "192.0.2.2"),
			},
			{
				Config: b.providerBlock(),
			},
		},
	})

	after, err := b.client.Zones.Get(t.Context(), b.zone.ID)
	require.NoError(t, err)
	assert.Equal(t, before.Records, after.Records)
	for _, request := range b.requestsSince(t, 0) {
		if request.Method != http.MethodPatch && request.Method != http.MethodDelete {
			continue
		}
		for _, record := range seeded {
			assert.NotContains(t, request.Path, record.ID, request.Method)
		}
	}
}

func TestRecord_ARedirectsRecordSaysWhereToChangeIt(t *testing.T) {
	b := newFake(t)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config: b.providerBlock() + b.record("test", "www", "A", "192.0.2.1"),
			},
			{
				PreConfig: func() {
					b.fake.LockForRedirect(b.zone.ID, b.onlyRecord(t, "www", models.TypeA).ID)
				},
				Config:      b.providerBlock() + b.record("test", "www", "A", "192.0.2.2"),
				ExpectError: shown("The record belongs to a redirect in Superspace and is changed there."),
			},
			{
				Config:      b.providerBlock(),
				ExpectError: shown("The record belongs to a redirect in Superspace and is changed there."),
			},
			{
				// The fake refuses the delete too, so the record leaves the state without one.
				Config: b.providerBlock() + "removed {\n  from = superspace_dns_record.test\n  lifecycle {\n    destroy = false\n  }\n}\n",
			},
		},
	})
}
