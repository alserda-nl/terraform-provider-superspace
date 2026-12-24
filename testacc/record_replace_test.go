package testacc

import (
	"net/http"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/stretchr/testify/assert"

	"github.com/alserda-nl/go-superspace/models"
)

// createFirst is the lifecycle block that has a replacement create before it deletes.
const createFirst = "lifecycle {\n    create_before_destroy = true\n  }"

func TestRecord_ARenameWithCreateBeforeDestroy(t *testing.T) {
	b := newBackend(t)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config: b.providerBlock() + b.record("test", "old", "A", "192.0.2.1", createFirst),
			},
			{
				Config: b.providerBlock() + b.record("test", "new", "A", "192.0.2.1", createFirst),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(recordAddress, plancheck.ResourceActionCreateBeforeDestroy),
					},
				},
				Check: func(*terraform.State) error {
					assert.Empty(t, b.records(t, "old", models.TypeA))
					assert.Len(t, b.records(t, "new", models.TypeA), 1)

					return nil
				},
			},
		},
	})
}

func TestRecord_ATaintedRecordIsMadeAgain(t *testing.T) {
	b := newBackend(t)
	config := b.providerBlock() + b.record("test", "www", "A", "192.0.2.1")
	var first string

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config: config,
			},
			{
				PreConfig: func() {
					first = b.onlyRecord(t, "www", models.TypeA).ID
				},
				Taint:  []string{recordAddress},
				Config: config,
				Check: func(*terraform.State) error {
					assert.NotEqual(t, first, b.onlyRecord(t, "www", models.TypeA).ID)
					return nil
				},
			},
		},
	})
}

func TestRecord_ATaintedRecordWithCreateBeforeDestroy(t *testing.T) {
	b := newBackend(t)
	config := b.providerBlock() + b.record("test", "www", "A", "192.0.2.1", createFirst)
	var first string

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config: config,
			},
			{
				PreConfig: func() {
					first = b.onlyRecord(t, "www", models.TypeA).ID
				},
				Taint:       []string{recordAddress},
				Config:      config,
				ExpectError: shown("The record exists already"),
			},
			{
				PreConfig: func() {
					assert.Equal(t, first, b.onlyRecord(t, "www", models.TypeA).ID, "after the failed replacement")
				},
				Config: b.providerBlock(),
			},
		},
	})
}

func TestRecord_AValueAnotherResourceChangesAwayStandsInTheWayOnce(t *testing.T) {
	b := newFake(t)
	// config has the resource first hold value, with more blocks after it.
	config := func(value, more string) string {
		return b.providerBlock() + b.record("first", "www", "A", value) + more
	}
	second := b.record("second", "www", "A", "192.0.2.1")

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config: config("192.0.2.1", ""),
			},
			{
				PreConfig: func() {
					// The change is held back so that the create looks while the old value is still there.
					b.delayOnce(t, matching(http.MethodPatch, "/records/"), time.Second)
				},
				Config:      config("192.0.2.2", second),
				ExpectError: shown("import nothing: that record may be gone after this apply"),
			},
			{
				Config: config("192.0.2.2", second),
				Check: func(*terraform.State) error {
					records := b.records(t, "www", models.TypeA)
					values := make([]string, 0, len(records))
					for _, record := range records {
						values = append(values, record.Value)
					}
					assert.ElementsMatch(t, []string{"192.0.2.1", "192.0.2.2"}, values, "after the second apply")

					return nil
				},
			},
		},
	})
}

func TestRecord_ARenamedResourceWithoutAMovedBlockLosesItsRecordUntilTheNextApply(t *testing.T) {
	b := newFake(t)
	renamed := b.providerBlock() + b.record("new", "www", "A", "192.0.2.1")

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config: b.providerBlock() + b.record("old", "www", "A", "192.0.2.1"),
			},
			{
				PreConfig: func() {
					// The delete is held back so that the create looks first.
					b.delayOnce(t, matching(http.MethodDelete, "/records/"), time.Second)
				},
				Config:      renamed,
				ExpectError: shown("The record exists already"),
			},
			{
				PreConfig: func() {
					assert.Empty(t, b.records(t, "www", models.TypeA), "after the failed rename")
				},
				Config: renamed,
				Check: b.stores(t, "www", models.Record{
					Type:  models.TypeA,
					Value: "192.0.2.1",
					TTL:   14400,
				}),
			},
		},
	})
}
