package testacc

import (
	"fmt"
	"net/http"
	"os"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/alserda-nl/go-superspace/fakesuperspace"
)

func TestIsolateEnvironment(t *testing.T) {
	cases := []struct {
		name     string
		realAPI  string
		keyStays bool
	}{
		{
			name:     "without the switch",
			realAPI:  "",
			keyStays: false,
		},
		{
			name:     "with the switch",
			realAPI:  "1",
			keyStays: true,
		},
		{
			name:     "with another value",
			realAPI:  "true",
			keyStays: false,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Setenv(envRealAPI, testCase.realAPI)
			t.Setenv(envAPIKey, "made-up-key")
			t.Setenv(envEndpoint, "http://192.0.2.1/api")

			isolateEnvironment()

			actual := os.Getenv(envEndpoint)
			assert.Equal(t, deadEndpoint, actual, "isolateEnvironment() with %s=%q sets %s", envRealAPI, testCase.realAPI, envEndpoint)
			_, keyStays := os.LookupEnv(envAPIKey)
			assert.Equal(t, testCase.keyStays, keyStays, "isolateEnvironment() with %s=%q keeps %s", envRealAPI, testCase.realAPI, envAPIKey)
		})
	}
}

func TestProvider_TakesTheKeyAndTheEndpointFromTheEnvironment(t *testing.T) {
	b := newFake(t)
	t.Setenv(envAPIKey, fakesuperspace.APIKey)
	t.Setenv(envEndpoint, b.proxy.api)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config: "provider \"superspace\" {}\n" + zoneConfig("test", b.zone.Name),
				Check:  resource.TestCheckResourceAttr("data.superspace_dns_zone.test", "id", b.zone.ID),
			},
		},
	})
}

func TestProvider_RefusesNoKey(t *testing.T) {
	b := newFake(t)
	t.Setenv(envAPIKey, "")
	// An address of the test's own, so that not even a key from somewhere would reach Superspace.
	t.Setenv(envEndpoint, b.proxy.api)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config:      "provider \"superspace\" {}\n" + zoneConfig("test", b.zone.Name),
				ExpectError: shown("SUPERSPACE_API_KEY"),
			},
		},
	})
}

func TestProvider_ShowsSuperspacesRefusalOfAKey(t *testing.T) {
	b := newFake(t)
	_, refusal := newClient(t, "wrong-api-key", b.fake.URL).Zones.List(t.Context())
	require.Error(t, refusal)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config: fmt.Sprintf(
					"provider \"superspace\" {\n  endpoint = %q\n  api_key = \"wrong-api-key\"\n}\n%s",
					b.proxy.api,
					zoneConfig("test", b.zone.Name),
				),
				ExpectError: shown(refusal.Error()),
			},
		},
	})
}

func TestProvider_A429DuringAPlanIsWaitedOut(t *testing.T) {
	b := newFake(t)
	readPath := zonePath(b.zone.ID)
	var count int

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				PreConfig: func() {
					count = len(b.fake.Requests())
					b.answerOnce(t, func(r *http.Request) bool { return r.URL.Path == readPath }, http.StatusTooManyRequests)
				},
				Config: b.providerBlock() + zoneConfig("test", b.zone.Name),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						duringPlan(func() {
							reads := 0
							for _, requested := range b.pathsSince(t, count) {
								if requested == readPath {
									reads++
								}
							}
							assert.Equal(t, 1, reads, "reads of the zone that reached the fake")
						}),
					},
				},
				Check: resource.TestCheckResourceAttr("data.superspace_dns_zone.test", "id", b.zone.ID),
			},
		},
	})
}
