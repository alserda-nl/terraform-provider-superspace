// Package testacc runs Terraform against the provider and a fake Superspace of each test's own,
// or, with SUPERSPACE_REAL_API=1, against the real API in the zone SUPERSPACE_TEST_ZONE names.
package testacc

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/stretchr/testify/require"

	"github.com/alserda-nl/go-superspace/client"
	"github.com/alserda-nl/go-superspace/fakesuperspace"
	"github.com/alserda-nl/go-superspace/models"
	"github.com/alserda-nl/go-superspace/normalize"
	"github.com/alserda-nl/terraform-provider-superspace/internal/provider"
)

// The environment variables the tests read or take away.
const (
	envAPIKey   = "SUPERSPACE_API_KEY"
	envEndpoint = "SUPERSPACE_API_URL"
	envRealAPI  = "SUPERSPACE_REAL_API"
	envTestZone = "SUPERSPACE_TEST_ZONE"
)

// zoneName is the zone a fake's backend seeds.
const zoneName = "example.com"

// deadEndpoint is where a provider block without an endpoint goes in a test: nothing listens there.
const deadEndpoint = "http://127.0.0.1:1/api"

// The test zone.
const (
	// superspaceAPI is the API's own address, which a run in the test zone calls through the guard.
	superspaceAPI = "https://control.superspace.nl/api"
	// markerName is the TXT record that marks a zone as one tests may write in; its value is the zone's own name.
	markerName = "_superspace-test-zone"
	// zoneTimeout bounds each check of the test zone, and outlasts the client's wait after a 429.
	zoneTimeout = 15 * time.Minute
)

// leftover matches the label of a run of these tests, where it is not part of a longer word.
var leftover = regexp.MustCompile(`(?i)(^|[^a-z0-9])t-[0-9a-f]{6}([^0-9a-f]|$)`)

// testZone is the backend every test shares in a run in the test zone; nil against the fake.
//
//nolint:gochecknoglobals // made once per run by TestMain, read by the tests
var testZone *backend

func TestMain(m *testing.M) {
	isolateEnvironment()
	os.Exit(run(m))
}

// run runs the tests and returns their exit code. In the test zone it returns 1 when the zone cannot
// be used, is not as it was after the tests, or the guard refused a request.
func run(m *testing.M) int {
	if os.Getenv(envRealAPI) != "1" || os.Getenv(resource.EnvTfAcc) == "" {
		return m.Run()
	}

	b, err := checkedTestZone(superspaceAPI, os.Getenv(envAPIKey), os.Getenv(envTestZone))
	if err != nil {
		fmt.Fprintf(os.Stderr, "testacc: no test ran: %v\n", err)
		return 1
	}
	defer b.proxy.Close()
	if err := b.guardByDefault(); err != nil {
		fmt.Fprintf(os.Stderr, "testacc: no test ran: %v\n", err)
		return 1
	}

	fmt.Printf("target: the real API, in the zone %q\n", b.zone.Name)
	testZone = b
	code := m.Run()

	ctx, cancel := context.WithTimeout(context.Background(), zoneTimeout)
	defer cancel()
	if err := b.checkUnchanged(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "testacc: after the tests: %v\n", err)
		code = 1
	}
	if refused := b.guard.refusals(); len(refused) > 0 {
		fmt.Fprintf(os.Stderr, "testacc: the guard refused:\n%s\n", strings.Join(refused, "\n"))
		code = 1
	}

	return code
}

// checkedTestZone returns the backend of the zone called name at the API at endpoint, once the zone
// holds its marker and nothing an earlier run left behind. Its proxy is the guard in front of endpoint.
func checkedTestZone(endpoint, apiKey, name string) (*backend, error) {
	if apiKey == "" || name == "" {
		return nil, fmt.Errorf("the test zone needs %s and %s", envAPIKey, envTestZone)
	}

	random := make([]byte, 3)
	if _, err := rand.Read(random); err != nil {
		return nil, err
	}
	label := fmt.Sprintf("t-%x", random)

	zoneGuard, guardProxy, err := newGuard(endpoint, label)
	if err != nil {
		return nil, err
	}

	b, err := openTestZone(zoneGuard, guardProxy, apiKey, name)
	if err != nil {
		guardProxy.Close()
		return nil, err
	}

	return b, nil
}

// openTestZone reads the zone called name through the guard and checks that the tests may write in it.
func openTestZone(zoneGuard *guard, guardProxy *proxy, apiKey, name string) (*backend, error) {
	apiClient, err := client.New(apiKey, client.WithEndpoint(guardProxy.api))
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), zoneTimeout)
	defer cancel()

	listed, err := apiClient.Zones.ByName(ctx, name)
	if err != nil {
		return nil, err
	}
	// The guard passes a read of this zone only from here on.
	zoneGuard.zoneID = listed.ID

	zone, err := apiClient.Zones.Get(ctx, listed.ID)
	if err != nil {
		return nil, err
	}
	if err := checkWritable(*zone); err != nil {
		return nil, err
	}

	return &backend{
		zone:   *zone,
		proxy:  guardProxy,
		client: apiClient,
		guard:  zoneGuard,
		label:  zoneGuard.label,
		before: zone.Records,
	}, nil
}

// checkWritable refuses a zone that is not marked as a test zone, and one an earlier run left records in.
func checkWritable(zone models.Zone) error {
	marked := false
	var left []string
	for _, record := range zone.Records {
		if leftover.MatchString(record.Name) || leftover.MatchString(record.Value) {
			left = append(left, fmt.Sprintf("%s %q with the value %q (ID %s)", record.Type, record.Name, record.Value, record.ID))
		}

		marked = marked || (record.Type == models.TypeTXT &&
			normalize.SameName(zone.Name, record.Name, markerName) &&
			normalize.SameValue(models.TypeTXT, record.Value, zone.Name))
	}
	if !marked {
		return fmt.Errorf("the zone %q has no TXT record %s with its name as the value", zone.Name, markerName)
	}
	if len(left) > 0 {
		return fmt.Errorf(
			"the zone holds %d records an earlier run left: %s; delete them in Superspace and run again",
			len(left),
			strings.Join(left, ", "),
		)
	}

	return nil
}

// guardByDefault makes the guard the address of a provider block that names none.
func (b *backend) guardByDefault() error {
	return os.Setenv(envEndpoint, b.proxy.api)
}

// checkUnchanged fails when the zone does not hold the records it held when the run started, each
// with the value it had.
func (b *backend) checkUnchanged(ctx context.Context) error {
	zone, err := b.client.Zones.Get(ctx, b.zone.ID)
	if err != nil {
		return fmt.Errorf("reading the test zone: %w", err)
	}

	now := make(map[string]models.Record, len(zone.Records))
	for _, record := range zone.Records {
		now[record.ID] = record
	}

	var differences []error
	for _, was := range b.before {
		record, there := now[was.ID]
		delete(now, was.ID)
		switch {
		case !there:
			differences = append(differences, fmt.Errorf("the record %s, %s %q, is gone", was.ID, was.Type, was.Name))
		// The whole record, so that a change of any field shows.
		case !reflect.DeepEqual(was, record):
			holds, holdsErr := json.Marshal(record)
			held, heldErr := json.Marshal(was)
			if err := errors.Join(holdsErr, heldErr); err != nil {
				return err
			}
			differences = append(differences, fmt.Errorf("the record %s, %s %q, changed: it holds %s, not %s", was.ID, was.Type, was.Name, holds, held))
		}
	}
	for _, record := range now {
		differences = append(differences, fmt.Errorf("the record %s, %s %q, was left behind", record.ID, record.Type, record.Name))
	}

	return errors.Join(differences...)
}

// isolateEnvironment sets SUPERSPACE_API_URL to deadEndpoint, and unsets SUPERSPACE_API_KEY unless SUPERSPACE_REAL_API is 1.
func isolateEnvironment() {
	// Setting and unsetting fail only for a name that is none.
	_ = os.Setenv(envEndpoint, deadEndpoint)
	if os.Getenv(envRealAPI) != "1" {
		_ = os.Unsetenv(envAPIKey)
	}
}

// backend is where a test's Terraform runs go: a fake of the test's own, or the test zone.
type backend struct {
	// zone is the zone the test reads and writes in.
	zone models.Zone
	// fake is nil against the test zone.
	fake *fakesuperspace.Server
	// proxy is what the provider under test calls: in front of the fake, or the guard.
	proxy *proxy
	// client makes and reads records for a test; against the fake it calls the fake itself.
	client *client.Client
	// guard is nil against the fake.
	guard *guard
	// label is in the name or the value of every record a run in the test zone makes; empty against the fake.
	label string
	// before are the test zone's records when the run started.
	before []models.Record
}

// newBackend returns the test zone in a run there, and a fake of the test's own otherwise. Without
// TF_ACC the test skips.
func newBackend(t *testing.T) *backend {
	t.Helper()

	if testZone != nil {
		return testZone
	}

	return newFake(t)
}

// newFake returns a fake with one zone, example.com, behind a proxy. It skips without TF_ACC, and in
// a run in the test zone.
func newFake(t *testing.T) *backend {
	t.Helper()

	if os.Getenv(resource.EnvTfAcc) == "" {
		t.Skipf("Terraform tests skipped unless env '%s' set", resource.EnvTfAcc)
	}
	if testZone != nil {
		t.Skip("runs against the fake only")
	}

	fake := fakesuperspace.New(t)

	return &backend{
		zone:   fake.SeedZone(zoneName),
		fake:   fake,
		proxy:  newProxy(t, fake.URL),
		client: newClient(t, fakesuperspace.APIKey, fake.URL),
	}
}

// newClient returns a client of the API at address that tries no failed request again.
func newClient(t *testing.T, key, address string) *client.Client {
	t.Helper()

	apiClient, err := client.New(key, client.WithEndpoint(apiOf(t, address)), client.WithMaxRetries(0))
	require.NoError(t, err)

	return apiClient
}

// apiOf returns the address of the API on the server at address.
func apiOf(t *testing.T, address string) string {
	t.Helper()

	endpoint, err := url.JoinPath(address, "api")
	require.NoError(t, err)

	return endpoint
}

// providerBlock returns the provider block with the proxy's address and arguments, one a line. It
// names the fake's key, and none against the test zone, whose key stays in the environment.
func (b *backend) providerBlock(arguments ...string) string {
	lines := []string{fmt.Sprintf("endpoint = %q", b.proxy.api)}
	if b.fake != nil {
		lines = append(lines, fmt.Sprintf("api_key = %q", fakesuperspace.APIKey))
	}
	lines = append(lines, arguments...)

	return fmt.Sprintf("provider \"superspace\" {\n  %s\n}\n", strings.Join(lines, "\n  "))
}

// name returns the name a test gives a record it makes: base, in the test zone under the run's label.
func (b *backend) name(base string) string {
	if b.label == "" {
		return base
	}

	return fmt.Sprintf("%s.%s", base, b.label)
}

// makeRecord creates a record through the backend's client and deletes it when the test ends; one that is gone by then counts as deleted.
func (b *backend) makeRecord(t *testing.T, record models.RecordCreate) models.Record {
	t.Helper()

	made, err := b.client.Records.Create(t.Context(), b.zone.ID, record)
	require.NoError(t, err)

	t.Cleanup(func() {
		// The test's context has ended by the time its cleanups run.
		err := b.client.Records.Delete(context.Background(), b.zone.ID, made.ID)
		if err != nil && !errors.Is(err, client.ErrNotFound) {
			t.Errorf("deleting the record %s: %v", made.ID, err)
		}
	})

	return *made
}

// answerOnce answers the first request that matches with status and an empty body, without passing it on.
func (b *backend) answerOnce(t *testing.T, matches func(*http.Request) bool, status int) {
	t.Helper()
	require.NotNil(t, b.fake, "answerOnce needs a fake")

	b.proxy.once(matches, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
	})
}

// delayOnce passes the first request that matches on to the fake after wait.
func (b *backend) delayOnce(t *testing.T, matches func(*http.Request) bool, wait time.Duration) {
	t.Helper()
	require.NotNil(t, b.fake, "delayOnce needs a fake")

	b.proxy.once(matches, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(wait)
		b.proxy.forward.ServeHTTP(w, r)
	})
}

// answerOnceAfter passes the first request that matches on to the fake, then answers it with status and an empty body.
func (b *backend) answerOnceAfter(t *testing.T, matches func(*http.Request) bool, status int) {
	t.Helper()
	require.NotNil(t, b.fake, "answerOnceAfter needs a fake")

	b.proxy.once(matches, func(w http.ResponseWriter, r *http.Request) {
		b.proxy.carryOut(r)
		w.WriteHeader(status)
	})
}

// rewriteOnce passes the first request that matches on and hands its answer's body to rewrite.
func (b *backend) rewriteOnce(t *testing.T, matches func(*http.Request) bool, rewrite func(body []byte) []byte) {
	t.Helper()
	require.NotNil(t, b.fake, "rewriteOnce needs a fake")

	b.proxy.once(matches, func(w http.ResponseWriter, r *http.Request) {
		b.proxy.rewritten(w, r, rewrite)
	})
}

// requestsSince returns the requests the fake got after the first count of them.
func (b *backend) requestsSince(t *testing.T, count int) []fakesuperspace.Request {
	t.Helper()
	require.NotNil(t, b.fake, "requestsSince needs a fake")

	return b.fake.Requests()[count:]
}

// pathsSince returns the paths of the requests the fake got after the first count of them.
func (b *backend) pathsSince(t *testing.T, count int) []string {
	t.Helper()

	requests := b.requestsSince(t, count)
	paths := make([]string, 0, len(requests))
	for _, request := range requests {
		paths = append(paths, request.Path)
	}

	return paths
}

// zonePath returns the path of the zone with this ID under the API.
func zonePath(zoneID string) string {
	return path.Join("/api/dns_zones", zoneID)
}

// duringPlan is a plan check that runs a check of its own, once the plan is made and before its apply.
type duringPlan func()

func (check duringPlan) CheckPlan(context.Context, plancheck.CheckPlanRequest, *plancheck.CheckPlanResponse) {
	check()
}

// shown matches text in Terraform's output, which breaks a long line at its spaces.
func shown(text string) *regexp.Regexp {
	return regexp.MustCompile(strings.ReplaceAll(regexp.QuoteMeta(text), " ", `\s+`))
}

// factories serve the provider in the tests' own process, and fail t on a warning an apply returns:
// terraform-plugin-testing checks a step's errors, but not its warnings.
func factories(t *testing.T) map[string]func() (tfprotov6.ProviderServer, error) {
	providers, _ := recordWarnings(t)

	return providers
}

// recordWarnings returns factories that record the warnings of plans and the summaries of those of applies,
// and fail the test on an apply's warning whose summary starts with none of allowed.
func recordWarnings(t *testing.T, allowed ...string) (map[string]func() (tfprotov6.ProviderServer, error), *recordedWarnings) {
	recorded := &recordedWarnings{}

	return map[string]func() (tfprotov6.ProviderServer, error){
		"superspace": func() (tfprotov6.ProviderServer, error) {
			server, err := providerserver.NewProtocol6WithError(provider.New("test")())()

			return warningsRecorder{
				ProviderServer: server,
				test:           t,
				allowed:        allowed,
				recorded:       recorded,
			}, err
		},
	}, recorded
}

// recordedWarnings are the summaries of the warnings applies returned, and the warnings of plans.
type recordedWarnings struct {
	// mutex guards summaries and plans, as the provider's calls come in on Terraform's goroutines.
	mutex sync.Mutex
	// summaries are the warnings' summaries, in the order they came.
	summaries []string
	// plans are the warnings of plans, which fail no test by themselves.
	plans []*tfprotov6.Diagnostic
}

// addPlanned records the warnings among a plan's diagnostics.
func (r *recordedWarnings) addPlanned(diagnostics []*tfprotov6.Diagnostic) {
	r.mutex.Lock()
	defer r.mutex.Unlock()

	for _, diagnostic := range diagnostics {
		if diagnostic.Severity == tfprotov6.DiagnosticSeverityWarning {
			r.plans = append(r.plans, diagnostic)
		}
	}
}

// planned returns the warnings plans returned, those of the plan an apply makes included.
func (r *recordedWarnings) planned() []*tfprotov6.Diagnostic {
	r.mutex.Lock()
	defer r.mutex.Unlock()

	return slices.Clone(r.plans)
}

// add records the warnings among diagnostics.
func (r *recordedWarnings) add(diagnostics []*tfprotov6.Diagnostic) {
	r.mutex.Lock()
	defer r.mutex.Unlock()

	for _, diagnostic := range diagnostics {
		if diagnostic.Severity == tfprotov6.DiagnosticSeverityWarning {
			r.summaries = append(r.summaries, diagnostic.Summary)
		}
	}
}

// has reports whether a warning came whose summary starts with start.
func (r *recordedWarnings) has(start string) bool {
	r.mutex.Lock()
	defer r.mutex.Unlock()

	return slices.ContainsFunc(r.summaries, func(summary string) bool {
		return strings.HasPrefix(summary, start)
	})
}

// warningsRecorder is the provider's server, recording the warnings recordWarnings names.
type warningsRecorder struct {
	// ProviderServer is the provider's own server, which answers every call.
	tfprotov6.ProviderServer
	// test is what an apply's warning not allowed fails.
	test interface {
		Errorf(format string, args ...any)
	}
	// allowed are the starts of the summaries of the warnings an apply may return.
	allowed []string
	// recorded is where the warnings go.
	recorded *recordedWarnings
}

func (s warningsRecorder) PlanResourceChange(ctx context.Context, req *tfprotov6.PlanResourceChangeRequest) (*tfprotov6.PlanResourceChangeResponse, error) {
	resp, err := s.ProviderServer.PlanResourceChange(ctx, req)
	if resp != nil {
		s.recorded.addPlanned(resp.Diagnostics)
	}

	return resp, err
}

func (s warningsRecorder) ApplyResourceChange(ctx context.Context, req *tfprotov6.ApplyResourceChangeRequest) (*tfprotov6.ApplyResourceChangeResponse, error) {
	resp, err := s.ProviderServer.ApplyResourceChange(ctx, req)
	if resp != nil {
		s.recorded.add(resp.Diagnostics)
		for _, diagnostic := range resp.Diagnostics {
			allowed := slices.ContainsFunc(s.allowed, func(start string) bool {
				return strings.HasPrefix(diagnostic.Summary, start)
			})
			if diagnostic.Severity == tfprotov6.DiagnosticSeverityWarning && !allowed {
				s.test.Errorf("the apply of %s warned: %s: %s", req.TypeName, diagnostic.Summary, diagnostic.Detail)
			}
		}
	}

	return resp, err
}
