package testacc

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/alserda-nl/go-superspace/client"
	"github.com/alserda-nl/go-superspace/fakesuperspace"
	"github.com/alserda-nl/go-superspace/models"
)

// standIn is a fake that stands in for the real API, with a test zone that holds its marker and one record.
type standIn struct {
	fake   *fakesuperspace.Server
	zone   models.Zone
	record models.Record
	// endpoint is the fake's address with the API's path.
	endpoint string
	// direct calls the fake itself, past any guard.
	direct *client.Client
}

func newStandIn(t *testing.T) standIn {
	t.Helper()

	fake := fakesuperspace.New(t)
	zone := fake.SeedZone(zoneName)
	fake.SeedRecord(zone.ID, models.Record{
		Type:  models.TypeTXT,
		Name:  markerName,
		Value: zoneName,
		TTL:   300,
	})
	record := fake.SeedRecord(zone.ID, models.Record{
		Type:  models.TypeA,
		Name:  "kept",
		Value: "192.0.2.1",
		TTL:   300,
	})

	return standIn{
		fake:     fake,
		zone:     zone,
		record:   record,
		endpoint: apiOf(t, fake.URL),
		direct:   newClient(t, fakesuperspace.APIKey, fake.URL),
	}
}

// checked returns the backend of the stand-in's test zone, with its guard.
func (s standIn) checked(t *testing.T) *backend {
	t.Helper()

	b, err := checkedTestZone(s.endpoint, fakesuperspace.APIKey, zoneName)
	require.NoError(t, err)
	t.Cleanup(b.proxy.Close)

	return b
}

// writes returns the requests the fake got that are no read.
func writes(fake *fakesuperspace.Server) []fakesuperspace.Request {
	return slices.DeleteFunc(fake.Requests(), func(request fakesuperspace.Request) bool {
		return request.Method == http.MethodGet
	})
}

func TestTestZone_AZoneWithoutItsMarkerIsRefused(t *testing.T) {
	cases := []struct {
		name   string
		marker string
	}{
		{
			name:   "no marker",
			marker: "",
		},
		{
			name:   "a marker that names another zone",
			marker: "example.org",
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			fake := fakesuperspace.New(t)
			zone := fake.SeedZone(zoneName)
			if testCase.marker != "" {
				fake.SeedRecord(zone.ID, models.Record{
					Type:  models.TypeTXT,
					Name:  markerName,
					Value: testCase.marker,
				})
			}

			actual, err := checkedTestZone(apiOf(t, fake.URL), fakesuperspace.APIKey, zoneName)

			assert.ErrorContains(t, err, markerName)
			assert.Nil(t, actual)
			assert.Empty(t, writes(fake))
		})
	}
}

func TestTestZone_LeftoversOfAnEarlierRunStopTheNext(t *testing.T) {
	inName := models.Record{
		Type:  models.TypeA,
		Name:  "www.t-0a1b2c",
		Value: "192.0.2.2",
	}
	inValue := models.Record{
		Type:  models.TypeTXT,
		Name:  "www",
		Value: "text t-0A1B2C",
	}
	cases := []struct {
		name      string
		leftovers []models.Record
	}{
		{
			name:      "a label in the name",
			leftovers: []models.Record{inName},
		},
		{
			name:      "a label in the value",
			leftovers: []models.Record{inValue},
		},
		{
			name:      "two records",
			leftovers: []models.Record{inName, inValue},
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			s := newStandIn(t)
			expected := make([]string, 0, len(testCase.leftovers))
			for _, record := range testCase.leftovers {
				left := s.fake.SeedRecord(s.zone.ID, record)
				expected = append(expected, fmt.Sprintf("%s %q with the value %q (ID %s)", left.Type, left.Name, left.Value, left.ID))
			}

			actual, err := checkedTestZone(s.endpoint, fakesuperspace.APIKey, zoneName)

			assert.EqualError(t, err, fmt.Sprintf(
				"the zone holds %d records an earlier run left: %s; delete them in Superspace and run again",
				len(expected),
				strings.Join(expected, ", "),
			))
			assert.Nil(t, actual)
			assert.Empty(t, writes(s.fake))
		})
	}
}

func TestTestZone_AZoneThatChangedFailsTheRun(t *testing.T) {
	cases := []struct {
		name string
		// change changes the zone and returns the ID of the record it touched.
		change   func(t *testing.T, s standIn) string
		expected string
	}{
		{
			name: "a record with another value",
			change: func(t *testing.T, s standIn) string {
				value := "192.0.2.9"
				require.NoError(t, s.direct.Records.Update(t.Context(), s.zone.ID, s.record.ID, models.RecordUpdate{Value: &value}))

				return s.record.ID
			},
			expected: `changed: it holds {"id":`,
		},
		{
			name: "a record that is gone",
			change: func(t *testing.T, s standIn) string {
				require.NoError(t, s.direct.Records.Delete(t.Context(), s.zone.ID, s.record.ID))

				return s.record.ID
			},
			expected: "is gone",
		},
		{
			name: "a record left behind",
			change: func(_ *testing.T, s standIn) string {
				return s.fake.SeedRecord(s.zone.ID, models.Record{
					Type:  models.TypeA,
					Name:  "left",
					Value: "192.0.2.3",
				}).ID
			},
			expected: "was left behind",
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			s := newStandIn(t)
			b := s.checked(t)
			require.NoError(t, b.checkUnchanged(t.Context()))
			id := testCase.change(t, s)

			actual := b.checkUnchanged(t.Context())

			require.Error(t, actual)
			assert.Contains(t, actual.Error(), id)
			assert.Contains(t, actual.Error(), testCase.expected)
		})
	}
}

func TestGuard_RefusesAWriteThatIsNotTheRuns(t *testing.T) {
	cases := []struct {
		name   string
		method string
		// own has path take a record the run made, in place of one from before.
		own bool
		// path is the path under the API, given the test zone, another zone and a record.
		path func(zone, other, record string) string
		// body is the request's body, given the run's label.
		body func(label string) string
		// expected is the rule the guard names in its refusal.
		expected string
	}{
		{
			name:     "a read in another zone",
			expected: "only the test zone is read and written",
			method:   http.MethodGet,
			path: func(_, other, _ string) string {
				return path.Join("dns_zones", other)
			},
		},
		{
			name:     "a create in another zone",
			expected: "only the test zone is read and written",
			method:   http.MethodPost,
			path: func(_, other, _ string) string {
				return path.Join("dns_zones", other, "records")
			},
			body: func(label string) string {
				return fmt.Sprintf(`{"dns_record":{"record_type":0,"name":"www.%s","value":"192.0.2.1"}}`, label)
			},
		},
		{
			name:     "a create without the label",
			expected: "lacks the run's label",
			method:   http.MethodPost,
			path: func(zone, _, _ string) string {
				return path.Join("dns_zones", zone, "records")
			},
			body: func(string) string {
				return `{"dns_record":{"record_type":0,"name":"www","value":"192.0.2.1"}}`
			},
		},
		{
			name:     "a change of a record from before",
			expected: "only a record this run created is changed or deleted",
			method:   http.MethodPatch,
			path: func(zone, _, record string) string {
				return path.Join("dns_zones", zone, "records", record)
			},
			body: func(string) string {
				return `{"dns_record":{"ttl":600}}`
			},
		},
		{
			name:     "a delete of a record from before",
			expected: "only a record this run created is changed or deleted",
			method:   http.MethodDelete,
			path: func(zone, _, record string) string {
				return path.Join("dns_zones", zone, "records", record)
			},
		},
		{
			name:     "a delete of a record from before, its ID with an encoded character",
			expected: "a path with encoded characters",
			method:   http.MethodDelete,
			path: func(zone, _, record string) string {
				return path.Join("dns_zones", zone, "records", fmt.Sprintf("%%%x%s", record[0], record[1:]))
			},
		},
		{
			name:     "a delete of a record from before, its ID with a format after it",
			expected: "only a record this run created is changed or deleted",
			method:   http.MethodDelete,
			path: func(zone, _, record string) string {
				return path.Join("dns_zones", zone, "records", fmt.Sprintf("%s.json", record))
			},
		},
		{
			name:     "a delete of a record from before, its ID in capitals",
			expected: "only a record this run created is changed or deleted",
			method:   http.MethodDelete,
			path: func(zone, _, record string) string {
				return path.Join("dns_zones", zone, "records", strings.ToUpper(record))
			},
		},
		{
			name:     "a delete of a record the run made, its ID in capitals",
			expected: "only a record this run created is changed or deleted",
			own:      true,
			method:   http.MethodDelete,
			path: func(zone, _, record string) string {
				return path.Join("dns_zones", zone, "records", strings.ToUpper(record))
			},
		},
		{
			name:     "a delete of an ID nobody made",
			expected: "only a record this run created is changed or deleted",
			method:   http.MethodDelete,
			path: func(zone, _, _ string) string {
				return path.Join("dns_zones", zone, "records", "0c000000-0000-4000-8000-0000000000aa")
			},
		},
		{
			name:     "a delete of a record from before, a space after its ID",
			expected: "a path with encoded characters",
			method:   http.MethodDelete,
			path: func(zone, _, record string) string {
				return path.Join("dns_zones", zone, "records", fmt.Sprintf("%s%%20", record))
			},
		},
		{
			name:     "a PUT on a record the run made",
			expected: "not a request the tests make",
			own:      true,
			method:   http.MethodPut,
			path: func(zone, _, record string) string {
				return path.Join("dns_zones", zone, "records", record)
			},
			body: func(string) string {
				return `{"dns_record":{"ttl":600}}`
			},
		},
		{
			name:     "a read of the records without an ID",
			expected: "not a request the tests make",
			method:   http.MethodGet,
			path: func(zone, _, _ string) string {
				return fmt.Sprintf("dns_zones/%s/records/", zone)
			},
		},
		{
			name:     "a read of a path below a record",
			expected: "not a request the tests make",
			method:   http.MethodGet,
			path: func(zone, _, record string) string {
				return path.Join("dns_zones", zone, "records", record, "more")
			},
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			s := newStandIn(t)
			other := s.fake.SeedZone("example.org")
			b := s.checked(t)
			record := s.record.ID
			if testCase.own {
				record = b.makeRecord(t, models.RecordCreate{
					Type:  models.TypeA,
					Name:  b.name("own"),
					Value: "192.0.2.4",
				}).ID
			}
			address := fmt.Sprintf("%s/%s", b.proxy.api, testCase.path(s.zone.ID, other.ID, record))
			var body string
			if testCase.body != nil {
				body = testCase.body(b.label)
			}
			request, err := http.NewRequestWithContext(t.Context(), testCase.method, address, strings.NewReader(body))
			require.NoError(t, err)
			request.Header.Set("Authorization", fmt.Sprintf("Bearer %s", fakesuperspace.APIKey))
			count := len(s.fake.Requests())

			response, err := http.DefaultClient.Do(request)
			require.NoError(t, err)
			answered, err := io.ReadAll(response.Body)
			require.NoError(t, err)
			require.NoError(t, response.Body.Close())

			assert.Equal(t, http.StatusForbidden, response.StatusCode)
			assert.Contains(t, string(answered), "the tests' guard refused")
			assert.Contains(t, string(answered), testCase.expected)
			assert.Len(t, s.fake.Requests(), count, "requests that reached the fake")
			assert.Len(t, b.guard.refusals(), 1)
		})
	}
}

func TestGuard_PassesTheRunsOwnRequests(t *testing.T) {
	s := newStandIn(t)
	b := s.checked(t)
	ttl := 600

	_, err := b.client.Zones.List(t.Context())
	require.NoError(t, err)
	_, err = b.client.Zones.Get(t.Context(), b.zone.ID)
	require.NoError(t, err)
	named, err := b.client.Records.Create(t.Context(), b.zone.ID, models.RecordCreate{
		Type:  models.TypeA,
		Name:  b.name("www"),
		Value: "192.0.2.2",
	})
	require.NoError(t, err)
	_, err = b.client.Records.Create(t.Context(), b.zone.ID, models.RecordCreate{
		Type:  models.TypeTXT,
		Name:  "www",
		Value: b.name("text"),
	})
	require.NoError(t, err)

	require.NoError(t, b.client.Records.Update(t.Context(), b.zone.ID, named.ID, models.RecordUpdate{TTL: &ttl}))
	_, err = b.client.Records.Get(t.Context(), b.zone.ID, named.ID)
	require.NoError(t, err)
	require.NoError(t, b.client.Records.Delete(t.Context(), b.zone.ID, named.ID))
	var made models.Record
	t.Run("a record deleted when its test ends", func(t *testing.T) {
		made = b.makeRecord(t, models.RecordCreate{
			Type:  models.TypeA,
			Name:  b.name("made"),
			Value: "192.0.2.3",
		})
	})

	assert.Regexp(t, leftover, b.name("www"))
	_, err = s.direct.Records.Get(t.Context(), b.zone.ID, made.ID)
	assert.ErrorIs(t, err, client.ErrNotFound)
	assert.Empty(t, b.guard.refusals())
	assert.Len(t, writes(s.fake), 6, "writes that reached the fake")
}

// answering returns the stand-in with answer between its fake and whoever calls it.
func (s standIn) answering(t *testing.T, answer func(*http.Response) error) standIn {
	t.Helper()

	target, err := url.Parse(s.fake.URL)
	require.NoError(t, err)
	changing := forwardTo(target)
	changing.ModifyResponse = answer
	server := httptest.NewServer(changing)
	t.Cleanup(server.Close)
	s.endpoint = apiOf(t, server.URL)

	return s
}

func TestGuard_NotesTheRecordACreateMade(t *testing.T) {
	cases := []struct {
		name string
		// answer changes what the API answers.
		answer func(*http.Response) error
	}{
		{
			name:   "in a compressed answer",
			answer: compress,
		},
		{
			name: "in an answer with status 201",
			answer: func(response *http.Response) error {
				if response.Request.Method == http.MethodPost {
					response.StatusCode = http.StatusCreated
				}

				return nil
			},
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			b := newStandIn(t).answering(t, testCase.answer).checked(t)

			made := b.makeRecord(t, models.RecordCreate{
				Type:  models.TypeA,
				Name:  b.name("www"),
				Value: "192.0.2.2",
			})

			require.NoError(t, b.client.Records.Delete(t.Context(), b.zone.ID, made.ID))
			assert.Empty(t, b.guard.refusals())
		})
	}
}

func TestGuard_TrustsNoIDInTheAnswerOfARefusedCreate(t *testing.T) {
	s := newStandIn(t)
	// The API refuses every create, with an answer that names the record from before.
	b := s.answering(t, func(response *http.Response) error {
		if response.Request.Method == http.MethodPost {
			body := fmt.Sprintf(`{"dns_record":{"id":%q}}`, s.record.ID)
			response.StatusCode = http.StatusUnprocessableEntity
			response.Body = io.NopCloser(strings.NewReader(body))
			response.ContentLength = int64(len(body))
			response.Header.Set("Content-Length", strconv.Itoa(len(body)))
		}

		return nil
	}).checked(t)

	_, err := b.client.Records.Create(t.Context(), b.zone.ID, models.RecordCreate{
		Type:  models.TypeA,
		Name:  b.name("www"),
		Value: "192.0.2.2",
	})
	require.Error(t, err)

	require.Error(t, b.client.Records.Delete(t.Context(), b.zone.ID, s.record.ID))
	_, err = s.direct.Records.Get(t.Context(), s.zone.ID, s.record.ID)
	require.NoError(t, err)
	assert.Len(t, b.guard.refusals(), 1)
}

func TestGuard_BeforeItKnowsTheTestZoneOnlyTheZoneListPasses(t *testing.T) {
	cases := []struct {
		name string
		path string
		// expected is the rule the guard names, empty for a request it sends on.
		expected string
	}{
		{
			name: "the zone list",
			path: "/dns_zones",
		},
		{
			name:     "a zone without an ID",
			path:     "/dns_zones/",
			expected: "only the test zone is read and written",
		},
		{
			name:     "a record of a zone without an ID",
			path:     "/dns_zones//records/0c000000-0000-4000-8000-000000000001",
			expected: "only the test zone is read and written",
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			subject := &guard{label: "t-000000"}
			request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, testCase.path, nil)

			actual := subject.broken(request)

			assert.Equal(t, testCase.expected, actual, "broken for %s", testCase.path)
		})
	}
}

// compress compresses an answer for a request that takes gzip.
func compress(response *http.Response) error {
	if !strings.Contains(response.Request.Header.Get("Accept-Encoding"), "gzip") {
		return nil
	}

	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	if _, err := io.Copy(writer, response.Body); err != nil {
		return err
	}
	if err := writer.Close(); err != nil {
		return err
	}

	response.Body = io.NopCloser(&compressed)
	response.ContentLength = int64(compressed.Len())
	response.Header.Set("Content-Length", strconv.Itoa(compressed.Len()))
	response.Header.Set("Content-Encoding", "gzip")

	return nil
}

func TestTestZone_AProviderBlockWithoutAnEndpointGoesThroughTheGuard(t *testing.T) {
	s := newStandIn(t)
	b := s.checked(t)
	t.Setenv(envAPIKey, fakesuperspace.APIKey)
	// An address nothing listens on, so that no failure here can call Superspace.
	t.Setenv(envEndpoint, deadEndpoint)
	require.NoError(t, b.guardByDefault())
	count := len(s.fake.Requests())

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(t),
		Steps: []resource.TestStep{
			{
				Config: fmt.Sprintf("provider \"superspace\" {}\n\ndata \"superspace_dns_zone\" \"test\" {\n  name = %q\n}\n", zoneName),
				Check:  resource.TestCheckResourceAttr("data.superspace_dns_zone.test", "id", s.zone.ID),
			},
		},
	})

	assert.Greater(t, len(s.fake.Requests()), count, "requests that reached the fake")
	assert.Empty(t, b.guard.refusals())
}

func TestTestZone_TheProviderBlockNamesNoKey(t *testing.T) {
	b := newStandIn(t).checked(t)

	actual := b.providerBlock()

	assert.Contains(t, actual, fmt.Sprintf("endpoint = %q", b.proxy.api))
	assert.NotContains(t, actual, "api_key")
	assert.NotContains(t, actual, fakesuperspace.APIKey)
}
