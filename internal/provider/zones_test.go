package provider

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/alserda-nl/go-superspace/client"
	"github.com/alserda-nl/go-superspace/fakesuperspace"
	"github.com/alserda-nl/go-superspace/models"
)

// heldZoneID is the zone the held transport answers with.
const heldZoneID = "0a000000-0000-4000-8000-0000000000aa"

func TestSameZone(t *testing.T) {
	cases := []struct {
		name     string
		first    string
		second   string
		expected bool
	}{
		{
			name:     "capitals and a dot at the end",
			first:    "Example.COM.",
			second:   "example.com",
			expected: true,
		},
		{
			name:     "another top level domain",
			first:    "example.com",
			second:   "example.org",
			expected: false,
		},
		{
			name:     "no name",
			first:    "",
			second:   "example.com",
			expected: false,
		},
		{
			name:     "the sign for a zone's own name",
			first:    "@",
			second:   "example.com",
			expected: false,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			actual := sameZone(testCase.first, testCase.second)

			assert.Equal(t, testCase.expected, actual, "sameZone(%q, %q)", testCase.first, testCase.second)
		})
	}
}

func TestZones_ReadsTheListOnceForEveryone(t *testing.T) {
	fake := fakesuperspace.New(t)
	seeded := fake.SeedZone("example.com")
	copies := newZones(fakeClient(t, fake))

	together(50, func() {
		actual, err := copies.byName(t.Context(), "example.com")
		assert.NoError(t, err)
		assert.Equal(t, seeded.ID, actual.ID)
	})

	assert.Len(t, fake.Requests(), 1)
}

func TestZones_ReadsAZoneOnceForEveryone(t *testing.T) {
	fake := fakesuperspace.New(t)
	seeded := fake.SeedZone("example.com")
	copies := newZones(fakeClient(t, fake))

	together(50, func() {
		actual, err := copies.read(t.Context(), seeded.ID)
		assert.NoError(t, err)
		assert.Equal(t, seeded.ID, actual.ID)
	})

	assert.Len(t, fake.Requests(), 1)
}

func TestZones_ByNameFindsOneZone(t *testing.T) {
	cases := []struct {
		name     string
		seeded   []string
		zoneName string
		expected error
	}{
		{
			name:     "another spelling",
			seeded:   []string{"example.com", "example.org"},
			zoneName: "Example.COM.",
		},
		{
			name:     "an unknown name",
			seeded:   []string{"example.com", "example.org"},
			zoneName: "missing.example.com",
			expected: client.ErrZoneNotFound,
		},
		{
			name:     "two zones of one name",
			seeded:   []string{"example.com", "example.com"},
			zoneName: "example.com",
			expected: client.ErrAmbiguousZone,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			fake := fakesuperspace.New(t)
			var seeded []models.Zone
			for _, name := range testCase.seeded {
				seeded = append(seeded, fake.SeedZone(name))
			}
			apiClient := fakeClient(t, fake)

			actual, err := newZones(apiClient).byName(t.Context(), testCase.zoneName)

			if testCase.expected == nil {
				require.NoError(t, err, "byName(%q)", testCase.zoneName)
				assert.Equal(t, seeded[0].ID, actual.ID, "byName(%q)", testCase.zoneName)
				return
			}

			require.ErrorIs(t, err, testCase.expected, "byName(%q)", testCase.zoneName)

			// The client words the same refusal, with the number of zones or both IDs.
			_, expected := apiClient.Zones.ByName(t.Context(), testCase.zoneName)
			assert.EqualError(t, err, expected.Error(), "byName(%q)", testCase.zoneName)
		})
	}
}

func TestZones_ReadByName(t *testing.T) {
	fake := fakesuperspace.New(t)
	seeded := fake.SeedZone("example.com")
	copies := newZones(fakeClient(t, fake))

	actual, err := copies.readByName(t.Context(), "Example.COM.")

	require.NoError(t, err)
	assert.Equal(t, seeded.ID, actual.ID)
	assert.Len(t, fake.Requests(), 2)

	_, err = copies.readByName(t.Context(), "missing.example.com")

	require.ErrorIs(t, err, client.ErrZoneNotFound)
	_, expected := copies.byName(t.Context(), "missing.example.com")
	assert.EqualError(t, err, expected.Error())
}

func TestZones_AFailedReadIsNotKept(t *testing.T) {
	fake := fakesuperspace.New(t)
	seeded := fake.SeedZone("example.com")
	copies := newZones(fakeClient(t, fake))
	fake.FailNext(http.StatusInternalServerError, 1)

	_, err := copies.read(t.Context(), seeded.ID)
	require.Error(t, err)

	actual, err := copies.read(t.Context(), seeded.ID)

	require.NoError(t, err)
	assert.Equal(t, seeded.ID, actual.ID)
	assert.Len(t, fake.Requests(), 2)
}

func TestZones_AWaiterGetsTheAskersError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		transport := newHeldTransport()
		copies := newZones(transport.client(t))
		asker := readInBackground(t.Context(), copies)
		synctest.Wait()
		waiter := readInBackground(t.Context(), copies)
		synctest.Wait()

		transport.statuses <- http.StatusInternalServerError
		askerResult, waiterResult := <-asker, <-waiter

		require.Error(t, askerResult.err)
		assert.Equal(t, askerResult.err, waiterResult.err)
		assert.EqualValues(t, 1, transport.requests.Load())
	})
}

func TestZones_AWaiterAsksItselfWhenTheAskersContextEnded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		transport := newHeldTransport()
		copies := newZones(transport.client(t))
		askerContext, cancel := context.WithCancel(t.Context())
		asker := readInBackground(askerContext, copies)
		synctest.Wait()
		waiter := readInBackground(t.Context(), copies)
		synctest.Wait()

		cancel()
		synctest.Wait()
		transport.statuses <- http.StatusOK
		askerResult, waiterResult := <-asker, <-waiter

		require.ErrorIs(t, askerResult.err, context.Canceled)
		require.NoError(t, waiterResult.err)
		assert.Equal(t, heldZoneID, waiterResult.zone.ID)
		assert.EqualValues(t, 2, transport.requests.Load())
	})
}

func TestZones_AWaiterStopsWhenItsOwnContextEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		transport := newHeldTransport()
		copies := newZones(transport.client(t))
		asker := readInBackground(t.Context(), copies)
		synctest.Wait()
		waiterContext, cancel := context.WithCancel(t.Context())
		waiter := readInBackground(waiterContext, copies)
		synctest.Wait()

		cancel()
		waiterResult := <-waiter

		require.ErrorIs(t, waiterResult.err, context.Canceled)
		assert.ErrorContains(t, waiterResult.err, "waiting for a read")

		transport.statuses <- http.StatusOK
		askerResult := <-asker

		require.NoError(t, askerResult.err)
		assert.EqualValues(t, 1, transport.requests.Load())
	})
}

func TestZones_GivesCopies(t *testing.T) {
	fake := fakesuperspace.New(t)
	seeded := fake.SeedZone("example.com")
	record := fake.SeedRecord(seeded.ID, models.Record{
		Type:  models.TypeA,
		Name:  "www",
		Value: "192.0.2.1",
	})
	copies := newZones(fakeClient(t, fake))
	first, err := copies.read(t.Context(), seeded.ID)
	require.NoError(t, err)
	require.Len(t, first.Records, 1)

	first.Records[0] = models.Record{}
	actual, err := copies.read(t.Context(), seeded.ID)

	require.NoError(t, err)
	require.Len(t, actual.Records, 1)
	assert.Equal(t, record.ID, actual.Records[0].ID)
}

func TestZones_PutRemoveAndDrop(t *testing.T) {
	fake := fakesuperspace.New(t)
	seeded := fake.SeedZone("example.com")
	first := fake.SeedRecord(seeded.ID, models.Record{
		Type:  models.TypeA,
		Name:  "www",
		Value: "192.0.2.1",
	})
	second := models.Record{ID: "0c000000-0000-4000-8000-0000000000bb", Value: "192.0.2.2"}
	copies := newZones(fakeClient(t, fake))
	values := func() []string {
		zone, err := copies.read(t.Context(), seeded.ID)
		require.NoError(t, err)

		found := make([]string, 0, len(zone.Records))
		for _, record := range zone.Records {
			found = append(found, record.Value)
		}

		return found
	}

	copies.put(seeded.ID, second)
	copies.remove(seeded.ID, first.ID)

	assert.Empty(t, fake.Requests(), "without a copy")
	assert.Equal(t, []string{"192.0.2.1"}, values(), "without a copy")

	copies.put(seeded.ID, second)

	assert.Equal(t, []string{"192.0.2.1", "192.0.2.2"}, values(), "after a put of a new record")

	first.Value = "192.0.2.3"
	copies.put(seeded.ID, first)

	assert.ElementsMatch(t, []string{"192.0.2.2", "192.0.2.3"}, values(), "after a put of a known record")

	copies.remove(seeded.ID, second.ID)

	assert.Equal(t, []string{"192.0.2.3"}, values(), "after a remove")
	assert.Len(t, fake.Requests(), 1)

	copies.drop(seeded.ID)

	assert.Equal(t, []string{"192.0.2.1"}, values(), "after a drop")
	assert.Len(t, fake.Requests(), 2)
}

func TestZones_AWriteDuringAReadIsNotKept(t *testing.T) {
	cases := []struct {
		name  string
		write func(copies *zones)
	}{
		{
			name: "put",
			write: func(copies *zones) {
				copies.put(heldZoneID, models.Record{ID: "0c000000-0000-4000-8000-0000000000bb"})
			},
		},
		{
			name: "remove",
			write: func(copies *zones) {
				copies.remove(heldZoneID, "0c000000-0000-4000-8000-0000000000bb")
			},
		},
		{
			name: "drop",
			write: func(copies *zones) {
				copies.drop(heldZoneID)
			},
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				transport := newHeldTransport()
				copies := newZones(transport.client(t))
				asker := readInBackground(t.Context(), copies)
				synctest.Wait()
				waiter := readInBackground(t.Context(), copies)
				synctest.Wait()

				testCase.write(copies)
				transport.statuses <- http.StatusOK
				askerResult, waiterResult := <-asker, <-waiter

				require.NoError(t, askerResult.err)
				require.NoError(t, waiterResult.err)
				assert.Equal(t, heldZoneID, waiterResult.zone.ID)

				next := readInBackground(t.Context(), copies)
				synctest.Wait()
				transport.statuses <- http.StatusOK

				require.NoError(t, (<-next).err)
				assert.EqualValues(t, 2, transport.requests.Load())
			})
		})
	}
}

func TestZones_CreatesInOneZoneGoOneAtATime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		copies := newZones(newHeldTransport().client(t))
		unlock, err := copies.lockCreates(t.Context(), "first")
		require.NoError(t, err)

		other, err := copies.lockCreates(t.Context(), "second")

		require.NoError(t, err, "a create in another zone")
		other()

		ended, cancel := context.WithCancel(t.Context())
		results := make(chan error, 1)
		go func() {
			_, err := copies.lockCreates(ended, "first")
			results <- err
		}()
		synctest.Wait()
		cancel()

		require.ErrorIs(t, <-results, context.Canceled)

		var entered atomic.Bool
		go func() {
			next, err := copies.lockCreates(t.Context(), "first")
			assert.NoError(t, err)
			entered.Store(true)
			next()
		}()
		synctest.Wait()

		assert.False(t, entered.Load(), "a second create while the first has the turn")

		unlock()
		synctest.Wait()

		assert.True(t, entered.Load(), "a second create after the turn was given back")
	})
}

// fakeClient returns a client of fake that tries nothing again.
func fakeClient(t *testing.T, fake *fakesuperspace.Server) *client.Client {
	t.Helper()

	apiClient, err := client.New(fakesuperspace.APIKey, client.WithEndpoint(apiOf(t, fake)), client.WithMaxRetries(0))
	require.NoError(t, err)

	return apiClient
}

// together runs call on count goroutines and waits for all of them.
func together(count int, call func()) {
	var group sync.WaitGroup
	for range count {
		group.Go(call)
	}
	group.Wait()
}

// readResult is what one read of the held zone returned.
type readResult struct {
	zone models.Zone
	err  error
}

// readInBackground reads the held zone on a goroutine of its own and sends what it got.
func readInBackground(ctx context.Context, copies *zones) <-chan readResult {
	results := make(chan readResult, 1)
	go func() {
		zone, err := copies.read(ctx, heldZoneID)
		results <- readResult{zone: zone, err: err}
	}()

	return results
}

// heldTransport answers from memory, each request only once the test sends its status.
type heldTransport struct {
	statuses chan int
	requests atomic.Int32
}

// newHeldTransport is called inside a synctest bubble, so that a wait on its channel counts as blocked.
func newHeldTransport() *heldTransport {
	return &heldTransport{statuses: make(chan int)}
}

func (h *heldTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	h.requests.Add(1)

	select {
	case status := <-h.statuses:
		body := fmt.Sprintf(`{"dns_zone":{"id":%q,"name":"example.com","records":[]}}`, heldZoneID)

		return &http.Response{
			StatusCode: status,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    req,
		}, nil
	case <-req.Context().Done():
		return nil, req.Context().Err()
	}
}

// client returns a client whose requests h answers.
func (h *heldTransport) client(t *testing.T) *client.Client {
	t.Helper()

	apiClient, err := client.New(
		"made-up-key",
		client.WithHTTPClient(&http.Client{Transport: h}),
		client.WithMaxRetries(0),
	)
	require.NoError(t, err)

	return apiClient
}
