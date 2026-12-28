package chatmemory

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
)

// linkedStore is a GitLoom of which every hit but the salary itself quotes the
// document that holds the salary, as the store does for a related memory.
type linkedStore struct {
	mu       sync.Mutex
	files    map[string]string
	order    []string
	delay    time.Duration
	searches int
	loads    int
}

func (s *linkedStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	time.Sleep(s.delay)
	s.mu.Lock()
	defer s.mu.Unlock()
	say := func(v any) { w.Header().Set("Content-Type", "application/json"); _ = json.NewEncoder(w).Encode(v) }
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v1/namespaces":
		say(map[string]any{"status": "ok"})
	case r.Method == http.MethodPost && r.URL.Path == "/v1/memories":
		var body struct {
			Memories []struct{ Path, Content string } `json:"memories"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		for _, m := range body.Memories {
			if s.files[m.Path] == "" {
				s.order = append(s.order, m.Path)
			}
			s.files[m.Path] = m.Content
		}
		say(map[string]any{"written": len(body.Memories)})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/retrieve"):
		s.searches++
		var hits, quote []map[string]any
		for _, p := range s.order {
			if strings.Contains(s.files[p], "90k") {
				quote = append(quote, map[string]any{"path": p, "label": "about", "snippet": s.files[p]})
			}
		}
		n := 1000
		_ = json.Unmarshal([]byte(r.URL.Query().Get("limit")), &n)
		for _, p := range s.order {
			if len(hits) == n {
				break
			}
			h := map[string]any{"path": p, "content": s.files[p], "score": 0.9}
			if !strings.Contains(s.files[p], "90k") {
				h["related"] = quote
			}
			hits = append(hits, h)
		}
		say(map[string]any{"memories": hits, "rank": "fused"})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/memories"):
		s.loads++
		p := r.URL.Query().Get("path")
		if c, ok := s.files[p]; ok {
			say(map[string]any{"path": p, "content": c})
			return
		}
		w.WriteHeader(http.StatusNotFound)
		say(map[string]any{"error": map[string]any{"code": "not_found", "message": "no memory"}})
	default:
		http.NotFound(w, r)
	}
}

func linkedMemory(t *testing.T) (*linkedStore, *memory.ManagerFactory, *memory.Manager, *Syncer) {
	t.Helper()
	st := &linkedStore{files: map[string]string{}}
	srv := httptest.NewServer(st)
	t.Cleanup(srv.Close)
	f, m, s := realMemory(t)
	f.UseGitLoom(memory.GitLoomConfig{APIKey: "k", BaseURL: srv.URL, Namespace: "a", Timeout: 5 * time.Second})
	return st, f, m, s
}

func keepAbout(t *testing.T, m *memory.Manager, subject, text string, src memory.Source) {
	t.Helper()
	if err := m.Write(memory.MemoryEntry{Content: text, Tags: []string{subject}, Category: "context", Source: src}); err != nil {
		t.Fatal(err)
	}
}

// GitLoom answers a memory together with lines of the memories it is related to
// ("↳ about: …"). Those are other notes, each with a source of its own: what a
// direct chat said, or nobody knows who, must not be shown to a group's
// extraction beside the group's own note.
func TestReview18ANoteQuotedBesideAGroupsOwnIsNotShownToItsExtraction(t *testing.T) {
	for from, src := range map[string]memory.Source{
		"a direct chat":    memory.ChatSource("slack", "work", "D1", "U1", "m", time.Now()),
		"nobody knows who": {Audience: memory.AudienceOperator},
	} {
		for name, scopes := range map[string]memory.Scoping{"off": memory.ScopesOff, "shadow": memory.ScopesShadow, "on": memory.ScopesOn} {
			t.Run(from+", scopes "+name, func(t *testing.T) {
				_, f, m, s := linkedMemory(t)
				f.UseScopes(scopes)
				group := review17Group()
				keepAbout(t, m, "offsite", "Priya plans the offsite in May.", group)
				keepAbout(t, m, "salary", paid, src)
				shown := s.recall(context.Background(), Chat{ID: "1@g.us", IsGroup: true}, []string{"Priya"}, group)
				if len(shown) != 1 || !strings.Contains(shown[0].Entry.Content, "offsite in May") {
					t.Fatalf("the group's own note is not what is shown: %+v", shown)
				}
				if strings.Contains(shown[0].Entry.Content, "90k") {
					t.Errorf("the extraction is shown %q", shown[0].Entry.Content)
				}
				// What it says of that in other words is then the group's own.
				if !strings.Contains(shown[0].Entry.Content, "90k") {
					return
				}
				var res Result
				s.apply(context.Background(), []op{{Op: "add", Fact: "Salary of our new hire: ninety thousand a year.", Subject: "hire"}}, shown, group, &res)
				if got := told(t, f, m, group); strings.Contains(got, "ninety thousand") {
					t.Errorf("once scopes are on, the group is told %q", got)
				}
			})
		}
	}
}

// Each note looked at is read from the store by itself. When the store finds
// notes but does not hand them out, each of up to 96 waits for its time-out, one
// after the other, and the end of the batch's own time does not stop that.
func TestReview18AStoreThatHandsOutNothingDoesNotHoldABatch(t *testing.T) {
	st := &linkedStore{files: map[string]string{}}
	stuck := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if stuck && r.Method == http.MethodGet && !strings.HasPrefix(r.URL.Path, "/v1/retrieve") {
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
			return
		}
		st.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	f, m, s := realMemory(t)
	const wait = 100 * time.Millisecond
	f.UseGitLoom(memory.GitLoomConfig{APIKey: "k", BaseURL: srv.URL, Namespace: "a", Timeout: wait})
	group := review17Group()
	for i := range 120 {
		keepAbout(t, m, fmt.Sprintf("s%d", i), fmt.Sprintf("Priya offsite %d.", i), group)
	}
	stuck = true
	ctx, cancel := context.WithTimeout(context.Background(), 5*wait)
	defer cancel()
	at := time.Now()
	s.recall(ctx, Chat{ID: "1@g.us", IsGroup: true}, []string{"Priya offsite"}, group)
	if took := time.Since(at); took > 20*wait {
		t.Errorf("a batch with %s left waited %s for its memory, %.0f time-outs of the store", 5*wait, took.Round(wait), float64(took)/float64(wait))
	}
}
