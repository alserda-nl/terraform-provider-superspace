// Package testacc runs Terraform against the provider and a fake Superspace of each test's own.
package testacc

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path"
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
	"github.com/alserda-nl/terraform-provider-superspace/internal/provider"
)

// The environment variables the tests read or take away.
const (
	envAPIKey   = "SUPERSPACE_API_KEY"
	envEndpoint = "SUPERSPACE_API_URL"
	envRealAPI  = "SUPERSPACE_REAL_API"
)

// zoneName is the zone a fake's backend seeds.
const zoneName = "example.com"

// deadEndpoint is where a provider block without an endpoint goes in a test: nothing listens there.
const deadEndpoint = "http://127.0.0.1:1/api"

func TestMain(m *testing.M) {
	isolateEnvironment()
	os.Exit(m.Run())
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
	// proxy is what the provider under test calls: in front of the fake.
	proxy *proxy
	// client makes and reads records for a test; against the fake it calls the fake itself.
	client *client.Client
}

// newBackend returns a fake of the test's own. Without TF_ACC the test skips.
func newBackend(t *testing.T) *backend {
	t.Helper()

	return newFake(t)
}

// newFake returns a fake with one zone, example.com, behind a proxy. Without TF_ACC the test skips.
func newFake(t *testing.T) *backend {
	t.Helper()

	if os.Getenv(resource.EnvTfAcc) == "" {
		t.Skipf("Terraform tests skipped unless env '%s' set", resource.EnvTfAcc)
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

// providerBlock returns the provider block with the proxy's address, the fake's key and arguments, one a line.
func (b *backend) providerBlock(arguments ...string) string {
	lines := append(
		[]string{
			fmt.Sprintf("endpoint = %q", b.proxy.api),
			fmt.Sprintf("api_key = %q", fakesuperspace.APIKey),
		},
		arguments...,
	)

	return fmt.Sprintf("provider \"superspace\" {\n  %s\n}\n", strings.Join(lines, "\n  "))
}

// name returns the name a test gives a record it makes: base as given.
func (b *backend) name(base string) string {
	return base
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
