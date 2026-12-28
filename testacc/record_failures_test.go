package testacc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/alserda-nl/go-superspace/models"
)

// matching matches a request of this method whose path contains pathPart.
func matching(method, pathPart string) func(*http.Request) bool {
	return func(r *http.Request) bool {
		return r.Method == method && strings.Contains(r.URL.Path, pathPart)
	}
}

// isZoneRead matches a read of the backend's zone itself.
func (b *backend) isZoneRead(r *http.Request) bool {
	return r.Method == http.MethodGet && r.URL.Path == zonePath(b.zone.ID)
}

// leaveOut returns a rewrite of a zone's answer that takes these records out of it.
func leaveOut(t *testing.T, ids ...string) func([]byte) []byte {
	return func(body []byte) []byte {
		var answer map[string]map[string]any
		assert.NoError(t, json.Unmarshal(body, &answer))
		records, ok := answer["dns_zone"]["records"].([]any)
		assert.True(t, ok)
		answer["dns_zone"]["records"] = slices.DeleteFunc(records, func(record any) bool {
			fields, ok := record.(map[string]any)
			id, _ := fields["id"].(string)

			return ok && slices.Contains(ids, id)
		})

		rewritten, err := json.Marshal(answer)
		assert.NoError(t, err)

		return rewritten
	}
}

func TestRecord_ARecordDeletedOutsideTerraformIsOfferedAgain(t *testing.T) {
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
					require.NoError(t, b.client.Records.Delete(t.Context(), b.zone.ID, record.ID))
				},
				Config: config,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(recordAddress, plancheck.ResourceActionCreate)},
				},
			},
		},
	})
}

func TestRecord_ADeleteOfARecordThatIsGoneSucceeds(t *testing.T) {
	b := newFake(t)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config: b.providerBlock() + b.record("test", "www", "A", "192.0.2.1"),
			},
			{
				PreConfig: func() {
					b.answerOnceAfter(t, matching(http.MethodDelete, "/records/"), http.StatusInternalServerError)
				},
				Config: b.providerBlock(),
			},
		},
	})

	assert.Len(t, b.bodies(t, http.MethodDelete), 2)
	assert.Empty(t, b.records(t, "www", models.TypeA))
}

func TestRecord_RecordsMissingFromAZoneReadStayInState(t *testing.T) {
	b := newFake(t)
	config := b.providerBlock() +
		b.record("first", "first", "A", "192.0.2.1") +
		b.record("second", "second", "A", "192.0.2.2") +
		b.record("third", "third", "A", "192.0.2.3")
	var count int
	var missing []string

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config: config,
			},
			{
				PreConfig: func() {
					missing = []string{b.onlyRecord(t, "first", models.TypeA).ID, b.onlyRecord(t, "second", models.TypeA).ID}
					b.rewriteOnce(t, b.isZoneRead, leaveOut(t, missing...))
					count = len(b.fake.Requests())
				},
				Config: config,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectEmptyPlan(),
						duringPlan(func() {
							assert.ElementsMatch(
								t,
								[]string{
									"/api/dns_zones",
									zonePath(b.zone.ID),
									path.Join(zonePath(b.zone.ID), "records", missing[0]),
									path.Join(zonePath(b.zone.ID), "records", missing[1]),
								},
								b.pathsSince(t, count),
							)
						}),
					},
				},
			},
		},
	})
}

func TestRecord_AReadThatFailsKeepsTheRecordInState(t *testing.T) {
	b := newFake(t)
	config := b.providerBlock() + b.record("test", "www", "A", "192.0.2.1")

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config: config,
			},
			{
				PreConfig: func() {
					b.rewriteOnce(t, b.isZoneRead, leaveOut(t, b.onlyRecord(t, "www", models.TypeA).ID))
					b.answerOnce(t, matching(http.MethodGet, "/records/"), http.StatusForbidden)
				},
				Config:      config,
				ExpectError: shown("403 Forbidden"),
			},
			{
				Config: config,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
		},
	})
}

func TestRecord_WarnsWhenTheStoredRecordDiffers(t *testing.T) {
	cases := []struct {
		name string
		// before is the value of the record that is there before the step under test, empty for a create.
		before  string
		matches func(*http.Request) bool
	}{
		{
			name:    "in the answer of a create",
			matches: matching(http.MethodPost, "/records"),
		},
		{
			name:    "in the read after a change",
			before:  "192.0.2.1",
			matches: matching(http.MethodGet, "/records/"),
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			b := newFake(t)
			providers, warnings := recordWarnings(t, `The stored A record "www" (ID `)
			var steps []resource.TestStep
			if testCase.before != "" {
				steps = append(steps, resource.TestStep{
					Config: b.providerBlock() + b.record("test", "www", "A", testCase.before),
				})
			}
			steps = append(steps, resource.TestStep{
				PreConfig: func() {
					b.rewriteOnce(t, testCase.matches, func(body []byte) []byte {
						return bytes.ReplaceAll(body, []byte("192.0.2.2"), []byte("198.51.100.1"))
					})
				},
				Config: b.providerBlock() + b.record("test", "www", "A", "192.0.2.2"),
				Check:  resource.TestCheckResourceAttr(recordAddress, "value", "192.0.2.2"),
			})

			resource.Test(t, resource.TestCase{
				ProtoV6ProviderFactories: providers,
				Steps:                    steps,
			})

			assert.True(t, warnings.has(`The stored A record "www" (ID `))
		})
	}
}

func TestRecord_AZoneThatCannotBeReadKeepsItsRecordsInState(t *testing.T) {
	cases := []struct {
		name string
		// breaks has the proxy make the next read of the zone fail.
		breaks func(t *testing.T, b *backend)
		// expected is what the error says.
		expected string
	}{
		{
			name: "the zone's read answered 404",
			breaks: func(t *testing.T, b *backend) {
				b.answerOnce(t, b.isZoneRead, http.StatusNotFound)
			},
			expected: "404 Not Found",
		},
		{
			name: "the zone left out of the zone list",
			breaks: func(t *testing.T, b *backend) {
				b.rewriteOnce(t, matching(http.MethodGet, "/dns_zones"), func([]byte) []byte {
					return []byte(`{"dns_zones":[]}`)
				})
			},
			expected: "When the zone is gone for good, `terraform state rm` takes its records out of the state.",
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			b := newFake(t)
			config := b.providerBlock() + b.record("test", "www", "A", "192.0.2.1")

			resource.Test(t, resource.TestCase{
				ProtoV6ProviderFactories: factories(t),
				Steps: []resource.TestStep{
					{
						Config: config,
					},
					{
						PreConfig: func() {
							testCase.breaks(t, b)
						},
						Config: config,
						ExpectError: regexp.MustCompile(fmt.Sprintf(
							"(?s)%s.*%s",
							shown("Error: Cannot read"),
							shown(testCase.expected),
						)),
					},
					{
						Config: config,
						ConfigPlanChecks: resource.ConfigPlanChecks{
							PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
						},
					},
				},
			})
		})
	}
}

func TestRecord_AChangeThatCannotBeReadBackSaysItWasStored(t *testing.T) {
	b := newFake(t)
	changed := b.providerBlock() + b.record("test", "www", "A", "192.0.2.1", "ttl = 600")

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config: b.providerBlock() + b.record("test", "www", "A", "192.0.2.1"),
			},
			{
				PreConfig: func() {
					b.answerOnce(t, matching(http.MethodGet, "/records/"), http.StatusForbidden)
				},
				Config: changed,
				ExpectError: regexp.MustCompile(fmt.Sprintf(
					"(?s)%s.*%s.*%s",
					shown(`Changed A record "www" (ID`),
					shown("but could not read it back"),
					shown("Superspace accepted the change. The state keeps the old values; the next plan reads the record again, "+
						"and is empty when the change is stored as configured."),
				)),
			},
			{
				Config: changed,
				Check: b.stores(t, "www", models.Record{
					Type:  models.TypeA,
					Value: "192.0.2.1",
					TTL:   600,
				}),
			},
		},
	})
}
