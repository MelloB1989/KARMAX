package contextbench

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
)

// Why a needed fact did not reach the prompt.
const (
	// MissNotFound: the builder searched, and no search returned the fact.
	MissNotFound = "not_found"
	// MissCut: a search returned the fact, and the prompt still lacks it:
	// cut by a budget, a limit or a filter on the way in.
	MissCut = "cut"
	// MissNotSearched: the builder made no search at all.
	MissNotSearched = "not_searched"
	// MissUntraced: the backend's searches cannot be seen (KARMAX's own
	// store answers in-process).
	MissUntraced = "untraced"
)

// MissReasons is every reason, in report order.
var MissReasons = []string{MissNotFound, MissCut, MissNotSearched, MissUntraced}

// Trace is what one build asked of memory and got back. It lives only while
// the build is judged.
type Trace struct {
	// Traced is false when searches could not be seen.
	Traced bool
	// Searches is how many searches with a query were made.
	Searches int
	// returned is every memory text any read returned, normalised.
	returned strings.Builder
}

// Returned reports whether any read returned needle.
func (t *Trace) Returned(needle string) bool {
	return t != nil && strings.Contains(t.returned.String(), normalise(needle))
}

// missReason says why needle is missing from a prompt.
func (t *Trace) missReason(needle string) string {
	switch {
	case t == nil || !t.Traced:
		return MissUntraced
	case t.Returned(needle):
		return MissCut
	case t.Searches == 0:
		return MissNotSearched
	default:
		return MissNotFound
	}
}

// tracer sits between KARMAX and a GitLoom on a loopback address and notes
// every retrieve: whether it carried a query, and the text it returned.
type tracer struct {
	srv *httptest.Server
	mu  sync.Mutex
	cur *Trace
}

// startTracer starts a recording proxy in front of target.
func startTracer(target string) (*tracer, error) {
	u, err := url.Parse(target)
	if err != nil {
		return nil, err
	}
	t := &tracer{}
	p := httputil.NewSingleHostReverseProxy(u)
	base := p.Director
	p.Director = func(r *http.Request) {
		base(r)
		r.Host = u.Host
		// Plain bodies, so the proxy can read what came back.
		r.Header.Del("Accept-Encoding")
	}
	p.ModifyResponse = t.note
	t.srv = httptest.NewServer(p)
	return t, nil
}

// URL is where KARMAX should send its GitLoom calls.
func (t *tracer) URL() string { return t.srv.URL }

func (t *tracer) Close() { t.srv.Close() }

// start begins a new trace; finish ends it and returns it.
func (t *tracer) start() {
	t.mu.Lock()
	t.cur = &Trace{Traced: true}
	t.mu.Unlock()
}

func (t *tracer) finish() *Trace {
	t.mu.Lock()
	defer t.mu.Unlock()
	cur := t.cur
	t.cur = nil
	return cur
}

func (t *tracer) note(resp *http.Response) error {
	r := resp.Request
	if r.Method != http.MethodGet || r.URL.Path != "/v1/retrieve" {
		return nil
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(body))
	if err != nil {
		return err
	}
	var out struct {
		Memories []struct {
			Content string `json:"content"`
			Snippet string `json:"snippet"`
		} `json:"memories"`
	}
	_ = json.Unmarshal(body, &out)
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.cur == nil {
		return nil
	}
	if strings.TrimSpace(r.URL.Query().Get("q")) != "" {
		t.cur.Searches++
	}
	for _, m := range out.Memories {
		t.cur.returned.WriteString(normalise(m.Content + " " + m.Snippet))
		t.cur.returned.WriteString("\n")
	}
	return nil
}
