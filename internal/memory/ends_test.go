package memory

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// endStore keeps documents and ends them as GitLoom does: a TTL counts from
// the day the memory is about, and only without one from the write, and a
// write that leaves the TTL or the day out keeps the stored one.
type endStore struct {
	mu   sync.Mutex
	down bool // takes no change
	docs map[string]endDoc
	ttls []string // as sent
	log  []string // paths written, and "-" and those removed, in order
}

type endDoc struct {
	content   string
	from, end time.Time

	Tags, Cues, Related []string
	Confidence          float64
}

func (s *endStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.down && r.Method != http.MethodGet && r.URL.Path == "/v1/memories" {
		w.WriteHeader(http.StatusServiceUnavailable)
		writeJSON(w, map[string]any{"error": map[string]any{"code": "down", "message": "down"}})
		return
	}
	reply := func(p string, d endDoc) map[string]any {
		out := map[string]any{"path": p, "content": d.content, "updated_at": time.Now().Unix(), "occurred_at": d.from.Unix(), "score": 0.5,
			"user_tags": d.Tags, "cues": d.Cues, "related": d.Related, "confidence": d.Confidence}
		if !d.end.IsZero() {
			out["expires_at"] = d.end.Unix()
		}
		return out
	}
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v1/memories":
		var b struct {
			Memories []struct {
				Path, Content, TTL  string
				OccurredAt          int64 `json:"occurred_at"`
				Tags, Cues, Related []string
				Confidence          float64
			}
		}
		_ = decodeJSON(r, &b)
		for _, m := range b.Memories {
			had, there := s.docs[m.Path]
			d := endDoc{content: m.Content, from: time.Now(), Tags: m.Tags, Cues: m.Cues, Related: m.Related, Confidence: m.Confidence}
			switch {
			case m.OccurredAt != 0:
				d.from = time.Unix(m.OccurredAt, 0)
			case there:
				d.from = had.from
			}
			d.end = ttlExpiry(m.TTL, d.from)
			if m.TTL == "" && there && !had.end.IsZero() {
				d.end = d.from.Add(had.end.Sub(had.from))
			}
			s.docs[m.Path] = d
			s.ttls, s.log = append(s.ttls, m.TTL), append(s.log, m.Path)
		}
		writeJSON(w, map[string]any{"written": len(b.Memories)})
	case r.Method == http.MethodDelete:
		for _, p := range strings.Split(r.URL.Query().Get("path"), ",") {
			delete(s.docs, p)
			s.log = append(s.log, "-"+p)
		}
		writeJSON(w, map[string]any{"status": "accepted"})
	case strings.HasPrefix(r.URL.Path, "/v1/memories"):
		p := r.URL.Query().Get("path")
		d, ok := s.docs[p]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			writeJSON(w, map[string]any{"error": map[string]any{"code": "not_found", "message": "none"}})
			return
		}
		writeJSON(w, reply(p, d))
	case strings.HasPrefix(r.URL.Path, "/v1/retrieve"):
		hits := []any{}
		for p, d := range s.docs {
			if (d.end.IsZero() || d.end.After(time.Now())) && matchScore(r.URL.Query().Get("q"), d.content) > 0 {
				hits = append(hits, reply(p, d))
			}
		}
		writeJSON(w, map[string]any{"memories": hits, "rank": "fused"})
	default:
		writeJSON(w, map[string]any{"status": "ok", "memories": []any{}})
	}
}

// With nothing set a memory with an end is sent as it always was, in whole
// days from now. With KARMAX_MEMORY_RECONCILE or KARMAX_MEMORY_CAPTURE it ends
// when it was told to, whatever day it is about, and stays so however often it is written again;
// and so does one from before the switch.
func TestWhenAMemoryEnds(t *testing.T) {
	for _, outbox := range []string{"", "1"} {
		for _, on := range []string{"", "RECONCILE", "CAPTURE"} {
			t.Run(fmt.Sprintf("outbox=%s/%s", outbox, on), func(t *testing.T) {
				t.Setenv("KARMAX_MEMORY_OUTBOX", outbox)
				if on != "" {
					t.Setenv("KARMAX_MEMORY_"+on, "1")
				}
				st := &endStore{docs: map[string]endDoc{}}
				srv := httptest.NewServer(st)
				t.Cleanup(srv.Close)
				db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { db.Close() })
				f := NewFactory(t.TempDir(), db, zap.NewNop())
				t.Cleanup(f.StopAll)
				f.UseGitLoom(GitLoomConfig{APIKey: "k", BaseURL: srv.URL, Namespace: "ns", PrimaryLocal: "agent"})
				m := f.For("agent", "agent")

				now := time.Now().Truncate(time.Second)
				end := now.Add(10*24*time.Hour + 5*time.Hour)
				const legacy = "11d"
				write := func(subject, text string, at time.Time, ends *time.Time) (string, endDoc, string) {
					t.Helper()
					e := MemoryEntry{Content: text, Category: "task", Tags: []string{subject}, OccurredAt: at, ExpiresAt: ends, Source: Internal("test")}
					if err := m.Write(e); err != nil {
						t.Fatal(err)
					}
					if err := f.FlushOutbox(context.Background()); err != nil {
						t.Fatal(err)
					}
					path := PathFor(e, nil)
					for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
						st.mu.Lock()
						d, ttl := st.docs[path], ""
						if n := len(st.ttls); n > 0 {
							ttl = st.ttls[n-1]
						}
						st.mu.Unlock()
						if strings.Contains(d.content, text) {
							return path, d, ttl
						}
						if time.Now().After(deadline) {
							t.Fatalf("%q was not written: %q", text, d.content)
						}
					}
				}
				check := func(what string, d endDoc, ttl string) {
					t.Helper()
					if on == "" {
						if ttl != legacy {
							t.Errorf("%s: sent %q, want %q as ever", what, ttl, legacy)
						}
						return
					}
					if off := d.end.Sub(end).Abs(); off > 3*time.Second {
						t.Errorf("%s: ends %v, %v off (sent %q)", what, d.end, off, ttl)
					}
				}
				// In one month, so that later facts come into the same document.
				month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
				for name, at := range map[string]time.Time{"past": now.AddDate(0, 0, -40), "now": now, "to come": now.AddDate(0, 0, 5)} {
					_, d, ttl := write("new-"+strings.ReplaceAll(name, " ", "-"), "Renew the domain.", at, &end)
					check(name, d, ttl)
				}
				_, d, ttl := write("again", "Renew the domain.", month, &end)
				check("first", d, ttl)
				for i := range 5 {
					_, d, ttl = write("again", fmt.Sprintf("Step %d is done.", i), month.Add(time.Duration(i*7)*time.Hour), nil)
					if on != "" {
						check(fmt.Sprintf("written again %d times", i+1), d, ttl)
					}
				}
				// One that KARMAX did not write, from before the switch.
				old := PathFor(MemoryEntry{Content: "x", Category: "task", Tags: []string{"old"}, OccurredAt: month}, nil)
				st.mu.Lock()
				st.docs[old] = endDoc{content: "Move the office.", from: month, end: end}
				st.mu.Unlock()
				if _, d, ttl = write("old", "The lease is signed.", month.Add(time.Hour), nil); !strings.Contains(d.content, "Move the office.") {
					t.Fatalf("the document was replaced: %q", d.content)
				}
				check("from before the switch", d, ttl)
			})
		}
	}
}
