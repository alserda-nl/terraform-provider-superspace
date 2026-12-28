package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/alserda-nl/go-superspace/cases"
	"github.com/alserda-nl/go-superspace/client"
	"github.com/alserda-nl/go-superspace/fakesuperspace"
	"github.com/alserda-nl/go-superspace/models"
	"github.com/alserda-nl/go-superspace/normalize"
)

// What becomes of a request of the table.
const (
	notWritable = "not writable in the schema"
	refused     = "refused by the provider"
	sent        = "sent"
)

// The table is go-superspace's cases package: requests with what the API answers to each.
func TestRecord_TheTableOfCases(t *testing.T) {
	const (
		otherType  = "a type that is not one of the eleven"
		noField    = "a field the schema lacks"
		leftOut    = "a required argument is left out"
		nameOrType = "a change of a name or a type"
	)
	// The key is the row's name, followed by " change" for its change.
	unwritable := map[string]string{
		"root-absent":        leftOut,
		"no-type":            leftOut,
		"no-value":           leftOut,
		"comment":            noField,
		"unknown-field":      noField,
		"type-as-text":       "a field of another kind",
		"flatten":            otherType,
		"type-ptr":           otherType,
		"type-16":            otherType,
		"type-redirect":      otherType,
		"type-pullzone":      otherType,
		"type-script":        otherType,
		"change-name change": nameOrType,
		"change-type change": nameOrType,
	}

	// Requests the API accepts and the provider refuses on purpose, each with why.
	stricter := map[string]string{
		"svcb-same-priority": "an SVCB or HTTPS record has its priority in its value, not in an argument",
	}

	groups := map[string]int{}
	var requests []string

	for _, row := range cases.All() {
		changeName := fmt.Sprintf("%s change", row.Name)
		requests = append(requests, row.Name)
		if row.Change != nil {
			requests = append(requests, changeName)
		}

		t.Run(row.Name, func(t *testing.T) {
			if _, ok := unwritable[row.Name]; ok {
				groups[notWritable]++
				_, err := modelFor(row.Send)
				require.Error(t, err, "the schema holds a create listed as not writable")
				require.Nil(t, row.Change, "the change of a create that is not writable")
				return
			}

			fake := fakesuperspace.New(t)
			zone := fake.SeedZone(cases.Zone)
			apiClient := fakeClient(t, fake)

			model, err := modelFor(row.Send)
			require.NoError(t, err)
			accepted := row.Kind == cases.Sent && row.Status == http.StatusOK && stricter[row.Name] == ""
			if diagnostics := model.validate(); diagnostics.HasError() {
				groups[refused]++
				assert.False(t, accepted, "validate() refuses a request the API accepts: %v", diagnostics)
				require.Nil(t, row.Change, "the change of a create that is refused")
				return
			}

			groups[sent]++
			assert.NotContains(t, stricter, row.Name, "validate() takes a request listed as refused on purpose")
			create, err := model.create(cases.Zone)
			require.NoError(t, err)

			made, err := apiClient.Records.Create(t.Context(), zone.ID, create)
			if err != nil {
				assertRefusal(t, err, row.Status)
				require.Nil(t, row.Change, "the change of a create the API refused")
				return
			}

			assertStored(t, row.Kind, model, *made, row.Status == http.StatusOK, row.Stored)

			if row.Change == nil {
				return
			}

			if _, ok := unwritable[changeName]; ok {
				groups[notWritable]++
				_, renames := row.Change.Send["name"]
				_, retypes := row.Change.Send["record_type"]
				require.True(t, renames || retypes, "a change listed as not writable changes neither a name nor a type")
				return
			}

			merged := maps.Clone(row.Send)
			maps.Copy(merged, row.Change.Send)
			require.NotContains(t, row.Change.Send, "name")
			require.NotContains(t, row.Change.Send, "record_type")
			after, err := modelFor(merged)
			require.NoError(t, err)
			accepted = row.Kind == cases.Sent && row.Change.Status == http.StatusAccepted
			if diagnostics := after.validate(); diagnostics.HasError() {
				groups[refused]++
				assert.False(t, accepted, "validate() refuses a change the API accepts: %v", diagnostics)
				return
			}

			groups[sent]++
			change, differs := after.changeFrom(model)
			require.True(t, differs, "changeFrom() finds no difference")

			err = apiClient.Records.Update(t.Context(), zone.ID, made.ID, change)
			if err != nil {
				assertRefusal(t, err, row.Change.Status)
				return
			}

			changed, err := apiClient.Records.Get(t.Context(), zone.ID, made.ID)
			require.NoError(t, err)
			assertStored(t, row.Kind, after, *changed, row.Change.Status == http.StatusAccepted, row.Change.Stored)
		})
	}

	for request := range unwritable {
		assert.True(t, slices.Contains(requests, request), "the table has no %q", request)
	}
	assert.Subset(t, requests, slices.Collect(maps.Keys(stricter)), "the table lacks a request listed as refused on purpose")
	t.Logf("%d requests: %v", len(requests), groups)
}

// modelFor returns the model that configures what a request of the table sends, and an error for what the schema cannot hold.
func modelFor(send map[string]any) (recordModel, error) {
	arguments := []string{"record_type", "name", "value", "ttl", "priority", "weight", "port", "flags", "record_tag"}
	for field := range send {
		if !slices.Contains(arguments, field) {
			return recordModel{}, fmt.Errorf("the schema lacks the field %q", field)
		}
	}
	for _, required := range []string{"record_type", "name", "value"} {
		if send[required] == nil {
			return recordModel{}, fmt.Errorf("the required argument %q is left out", required)
		}
	}

	record, err := recordOf(send)
	if err != nil {
		return recordModel{}, err
	}
	if _, ok := recordTypeOf(record.Type.String()); !ok {
		return recordModel{}, fmt.Errorf("%s is not a type of the resource", record.Type)
	}

	if record.TTL == 0 {
		record.TTL = defaultTTL
	}

	return recordModel{
		Zone:     types.StringValue(cases.Zone),
		Name:     types.StringValue(record.Name),
		Type:     types.StringValue(record.Type.String()),
		Value:    types.StringValue(record.Value),
		TTL:      types.Int64Value(int64(record.TTL)),
		Priority: optionalNumber(record.Priority),
		Weight:   optionalNumber(record.Weight),
		Port:     optionalNumber(record.Port),
		Flags:    optionalNumber(record.Flags),
		Tag:      types.StringPointerValue(record.Tag),
	}, nil
}

// recordOf returns the fields of a row as a record.
func recordOf(fields map[string]any) (models.Record, error) {
	encoded, err := json.Marshal(fields)
	if err != nil {
		return models.Record{}, err
	}

	var record models.Record
	err = json.Unmarshal(encoded, &record)

	return record, err
}

// assertRefusal checks that the API refused with the row's status.
func assertRefusal(t *testing.T, err error, status int) {
	t.Helper()

	var apiError *client.APIError
	require.True(t, errors.As(err, &apiError), "not the API's answer: %v", err)
	assert.Equal(t, status, apiError.StatusCode)
}

// assertStored checks that the stored record means what is configured, and for a request to send what the row says.
func assertStored(t *testing.T, kind cases.Kind, model recordModel, actual models.Record, accepts bool, row map[string]any) {
	t.Helper()

	require.True(t, accepts, "the API accepted what the row says it refuses")

	configured := model.record()
	assert.True(t, normalize.SameRecord(cases.Zone, configured, actual), "stored %+v for %+v", actual, configured)
	assert.Equal(t, configured.TTL, actual.TTL)

	if kind != cases.Sent {
		return
	}

	expected, err := recordOf(row)
	require.NoError(t, err)
	assert.True(t, normalize.SameRecord(cases.Zone, expected, actual), "stored %+v, the row says %+v", actual, expected)
	assert.Equal(t, expected.TTL, actual.TTL)
}
