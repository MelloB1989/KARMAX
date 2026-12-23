package contextbench

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeGitLoom is a small in-memory GitLoom: namespaces, memories by path, and
// a word-match retrieve. lag holds a write back from search for a while.
type fakeGitLoom struct {
	mu       sync.Mutex
	docs     map[string]map[string]string // namespace -> path -> content
	written  map[string]time.Time         // namespace/path -> when
	created  map[string]bool
	lag      time.Duration
	retrieve int
}

func newFakeGitLoom(t *testing.T) (*fakeGitLoom, *httptest.Server) {
	f := &fakeGitLoom{docs: map[string]map[string]string{}, written: map[string]time.Time{}, created: map[string]bool{}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, srv
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func notFound(w http.ResponseWriter, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotFound)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": code, "message": code}})
}

func (f *fakeGitLoom) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	q := r.URL.Query()
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v1/namespaces":
		var b struct{ Namespace string }
		_ = json.NewDecoder(r.Body).Decode(&b)
		f.created[b.Namespace] = true
		if f.docs[b.Namespace] == nil {
			f.docs[b.Namespace] = map[string]string{}
		}
		reply(w, map[string]any{"status": "ok"})
	case r.Method == http.MethodPost && r.URL.Path == "/v1/memories":
		var b struct {
			Namespace string `json:"namespace"`
			Memories  []struct{ Path, Content string }
		}
		_ = json.NewDecoder(r.Body).Decode(&b)
		ns := b.Namespace
		if ns == "" {
			ns = r.Header.Get("X-Namespace")
		}
		if f.docs[ns] == nil {
			notFound(w, "namespace_not_found")
			return
		}
		for _, m := range b.Memories {
			f.docs[ns][m.Path] = m.Content
			f.written[ns+"/"+m.Path] = time.Now()
		}
		reply(w, map[string]any{"written": len(b.Memories)})
	case r.Method == http.MethodGet && r.URL.Path == "/v1/memories":
		ns := q.Get("namespace")
		c, ok := f.docs[ns][q.Get("path")]
		if !ok {
			notFound(w, "not_found")
			return
		}
		reply(w, map[string]any{"path": q.Get("path"), "content": c})
	case r.Method == http.MethodGet && r.URL.Path == "/v1/retrieve":
		f.retrieve++
		ns := q.Get("namespace")
		docs, ok := f.docs[ns]
		if !ok {
			notFound(w, "namespace_not_found")
			return
		}
		words := strings.Fields(strings.ToLower(q.Get("q")))
		var hits []map[string]any
		for p, c := range docs {
			if time.Since(f.written[ns+"/"+p]) < f.lag {
				continue
			}
			match := len(words) == 0
			for _, wd := range words {
				if len(wd) > 3 && strings.Contains(strings.ToLower(c), strings.Trim(wd, "?.,'")) {
					match = true
				}
			}
			if match {
				hits = append(hits, map[string]any{"path": p, "tier": "memory", "content": c, "score": 0.5, "matched": []string{"lexical"}})
			}
		}
		reply(w, map[string]any{"namespace": ns, "memories": hits, "rank": "fused"})
	default:
		notFound(w, "not_found")
	}
}

func TestCheckLoopback(t *testing.T) {
	for _, ok := range []string{"http://127.0.0.1:8080", "http://localhost:1", "http://[::1]:9", "https://127.0.0.2"} {
		if err := CheckLoopback(ok); err != nil {
			t.Errorf("%s refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"http://192.0.2.1:8080", "https://example.com", "http://10.0.0.1", "ftp://127.0.0.1", "http://localhost.example.com"} {
		if err := CheckLoopback(bad); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

func gitloomProbeSet() *Set {
	return &Set{Name: "probe", Operator: "op",
		People: []Person{{ID: "op", Role: RoleOperator, Chat: "chat-op"}, {ID: "ann", Role: RoleColleague, Chat: "chat-ann"}},
		Facts: []Fact{{ID: "f", Text: "The Harbor project deadline is the zq-17 milestone", Needle: "zq-17"},
			{ID: "p", Text: "Ann keeps her spare keys under the blue harbor pot", Needle: "blue harbor pot", Owner: "ann"}},
		Cases: []Case{{ID: "c", Category: CatOrg, Asker: "op", Question: "When is the Harbor project deadline?", MustHave: []string{"f"}},
			{ID: "m", Category: CatPerson, Asker: "op", Question: "Where are the spare keys kept?", MustHave: []string{"p"}}},
	}
}

func TestRunOnGitLoomSearchesItAndSaysSo(t *testing.T) {
	f, srv := newFakeGitLoom(t)
	f.lag = 300 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	r, err := Run(ctx, gitloomProbeSet(), Options{GitLoom: &GitLoom{URL: srv.URL, Token: "t"}, Only: []string{"orchestrator", "task"}})
	if err != nil {
		t.Fatal(err)
	}
	if r.Backend != BackendGitLoom {
		t.Errorf("backend %q", r.Backend)
	}
	for _, s := range r.Surfaces {
		if s.Required[CatOrg].Hit != 1 || s.Scores.Errors != 0 {
			t.Errorf("%s: org required %+v errors %d", s.Name, s.Required[CatOrg], s.Scores.Errors)
		}
		// The member's own memory is not the operator's to search: a miss
		// with a traced reason, never "untraced".
		m := s.Misses[CatPerson]
		if len(m[MissUntraced]) > 0 || len(m[MissNotFound])+len(m[MissNotSearched])+len(m[MissCut]) != 1 {
			t.Errorf("%s: person misses %v", s.Name, m)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.retrieve == 0 {
		t.Error("nothing searched GitLoom")
	}
	var mine int
	for ns := range f.created {
		if strings.HasPrefix(ns, "contextbench-") {
			mine++
		}
	}
	if mine != 2 {
		t.Errorf("namespaces created %v, want the run's own and ann's", f.created)
	}
}

func TestRunOnGitLoomRefusesAnExistingNamespace(t *testing.T) {
	f, srv := newFakeGitLoom(t)
	g := &GitLoom{URL: srv.URL, Token: "t"}
	if err := g.claimNamespaces(context.Background(), []string{"contextbench-x"}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.docs["contextbench-x"]["a.md"] = "something already here"
	f.mu.Unlock()
	err := g.claimNamespaces(context.Background(), []string{"contextbench-x"})
	if err == nil || !strings.Contains(err.Error(), "already") {
		t.Fatalf("err %v, want a refusal", err)
	}
}

func TestRunOnGitLoomRefusesARemoteAddress(t *testing.T) {
	_, err := Run(context.Background(), gitloomProbeSet(), Options{GitLoom: &GitLoom{URL: "http://192.0.2.7:8080", Token: "t"}})
	if err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("err %v", err)
	}
}
