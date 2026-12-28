package testacc

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/alserda-nl/go-superspace/models"
)

// existsWarning is the summary of the plan's warning about a create that finds its record.
const existsWarning = "The record to create is already in the zone"

func TestRecord_ARenameWithoutAMovedBlockWarnsWhilePlanning(t *testing.T) {
	b := newFake(t)
	providers, warnings := recordWarnings(t)
	var id string

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: providers,
		Steps: []resource.TestStep{
			{
				Config: b.providerBlock() + b.record("old", "www", "A", "192.0.2.1"),
			},
			{
				PreConfig: func() {
					id = b.onlyRecord(t, "www", models.TypeA).ID
					// The delete is held back so that the create looks first.
					b.delayOnce(t, matching(http.MethodDelete, "/records/"), time.Second)
				},
				Config: b.providerBlock() + b.record("new", "www", "A", "192.0.2.1"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{duringPlan(func() {
						planned := warnings.planned()
						require.Len(t, planned, 1)
						assert.Equal(t, existsWarning, planned[0].Summary)
						assert.True(t, strings.HasPrefix(
							planned[0].Detail,
							"The apply fails when the record below is still in the zone when Terraform creates this one. "+
								"It passes when the apply removes or changes that record first, "+
								"as when it replaces this same resource without `create_before_destroy`.\n\n",
						), planned[0].Detail)
						assert.Contains(t, planned[0].Detail, fmt.Sprintf("import it with the ID %s/%s.", b.zone.Name, id))
						assert.Nil(t, planned[0].Attribute)
					})},
				},
				ExpectError: shown("The record exists already"),
			},
		},
	})
}

func TestRecord_ARenameWithAMovedBlockPlansNoWarning(t *testing.T) {
	b := newFake(t)
	providers, warnings := recordWarnings(t)
	moved := "moved {\n  from = superspace_dns_record.old\n  to = superspace_dns_record.new\n}\n"

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: providers,
		Steps: []resource.TestStep{
			{
				Config: b.providerBlock() + b.record("old", "www", "A", "192.0.2.1"),
			},
			{
				Config: b.providerBlock() + b.record("new", "www", "A", "192.0.2.1") + moved,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
		},
	})

	assert.Empty(t, warnings.planned())
}

func TestRecord_ARecordMadeOutsideTerraformWarnsWhilePlanning(t *testing.T) {
	b := newFake(t)
	b.makeRecord(t, models.RecordCreate{
		Type:  models.TypeA,
		Name:  "www",
		Value: "192.0.2.1",
	})
	providers, warnings := recordWarnings(t)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: providers,
		Steps: []resource.TestStep{
			{
				Config: b.providerBlock() + b.record("test", "www", "A", "192.0.2.1"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{duringPlan(func() {
						planned := warnings.planned()
						require.Len(t, planned, 1)
						assert.Equal(t, existsWarning, planned[0].Summary)
					})},
				},
				ExpectError: shown("The record exists already"),
			},
		},
	})
}

func TestRecord_AValueKnownOnlyAtApplyPlansNoWarning(t *testing.T) {
	b := newFake(t)
	providers, warnings := recordWarnings(t)
	config := b.providerBlock() +
		"resource \"terraform_data\" \"host\" {\n  input = \"192.0.2.1\"\n}\n" +
		recordConfig(
			"test",
			fmt.Sprintf("zone = %q", b.zone.Name),
			`name = "www"`,
			`type = "A"`,
			`value = terraform_data.host.output`,
		)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: providers,
		Steps: []resource.TestStep{
			{
				Config: config,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{duringPlan(func() {
						assert.Empty(t, warnings.planned())
						assert.Empty(t, b.fake.Requests())
					})},
				},
			},
		},
	})
}

func TestRecord_AZoneReadThatFailsWhilePlanningIsNoError(t *testing.T) {
	b := newFake(t)
	b.makeRecord(t, models.RecordCreate{
		Type:  models.TypeA,
		Name:  "www",
		Value: "192.0.2.1",
	})
	providers, warnings := recordWarnings(t)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: providers,
		Steps: []resource.TestStep{
			{
				PreConfig: func() {
					// The client tries a 500 three more times.
					for range 4 {
						b.answerOnce(t, b.isZoneRead, http.StatusInternalServerError)
					}
				},
				Config: b.providerBlock() + b.record("test", "www", "A", "192.0.2.1"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{duringPlan(func() {
						assert.Empty(t, warnings.planned())
					})},
				},
				// The apply reads the zone again and finds the record.
				ExpectError: shown("The record exists already"),
			},
		},
	})
}

func TestRecord_APlanLooksNoFurtherAfterAFailedLook(t *testing.T) {
	b := newFake(t)
	providers, _ := recordWarnings(t)
	isZoneList := func(r *http.Request) bool {
		return r.Method == http.MethodGet && r.URL.Path == "/api/dns_zones"
	}
	var listRequests atomic.Int32
	fail := func(w http.ResponseWriter, _ *http.Request) {
		listRequests.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}
	// The records depend on one another, so that Terraform plans them one by one.
	config := b.providerBlock() +
		b.record("a", "a", "A", "192.0.2.1") +
		b.record("b", "b", "A", "192.0.2.2", "depends_on = [superspace_dns_record.a]") +
		b.record("c", "c", "A", "192.0.2.3", "depends_on = [superspace_dns_record.b]")

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: providers,
		Steps: []resource.TestStep{
			{
				PreConfig: func() {
					// Enough for every record to look, with the client's three further tries.
					for range 3 * 4 {
						b.proxy.once(isZoneList, fail)
					}
				},
				Config: config,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{duringPlan(func() {
						assert.EqualValues(t, 4, listRequests.Load(), "list requests of the plan")
					})},
				},
				// The create looks for itself, and meets the failures that are left.
				ExpectError: shown(`Cannot create record "a" in zone "example.com"`),
			},
		},
	})
}

func TestRecord_AReplacementOfTheSameResourceWarnsAndPasses(t *testing.T) {
	b := newFake(t)
	// config replaces the record whenever trigger changes.
	config := func(trigger string) string {
		return b.providerBlock() +
			fmt.Sprintf("resource \"terraform_data\" \"trigger\" {\n  input = %q\n}\n", trigger) +
			b.record("test", "www", "A", "192.0.2.1", "lifecycle {\n    replace_triggered_by = [terraform_data.trigger]\n  }")
	}
	providers, warnings := recordWarnings(t)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: providers,
		Steps: []resource.TestStep{
			{
				Config: config("first"),
			},
			{
				Config: config("second"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(recordAddress, plancheck.ResourceActionDestroyBeforeCreate),
					},
				},
			},
		},
	})

	planned := warnings.planned()
	require.NotEmpty(t, planned)
	assert.Equal(t, existsWarning, planned[0].Summary)
}

func TestRecord_AChangeOfTTLPlansNoWarning(t *testing.T) {
	b := newFake(t)
	providers, warnings := recordWarnings(t)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: providers,
		Steps: []resource.TestStep{
			{
				Config: b.providerBlock() + b.record("test", "www", "A", "192.0.2.1"),
			},
			{
				Config: b.providerBlock() + b.record("test", "www", "A", "192.0.2.1", "ttl = 600"),
			},
		},
	})

	assert.Empty(t, warnings.planned())
}
