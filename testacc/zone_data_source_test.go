package testacc

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestZoneDataSource_ReadsAZone(t *testing.T) {
	b := newBackend(t)
	expected, err := b.client.Zones.Get(t.Context(), b.zone.ID)
	require.NoError(t, err)
	require.NotEmpty(t, expected.Nameservers)

	const address = "data.superspace_dns_zone.test"
	checks := make([]resource.TestCheckFunc, 0, 4+len(expected.Nameservers))
	checks = append(
		checks,
		resource.TestCheckResourceAttr(address, "id", expected.ID),
		resource.TestCheckResourceAttr(address, "name", b.zone.Name),
		resource.TestCheckResourceAttr(address, "dnssec", strconv.FormatBool(expected.DNSSEC)),
		resource.TestCheckResourceAttr(address, "nameservers.#", strconv.Itoa(len(expected.Nameservers))),
	)
	for i, nameserver := range expected.Nameservers {
		checks = append(checks, resource.TestCheckResourceAttr(address, fmt.Sprintf("nameservers.%d", i), nameserver))
	}

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config: b.providerBlock() + zoneConfig("test", b.zone.Name),
				Check:  resource.ComposeAggregateTestCheckFunc(checks...),
			},
		},
	})
}

func TestZoneDataSource_FindsAZoneInAnotherSpelling(t *testing.T) {
	b := newBackend(t)
	spelled := strings.ToUpper(b.zone.Name) + "."

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config: b.providerBlock() + zoneConfig("test", spelled),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("data.superspace_dns_zone.test", "id", b.zone.ID),
					resource.TestCheckResourceAttr("data.superspace_dns_zone.test", "name", spelled),
				),
			},
		},
	})
}

func TestZoneDataSource_AZoneThatIsNotThereFails(t *testing.T) {
	b := newBackend(t)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config:      b.providerBlock() + zoneConfig("test", "missing.example.org"),
				ExpectError: regexp.MustCompile(`(?s)no\s+zone\s+with\s+that\s+name.*missing\.example\.org`),
			},
		},
	})
}

func TestZoneDataSource_TwoZonesOfOneNameFail(t *testing.T) {
	b := newFake(t)
	second := b.fake.SeedZone(b.zone.Name)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config:      b.providerBlock() + zoneConfig("test", b.zone.Name),
				ExpectError: regexp.MustCompile(fmt.Sprintf(`(?s)%s\s+and\s+%s`, b.zone.ID, second.ID)),
			},
		},
	})
}

func TestZones_APlanReadsTheListAndEachZoneOnce(t *testing.T) {
	b := newFake(t)
	second := b.fake.SeedZone("example.org")
	var count int

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				PreConfig: func() {
					count = len(b.fake.Requests())
				},
				Config: b.providerBlock() +
					zoneConfig("first", b.zone.Name) +
					zoneConfig("again", strings.ToUpper(b.zone.Name)) +
					zoneConfig("second", second.Name),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						duringPlan(func() {
							assert.ElementsMatch(
								t,
								[]string{
									"/api/dns_zones",
									zonePath(b.zone.ID),
									zonePath(second.ID),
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

// zoneConfig returns a superspace_dns_zone data source called label that reads the zone name.
func zoneConfig(label, name string) string {
	return fmt.Sprintf("data \"superspace_dns_zone\" %q {\n  name = %q\n}\n", label, name)
}
