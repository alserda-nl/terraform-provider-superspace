package testacc

import (
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
)

func TestRecord_ASpellingIsNotAChange(t *testing.T) {
	b := newFake(t)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config: b.providerBlock() + recordConfig(
					"test",
					`zone = "Example.COM."`,
					`name = "WWW"`,
					`type = "CNAME"`,
					`value = "target.example.org."`,
				),
			},
			{
				Config: b.providerBlock() + recordConfig(
					"test",
					`zone = "example.com"`,
					`name = "www.example.com"`,
					`type = "CNAME"`,
					`value = "Target.Example.org"`,
				),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
		},
	})
}
