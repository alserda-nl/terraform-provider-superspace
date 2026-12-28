package testacc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/alserda-nl/go-superspace/fakesuperspace"
	"github.com/alserda-nl/go-superspace/models"
)

// proxy stands in front of the fake, or of the guard in a run in the test zone, and answers in its own way the requests a test asked it to.
type proxy struct {
	*httptest.Server

	// api is the address the provider under test calls: the proxy's, with the API's path.
	api string
	// forward passes a request on to the fake or to the guard.
	forward http.Handler

	// mutex guards asked.
	mutex sync.Mutex
	asked []askedAnswer
}

// askedAnswer is how a test wants the first request that matches answered.
type askedAnswer struct {
	matches func(*http.Request) bool
	answer  http.HandlerFunc
}

// newProxy starts a proxy in front of the API at address, and fails t for an answer no request took.
func newProxy(t *testing.T, address string) *proxy {
	t.Helper()

	target, err := url.Parse(address)
	require.NoError(t, err)

	p := &proxy{forward: forwardTo(target)}
	p.Server = httptest.NewServer(p)
	p.api = apiOf(t, p.URL)
	t.Cleanup(func() {
		p.Close()

		p.mutex.Lock()
		defer p.mutex.Unlock()

		if !t.Failed() && !t.Skipped() {
			assert.Empty(t, p.asked, "answers asked of the proxy that no request took")
		}
	})

	return p
}

// forwardTo passes a request on to the server at target, its path after target's.
func forwardTo(target *url.URL) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
		},
	}
}

func (p *proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if answer := p.take(r); answer != nil {
		answer(w, r)
		return
	}

	p.forward.ServeHTTP(w, r)
}

// once has the proxy answer the first request that matches with answer.
func (p *proxy) once(matches func(*http.Request) bool, answer http.HandlerFunc) {
	p.mutex.Lock()
	defer p.mutex.Unlock()

	p.asked = append(p.asked, askedAnswer{matches: matches, answer: answer})
}

// take returns and forgets the answer asked for r, nil when there is none.
func (p *proxy) take(r *http.Request) http.HandlerFunc {
	p.mutex.Lock()
	defer p.mutex.Unlock()

	i := slices.IndexFunc(p.asked, func(a askedAnswer) bool {
		return a.matches(r)
	})
	if i < 0 {
		return nil
	}

	answer := p.asked[i].answer
	p.asked = slices.Delete(p.asked, i, i+1)

	return answer
}

// carryOut passes r on and returns the fake's answer without sending it.
func (p *proxy) carryOut(r *http.Request) *httptest.ResponseRecorder {
	answer := httptest.NewRecorder()
	p.forward.ServeHTTP(answer, r)

	return answer
}

// rewritten passes r on and sends the fake's answer with its body as rewrite returns it.
func (p *proxy) rewritten(w http.ResponseWriter, r *http.Request, rewrite func(body []byte) []byte) {
	answer := p.carryOut(r)

	maps.Copy(w.Header(), answer.Header())
	// The rewritten body may have another length.
	w.Header().Del("Content-Length")
	w.WriteHeader(answer.Code)
	_, _ = w.Write(rewrite(answer.Body.Bytes()))
}

// guard is what stands between a run in the test zone and the API: it sends on the zone list, the
// reads of the test zone and the writes that are the run's own.
type guard struct {
	// zoneID is the test zone's, empty until the zone list has been read.
	zoneID string
	// label is in the name or the value of every record the run may create.
	label string
	// forward passes a request on to the API.
	forward http.Handler

	// mutex guards created and refused.
	mutex sync.Mutex
	// created are the IDs of the records the run made, the only ones it may change or delete.
	created []string
	refused []string
}

// newGuard starts the proxy whose every request goes through a guard of the API at endpoint.
func newGuard(endpoint, label string) (*guard, *proxy, error) {
	target, err := url.Parse(endpoint)
	if err != nil {
		return nil, nil, err
	}

	g := &guard{label: label}
	forward := forwardTo(target)
	forward.Rewrite = func(r *httputil.ProxyRequest) {
		r.SetURL(target)
		// The transport then asks for compression itself, and noteCreate reads a plain body.
		r.Out.Header.Del("Accept-Encoding")
	}
	forward.ModifyResponse = g.noteCreate
	g.forward = forward
	p := &proxy{forward: http.StripPrefix("/api", g)}
	p.Server = httptest.NewServer(p)
	p.api, err = url.JoinPath(p.URL, "api")
	if err != nil {
		p.Close()
		return nil, nil, err
	}

	return g, p, nil
}

func (g *guard) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if rule := g.broken(r); rule != "" {
		refusal := fmt.Sprintf("the tests' guard refused %s %s: %s", r.Method, r.URL.Path, rule)

		g.mutex.Lock()
		g.refused = append(g.refused, refusal)
		g.mutex.Unlock()

		http.Error(w, refusal, http.StatusForbidden)
		return
	}

	g.forward.ServeHTTP(w, r)
}

// broken returns the rule r breaks, empty when it may be sent on. r's path is the one under the API's.
func (g *guard) broken(r *http.Request) string {
	// An encoded character could spell a path the rules below read in another way than the API.
	if strings.Contains(r.URL.EscapedPath(), "%") {
		return "a path with encoded characters is not sent on"
	}

	reads := r.Method == http.MethodGet
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if reads && len(parts) == 1 && parts[0] == "dns_zones" {
		return ""
	}
	if len(parts) < 2 || parts[0] != "dns_zones" || g.zoneID == "" || parts[1] != g.zoneID {
		return "only the test zone is read and written"
	}

	rest := strings.Join(parts[2:], "/")
	recordID, oneRecord := strings.CutPrefix(rest, "records/")
	oneRecord = oneRecord && recordID != "" && !strings.Contains(recordID, "/")
	switch {
	case reads && (rest == "" || oneRecord):
		return ""
	case r.Method == http.MethodPost && rest == "records":
		return g.brokenByCreate(r)
	case oneRecord && (r.Method == http.MethodPatch || r.Method == http.MethodDelete):
		if !g.made(recordID) {
			return "only a record this run created is changed or deleted"
		}

		return ""
	}

	return "not a request the tests make"
}

// made reports whether the run made the record with this ID.
func (g *guard) made(recordID string) bool {
	g.mutex.Lock()
	defer g.mutex.Unlock()

	return slices.Contains(g.created, recordID)
}

// noteCreate notes the ID of the record a create made, and leaves the answer's body whole.
func (g *guard) noteCreate(response *http.Response) error {
	succeeded := response.StatusCode >= http.StatusOK && response.StatusCode < http.StatusMultipleChoices
	if response.Request.Method != http.MethodPost || !succeeded {
		return nil
	}

	body, err := io.ReadAll(response.Body)
	if err != nil {
		return err
	}
	response.Body = io.NopCloser(bytes.NewReader(body))

	var answer struct {
		Record models.Record `json:"dns_record"`
	}
	// An answer that is no record notes nothing, and the record stays one the run may not touch.
	if err := json.Unmarshal(body, &answer); err != nil || answer.Record.ID == "" {
		return nil
	}

	g.mutex.Lock()
	defer g.mutex.Unlock()

	g.created = append(g.created, answer.Record.ID)

	return nil
}

// brokenByCreate reads a create's body, which it leaves whole on r.
func (g *guard) brokenByCreate(r *http.Request) string {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return "a create whose body cannot be read is not sent on"
	}
	r.Body = io.NopCloser(bytes.NewReader(body))

	var create struct {
		Record models.RecordCreate `json:"dns_record"`
	}
	if err := json.Unmarshal(body, &create); err != nil {
		return "a create whose body is no record is not sent on"
	}

	labelled := func(text string) bool {
		return strings.Contains(strings.ToLower(text), g.label)
	}
	if !labelled(create.Record.Name) && !labelled(create.Record.Value) {
		return fmt.Sprintf(
			"the create of %s %q lacks the run's label %s in its name and its value",
			create.Record.Type,
			create.Record.Name,
			g.label,
		)
	}

	return ""
}

// refusals returns what the guard refused.
func (g *guard) refusals() []string {
	g.mutex.Lock()
	defer g.mutex.Unlock()

	return slices.Clone(g.refused)
}

func TestProxy_AnswersTheRequestATestAskedFor(t *testing.T) {
	b := newFake(t)
	throughProxy := newClient(t, fakesuperspace.APIKey, b.proxy.URL)
	kept := b.makeRecord(t, models.RecordCreate{
		Type:  models.TypeA,
		Name:  b.name("kept"),
		Value: "192.0.2.1",
	})
	isPost := func(r *http.Request) bool {
		return r.Method == http.MethodPost
	}
	isGet := func(r *http.Request) bool {
		return r.Method == http.MethodGet
	}
	count := len(b.fake.Requests())

	b.answerOnce(t, isGet, http.StatusInternalServerError)
	_, err := throughProxy.Zones.Get(t.Context(), b.zone.ID)

	require.Error(t, err)
	assert.Empty(t, b.requestsSince(t, count), "answerOnce passes nothing on")

	b.answerOnceAfter(t, isPost, http.StatusInternalServerError)
	_, err = throughProxy.Records.Create(t.Context(), b.zone.ID, models.RecordCreate{
		Type:  models.TypeA,
		Name:  b.name("stored"),
		Value: "192.0.2.2",
	})

	require.Error(t, err)
	assert.Len(t, b.requestsSince(t, count), 1, "answerOnceAfter passes the request on")

	b.rewriteOnce(t, isGet, func(body []byte) []byte {
		return bytes.ReplaceAll(body, []byte(kept.Value), []byte("198.51.100.1"))
	})
	rewritten, err := throughProxy.Zones.Get(t.Context(), b.zone.ID)
	require.NoError(t, err)
	untouched, err := throughProxy.Zones.Get(t.Context(), b.zone.ID)
	require.NoError(t, err)

	require.Len(t, rewritten.Records, 2)
	assert.Equal(t, "198.51.100.1", rewritten.Records[0].Value)
	require.Len(t, untouched.Records, 2)
	assert.Equal(t, kept.Value, untouched.Records[0].Value)

	require.NoError(t, b.client.Records.Delete(t.Context(), b.zone.ID, untouched.Records[1].ID))
}
