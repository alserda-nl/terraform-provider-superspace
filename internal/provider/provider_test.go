package provider

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"net/url"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-log/tflogtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/alserda-nl/go-superspace/client"
	"github.com/alserda-nl/go-superspace/fakesuperspace"
)

func TestProvider_SchemaIsValid(t *testing.T) {
	_, err := providerserver.NewProtocol6WithError(New("test")())()

	require.NoError(t, err)
}

func TestProvider_ConfigureTakesTheKeyAndTheEndpointFromTheBlock(t *testing.T) {
	clearEnvironment(t)
	fake := fakesuperspace.New(t)
	fake.SeedZone("example.com")

	resp := configure(t.Context(), t, map[string]tftypes.Value{
		"api_key":  text(fakesuperspace.APIKey),
		"endpoint": text(apiOf(t, fake)),
	})

	assertListsTheZone(t, resp)
}

func TestProvider_ConfigureTakesTheKeyAndTheEndpointFromTheEnvironment(t *testing.T) {
	cases := []struct {
		name  string
		block map[string]tftypes.Value
	}{
		{
			name:  "an empty block",
			block: nil,
		},
		{
			name: "a block of empty texts",
			block: map[string]tftypes.Value{
				"api_key":  text(""),
				"endpoint": text(""),
			},
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			fake := fakesuperspace.New(t)
			fake.SeedZone("example.com")
			t.Setenv(envAPIKey, fakesuperspace.APIKey)
			t.Setenv(envEndpoint, apiOf(t, fake))

			resp := configure(t.Context(), t, testCase.block)

			assertListsTheZone(t, resp)
		})
	}
}

func TestProvider_TheBlocksKeyWinsOverTheEnvironments(t *testing.T) {
	clearEnvironment(t)
	fake := fakesuperspace.New(t)
	fake.SeedZone("example.com")
	t.Setenv(envAPIKey, "wrong-api-key")

	resp := configure(t.Context(), t, map[string]tftypes.Value{
		"api_key":  text(fakesuperspace.APIKey),
		"endpoint": text(apiOf(t, fake)),
	})

	assertListsTheZone(t, resp)
}

func TestProvider_ConfigureRefusesNoKey(t *testing.T) {
	cases := []struct {
		name  string
		block map[string]tftypes.Value
	}{
		{
			name:  "no key in the block",
			block: nil,
		},
		{
			name:  "an empty text in the block",
			block: map[string]tftypes.Value{"api_key": text("")},
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			clearEnvironment(t)

			resp := configure(t.Context(), t, testCase.block)

			actual := onlyError(t, resp, path.Root("api_key"))
			assert.Contains(t, actual.Detail(), "`api_key`")
			assert.Contains(t, actual.Detail(), envAPIKey)
		})
	}
}

func TestProvider_ConfigureRefusesAValueTerraformDoesNotKnowYet(t *testing.T) {
	cases := []struct {
		name      string
		attribute string
	}{
		{
			name:      "the key",
			attribute: "api_key",
		},
		{
			name:      "the endpoint",
			attribute: "endpoint",
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			clearEnvironment(t)
			t.Setenv(envAPIKey, fakesuperspace.APIKey)

			resp := configure(t.Context(), t, map[string]tftypes.Value{
				testCase.attribute: tftypes.NewValue(tftypes.String, tftypes.UnknownValue),
			})

			onlyError(t, resp, path.Root(testCase.attribute))
		})
	}
}

func TestProvider_ConfigureShowsWhyTheClientRefusesAKey(t *testing.T) {
	clearEnvironment(t)
	key := "made-up-key\n"
	_, expected := client.New(key)
	require.Error(t, expected)

	resp := configure(t.Context(), t, map[string]tftypes.Value{"api_key": text(key)})

	actual := onlyError(t, resp, path.Root("api_key"))
	assert.Contains(t, actual.Detail(), expected.Error())
	assert.NotContains(t, actual.Detail(), "made-up-key")
	assert.NotContains(t, actual.Detail(), "environment variable")
}

func TestProvider_ConfigureShowsWhyTheClientRefusesAnEndpoint(t *testing.T) {
	clearEnvironment(t)

	resp := configure(t.Context(), t, map[string]tftypes.Value{
		"api_key":  text("made-up-key"),
		"endpoint": text("http://example.com/api"),
	})

	actual := onlyError(t, resp, path.Root("endpoint"))
	assert.Contains(t, actual.Detail(), "would send the key unencrypted")
	assert.NotContains(t, actual.Detail(), "made-up-key")
}

func TestProvider_ConfigureSaysWhichVariableARefusedValueCameFrom(t *testing.T) {
	cases := []struct {
		name      string
		variable  string
		value     string
		attribute string
	}{
		{
			name:      "a key with a line break",
			variable:  envAPIKey,
			value:     "made-up-key\n",
			attribute: "api_key",
		},
		{
			name:      "an endpoint without encryption",
			variable:  envEndpoint,
			value:     "http://example.com/api",
			attribute: "endpoint",
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			clearEnvironment(t)
			t.Setenv(envAPIKey, "made-up-key")
			t.Setenv(testCase.variable, testCase.value)

			resp := configure(t.Context(), t, nil)

			actual := onlyError(t, resp, path.Root(testCase.attribute))
			assert.Contains(t, actual.Detail(), fmt.Sprintf("read from the environment variable %s", testCase.variable))
		})
	}
}

func TestProvider_SendsTheClientsLogToTerraformsLog(t *testing.T) {
	clearEnvironment(t)
	fake := fakesuperspace.New(t)
	resp := configure(t.Context(), t, map[string]tftypes.Value{
		"api_key":  text(fakesuperspace.APIKey),
		"endpoint": text(apiOf(t, fake)),
	})
	require.Empty(t, resp.Diagnostics)
	data, ok := resp.ResourceData.(*providerData)
	require.True(t, ok)
	var output bytes.Buffer

	_, err := data.client.Zones.List(tflogtest.RootLogger(t.Context(), &output))
	require.NoError(t, err)

	lines, err := tflogtest.MultilineJSONDecode(&output)
	require.NoError(t, err)
	require.Len(t, lines, 1)

	assert.Equal(t, "debug", lines[0]["@level"])
	assert.Equal(t, "superspace request", lines[0]["@message"])
	assert.Equal(t, "GET", lines[0]["method"])
	assert.InDelta(t, 200, lines[0]["status"], 0)
	assert.NotContains(t, output.String(), fakesuperspace.APIKey)
}

// apiOf returns the address of the fake's API.
func apiOf(t *testing.T, fake *fakesuperspace.Server) string {
	t.Helper()

	endpoint, err := url.JoinPath(fake.URL, "api")
	require.NoError(t, err)

	return endpoint
}

// clearEnvironment empties the provider's variables for the test, whatever the shell has set.
func clearEnvironment(t *testing.T) {
	t.Helper()

	t.Setenv(envAPIKey, "")
	t.Setenv(envEndpoint, "")
}

// configure runs the provider's Configure with arguments as the provider block's.
func configure(ctx context.Context, t *testing.T, arguments map[string]tftypes.Value) *provider.ConfigureResponse {
	t.Helper()

	p := New("test")()
	schemaResp := &provider.SchemaResponse{}
	p.Schema(ctx, provider.SchemaRequest{}, schemaResp)
	objectType, ok := schemaResp.Schema.Type().TerraformType(ctx).(tftypes.Object)
	require.True(t, ok)

	block := tfsdk.Config{
		Schema: schemaResp.Schema,
		Raw:    nullsBut(objectType, arguments),
	}
	resp := &provider.ConfigureResponse{}
	p.Configure(ctx, provider.ConfigureRequest{Config: block}, resp)

	return resp
}

// nullsBut returns an object of objectType with values as its attributes and the rest null.
func nullsBut(objectType tftypes.Object, values map[string]tftypes.Value) tftypes.Value {
	attributes := map[string]tftypes.Value{}
	for name, attributeType := range objectType.AttributeTypes {
		attributes[name] = tftypes.NewValue(attributeType, nil)
	}
	maps.Copy(attributes, values)

	return tftypes.NewValue(objectType, attributes)
}

func text(value string) tftypes.Value {
	return tftypes.NewValue(tftypes.String, value)
}

// assertListsTheZone checks that resp hands out one client, which lists the seeded example.com.
func assertListsTheZone(t *testing.T, resp *provider.ConfigureResponse) {
	t.Helper()

	require.Empty(t, resp.Diagnostics)
	data, ok := resp.ResourceData.(*providerData)
	require.True(t, ok)
	assert.Same(t, data, resp.DataSourceData)

	zones, err := data.client.Zones.List(t.Context())
	require.NoError(t, err)
	require.Len(t, zones, 1)
	assert.Equal(t, "example.com", zones[0].Name)
}

// onlyError checks that resp has no data and one error, on the expected attribute, and returns it.
func onlyError(t *testing.T, resp *provider.ConfigureResponse, expected path.Path) diag.Diagnostic {
	t.Helper()

	assert.Nil(t, resp.ResourceData)
	assert.Nil(t, resp.DataSourceData)
	require.Len(t, resp.Diagnostics, 1)
	require.Equal(t, diag.SeverityError, resp.Diagnostics[0].Severity())

	actual, ok := resp.Diagnostics[0].(diag.DiagnosticWithPath)
	require.True(t, ok)
	assert.Equal(t, expected, actual.Path())

	return actual
}
