package testacc

import (
	"bytes"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/alserda-nl/go-superspace/fakesuperspace"
	"github.com/alserda-nl/go-superspace/models"
)

// proxy stands in front of the fake, and answers in its own way the requests a test asked it to.
type proxy struct {
	*httptest.Server

	// api is the address the provider under test calls: the proxy's, with the API's path.
	api string
	// forward passes a request on to the fake.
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

	p := &proxy{
		forward: &httputil.ReverseProxy{
			Rewrite: func(r *httputil.ProxyRequest) {
				r.SetURL(target)
			},
		},
	}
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
