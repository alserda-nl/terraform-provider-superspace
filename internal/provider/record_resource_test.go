package provider

import (
	"bytes"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-log/tflogtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/alserda-nl/go-superspace/client"
	"github.com/alserda-nl/go-superspace/fakesuperspace"
	"github.com/alserda-nl/go-superspace/models"
)

// refusedGets answers the read of one record with a 403 while refuse is set, and passes every other request on.
type refusedGets struct {
	refuse bool
}

func (r *refusedGets) RoundTrip(req *http.Request) (*http.Response, error) {
	if r.refuse && req.Method == http.MethodGet && strings.Contains(req.URL.Path, "/records/") {
		return &http.Response{
			StatusCode: http.StatusForbidden,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader("{}")),
			Request:    req,
		}, nil
	}

	return http.DefaultTransport.RoundTrip(req)
}

func TestRecordResource_KeepsTheZonesCopyAfterAWrite(t *testing.T) {
	fake := fakesuperspace.New(t)
	zone := fake.SeedZone("example.com")
	record := fake.SeedRecord(zone.ID, models.Record{
		Type:  models.TypeA,
		Name:  "www",
		Value: "192.0.2.1",
		TTL:   defaultTTL,
	})
	gets := &refusedGets{}
	apiClient, err := client.New(
		fakesuperspace.APIKey,
		client.WithEndpoint(apiOf(t, fake)),
		client.WithMaxRetries(0),
		client.WithHTTPClient(&http.Client{Transport: gets}),
	)
	require.NoError(t, err)
	subject := &recordResource{data: &providerData{client: apiClient, zones: newZones(apiClient)}}
	recordsSchema, objectType := recordSchema(t)

	// stateOf returns model as the state Terraform holds.
	stateOf := func(model recordModel) tfsdk.State {
		state := tfsdk.State{Schema: recordsSchema, Raw: tftypes.NewValue(objectType, nil)}
		require.Empty(t, state.Set(t.Context(), model))

		return state
	}
	// update changes the record from state to value, and returns what the resource answered.
	update := func(state recordModel, value string) *resource.UpdateResponse {
		planned := state
		planned.Value = types.StringValue(value)
		raw := stateOf(planned).Raw
		resp := &resource.UpdateResponse{State: stateOf(state)}
		subject.Update(t.Context(), resource.UpdateRequest{
			Config: tfsdk.Config{Schema: recordsSchema, Raw: raw},
			Plan:   tfsdk.Plan{Schema: recordsSchema, Raw: raw},
			State:  stateOf(state),
		}, resp)

		return resp
	}
	remove := func(state recordModel) *resource.DeleteResponse {
		resp := &resource.DeleteResponse{State: stateOf(state)}
		subject.Delete(t.Context(), resource.DeleteRequest{State: stateOf(state)}, resp)

		return resp
	}
	// values reads the zone's copy, and returns its values and how many requests that took.
	values := func() ([]string, int) {
		before := len(fake.Requests())
		read, err := subject.data.zones.read(t.Context(), zone.ID)
		require.NoError(t, err)

		found := make([]string, 0, len(read.Records))
		for _, each := range read.Records {
			found = append(found, each.Value)
		}

		return found, len(fake.Requests()) - before
	}
	state := stored(recordModel{}, zone, record)
	values()
	sent := len(fake.Requests())

	require.Empty(t, update(state, "192.0.2.1").Diagnostics)

	assert.Len(t, fake.Requests(), sent, "an update that changes nothing sends nothing")

	require.Empty(t, update(state, "192.0.2.2").Diagnostics)

	actual, requests := values()
	assert.Equal(t, []string{"192.0.2.2"}, actual, "after an update")
	assert.Zero(t, requests, "after an update")

	fake.FailNext(http.StatusInternalServerError, 1)
	require.True(t, update(state, "192.0.2.3").Diagnostics.HasError())

	_, requests = values()
	assert.Equal(t, 1, requests, "after a failed update")

	gets.refuse = true
	require.True(t, update(state, "192.0.2.3").Diagnostics.HasError())
	gets.refuse = false

	actual, requests = values()
	assert.Equal(t, []string{"192.0.2.3"}, actual, "after a change that could not be read back")
	assert.Equal(t, 1, requests, "after a change that could not be read back")

	fake.FailNext(http.StatusForbidden, 1)
	require.True(t, remove(state).Diagnostics.HasError())

	_, requests = values()
	assert.Equal(t, 1, requests, "after a failed delete")

	require.Empty(t, remove(state).Diagnostics)

	actual, requests = values()
	assert.Empty(t, actual, "after a delete")
	assert.Zero(t, requests, "after a delete")
}

func TestStandsInTheWay(t *testing.T) {
	zone := models.Zone{
		Name: "example.com",
		Records: []models.Record{
			{
				ID:    "0c000000-0000-4000-8000-000000000001",
				Type:  models.TypeCNAME,
				Name:  "www",
				Value: "old.example.net",
			},
			{
				ID:    "0c000000-0000-4000-8000-000000000002",
				Type:  models.TypeCNAME,
				Name:  "www",
				Value: "new.example.net",
			},
			{
				ID:    "0c000000-0000-4000-8000-000000000003",
				Type:  models.TypeA,
				Name:  "shop",
				Value: "192.0.2.1",
			},
		},
	}

	cases := []struct {
		name   string
		record models.Record
		// expected is the ID of the record in the way, empty for none.
		expected string
	}{
		{
			name: "the record itself, behind another CNAME on the name",
			record: models.Record{
				Type:  models.TypeCNAME,
				Name:  "WWW",
				Value: "New.Example.net.",
			},
			expected: "0c000000-0000-4000-8000-000000000002",
		},
		{
			name: "a CNAME of another value on the name",
			record: models.Record{
				Type:  models.TypeCNAME,
				Name:  "www",
				Value: "third.example.net",
			},
			expected: "0c000000-0000-4000-8000-000000000001",
		},
		{
			name: "another value on the name of an A",
			record: models.Record{
				Type:  models.TypeA,
				Name:  "shop",
				Value: "192.0.2.2",
			},
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			actual, found := standsInTheWay(zone, testCase.record)

			assert.Equal(t, testCase.expected != "", found, "standsInTheWay of %v", testCase.record)
			assert.Equal(t, testCase.expected, actual.ID, "standsInTheWay of %v", testCase.record)
		})
	}
}

func TestRecordResource_FindKeepsARecordTheZonesReadLacked(t *testing.T) {
	fake := fakesuperspace.New(t)
	zone := fake.SeedZone("example.com")
	apiClient := fakeClient(t, fake)
	subject := &recordResource{data: &providerData{client: apiClient, zones: newZones(apiClient)}}
	lacking, err := subject.data.zones.read(t.Context(), zone.ID)
	require.NoError(t, err)
	record := fake.SeedRecord(zone.ID, models.Record{
		Type:  models.TypeA,
		Name:  "www",
		Value: "192.0.2.1",
	})

	found, err := subject.find(t.Context(), lacking, record.ID)

	require.NoError(t, err)
	assert.Equal(t, record.ID, found.ID)

	sent := len(fake.Requests())
	read, err := subject.data.zones.read(t.Context(), zone.ID)

	require.NoError(t, err)
	require.Len(t, read.Records, 1)
	assert.Equal(t, record.ID, read.Records[0].ID)
	assert.Len(t, fake.Requests(), sent, "a read after find sends nothing")
}

func TestRecordResource_ChecksTheConfigurationAtApply(t *testing.T) {
	recordsSchema, objectType := recordSchema(t)
	quoted := modelOf("TXT", "www", `"text"`)
	planned := tfsdk.State{Schema: recordsSchema, Raw: tftypes.NewValue(objectType, nil)}
	require.Empty(t, planned.Set(t.Context(), quoted))
	config := tfsdk.Config{Schema: recordsSchema, Raw: planned.Raw}
	plan := tfsdk.Plan{Schema: recordsSchema, Raw: planned.Raw}

	cases := []struct {
		name  string
		apply func(*recordResource) diag.Diagnostics
	}{
		{
			name: "Create",
			apply: func(subject *recordResource) diag.Diagnostics {
				resp := &resource.CreateResponse{State: tfsdk.State{Schema: recordsSchema, Raw: tftypes.NewValue(objectType, nil)}}
				subject.Create(t.Context(), resource.CreateRequest{Config: config, Plan: plan}, resp)

				return resp.Diagnostics
			},
		},
		{
			name: "Update",
			apply: func(subject *recordResource) diag.Diagnostics {
				resp := &resource.UpdateResponse{State: planned}
				subject.Update(t.Context(), resource.UpdateRequest{
					Config: config,
					Plan:   plan,
					State:  planned,
				}, resp)

				return resp.Diagnostics
			},
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			fake := fakesuperspace.New(t)
			fake.SeedZone("example.com")
			apiClient := fakeClient(t, fake)
			subject := &recordResource{data: &providerData{client: apiClient, zones: newZones(apiClient)}}

			actual := testCase.apply(subject).Errors()

			require.Len(t, actual, 1, "%s with a quoted TXT value", testCase.name)
			withPath, ok := actual[0].(diag.DiagnosticWithPath)
			require.True(t, ok, "no attribute on %q", actual[0].Summary())
			assert.Equal(t, "value", withPath.Path().String())
			assert.Empty(t, fake.Requests())
		})
	}
}

func TestRecordResource_CreateLogsWhichRecord(t *testing.T) {
	clearEnvironment(t)
	fake := fakesuperspace.New(t)
	fake.SeedZone("example.com")
	configured := configure(t.Context(), t, map[string]tftypes.Value{
		"api_key":  text(fakesuperspace.APIKey),
		"endpoint": text(apiOf(t, fake)),
	})
	require.Empty(t, configured.Diagnostics)
	data, ok := configured.ResourceData.(*providerData)
	require.True(t, ok)
	subject := &recordResource{data: data}
	recordsSchema, objectType := recordSchema(t)
	planned := tfsdk.State{Schema: recordsSchema, Raw: tftypes.NewValue(objectType, nil)}
	require.Empty(t, planned.Set(t.Context(), modelOf("A", "www", "192.0.2.1")))
	resp := &resource.CreateResponse{State: tfsdk.State{Schema: recordsSchema, Raw: tftypes.NewValue(objectType, nil)}}
	var output bytes.Buffer

	subject.Create(tflogtest.RootLogger(t.Context(), &output), resource.CreateRequest{
		Config: tfsdk.Config{Schema: recordsSchema, Raw: planned.Raw},
		Plan:   tfsdk.Plan{Schema: recordsSchema, Raw: planned.Raw},
	}, resp)

	require.Empty(t, resp.Diagnostics)
	lines, err := tflogtest.MultilineJSONDecode(&output)
	require.NoError(t, err)
	posts := slices.DeleteFunc(lines, func(line map[string]any) bool {
		return line["method"] != http.MethodPost
	})
	require.Len(t, posts, 1)
	assert.Equal(t, "A www", posts[0]["record"])
}

func TestCreateFailure(t *testing.T) {
	const advice = "The next apply looks in the zone first"
	cases := []struct {
		name     string
		status   int
		expected bool
	}{
		{
			name:     "a server error",
			status:   http.StatusInternalServerError,
			expected: true,
		},
		{
			name:   "a refusal",
			status: http.StatusUnprocessableEntity,
		},
		{
			name:   "not implemented",
			status: http.StatusNotImplemented,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			fake := fakesuperspace.New(t)
			zone := fake.SeedZone("example.com")
			apiClient := fakeClient(t, fake)
			fake.FailNext(testCase.status, 1)
			_, err := apiClient.Records.Create(t.Context(), zone.ID, models.RecordCreate{
				Type:  models.TypeA,
				Name:  "www",
				Value: "192.0.2.1",
			})
			require.Error(t, err)

			actual := createFailure(err)

			assert.Equal(t, testCase.expected, strings.Contains(actual, advice), "createFailure(%v) = %q", err, actual)
		})
	}
}

// A provider that is not configured has no zone copies to look in: the plan gets nothing.
func TestRecordResource_ModifyPlanWithoutAConfiguredProviderAddsNothing(t *testing.T) {
	recordsSchema, objectType := recordSchema(t)
	planned := tfsdk.State{Schema: recordsSchema, Raw: tftypes.NewValue(objectType, nil)}
	require.Empty(t, planned.Set(t.Context(), modelOf("A", "www", "192.0.2.1")))
	req := resource.ModifyPlanRequest{
		Config: tfsdk.Config{Schema: recordsSchema, Raw: planned.Raw},
		Plan:   tfsdk.Plan{Schema: recordsSchema, Raw: planned.Raw},
		State:  tfsdk.State{Schema: recordsSchema, Raw: tftypes.NewValue(objectType, nil)},
	}
	resp := &resource.ModifyPlanResponse{Plan: req.Plan}

	(&recordResource{}).ModifyPlan(t.Context(), req, resp)

	assert.Empty(t, resp.Diagnostics)
}
