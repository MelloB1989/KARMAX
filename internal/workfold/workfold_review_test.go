package workfold

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
)

// sameMem already holds the fact: Save answers same, and no memory gets the item's tag.
type sameMem struct{ *fakeMem }

func (sameMem) Save(context.Context, memory.MemoryEntry) (memory.Saved, error) {
	return memory.Saved{State: memory.SaveSame, Of: "facts/projects/queue.md"}, nil
}

func TestAlreadyHeldFactFoldsOnce(t *testing.T) {
	r := newRig(t)
	r.f = New(Config{Now: r.c.Now}, r.e, r.j, sameMem{r.mem}, nil)
	it := r.done("e1", "pick the queue")
	r.j.lasts["pick the queue"] = "The team chose a single queue for retries."
	for range 12 {
		r.c.Add(11 * time.Minute)
		if _, err := r.e.Sweep(ctx, work.Sweep{}); err != nil {
			t.Fatal(err)
		}
		r.step()
	}
	if got := r.status(it.ID); got != work.Folded || r.j.calls != 1 {
		t.Errorf("after 2 hours: %s, judged %d times", got, r.j.calls)
	}
}

func (r *rig) again(it work.Item, ev string) {
	r.t.Helper()
	if _, err := r.e.AttachTo(ctx, work.Event{ID: ev, Title: "again", What: "message",
		Arrival: work.Arrival{Chats: []string{work.ChatKey("conv:test:e1")}, Accounts: []string{work.AccountKey("test", "bot")}}}, it.ID, 1); err != nil {
		r.t.Fatal(err)
	}
	by := work.Actor{Kind: work.Orchestrator, Session: "s"}
	if _, err := r.e.Claim(ctx, work.Claim{Item: it.ID, By: by}); err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.e.Finish(ctx, work.Finish{Item: it.ID, By: by, Outcome: "undone"}); err != nil {
		r.t.Fatal(err)
	}
	r.c.Add(11 * time.Minute)
}

// store is a small GitLoom: documents with tags.
type loomDoc struct {
	Path    string   `json:"path"`
	Content string   `json:"content"`
	Tags    []string `json:"tags"`
}

type loom struct {
	mu   sync.Mutex
	docs map[string]loomDoc
	log  []string
}

func (l *loom) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.log = append(l.log, r.Method+" "+r.URL.String())
	w.Header().Set("Content-Type", "application/json")
	q := r.URL.Query()
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v1/memories":
		var b struct{ Memories []loomDoc }
		_ = json.NewDecoder(r.Body).Decode(&b)
		for _, d := range b.Memories {
			l.docs[d.Path] = d
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"written": 1})
	case strings.HasPrefix(r.URL.Path, "/v1/retrieve"):
		var hits []any
		for _, d := range l.docs {
			if !hasAll(d.Tags, q["tags_all"]) {
				continue
			}
			hits = append(hits, map[string]any{"path": d.Path, "content": d.Content, "tags": d.Tags, "score": 0.9})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"memories": hits, "rank": "fused"})
	case strings.HasPrefix(r.URL.Path, "/v1/memories"):
		d, ok := l.docs[q.Get("path")]
		if !ok {
			w.WriteHeader(404)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "not_found"}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"path": d.Path, "content": d.Content, "tags": d.Tags, "updated_at": time.Now().Unix()})
	default:
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok"})
	}
}

func hasAll(tags, want []string) bool {
	for _, w := range want {
		for _, t := range strings.Split(w, ",") {
			if !slices.Contains(tags, t) {
				return false
			}
		}
	}
	return true
}

// updatesQueue says a new fact about the queue updates the held one.
type updatesQueue struct{}

func (updatesQueue) Reconcile(_ context.Context, f memory.MemoryEntry, held []memory.Candidate) (memory.Decision, error) {
	for _, h := range held {
		if strings.Contains(h.Text, "queue") && strings.Contains(f.Content, "queue") {
			return memory.Decision{Verdict: memory.VerdictUpdates, Of: h.ID, P: 1}, nil
		}
	}
	return memory.Decision{Verdict: memory.VerdictNew}, nil
}

// Through the real memory manager: an item whose fact joined a document about
// its subject, done a second time, must not take the document's other facts.
func TestDoneAgainKeepsTheRestOfTheDocument(t *testing.T) {
	l := &loom{docs: map[string]loomDoc{}}
	srv := httptest.NewServer(l)
	t.Cleanup(srv.Close)
	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	f := memory.NewFactory(t.TempDir(), db, zap.NewNop())
	f.UseGitLoom(memory.GitLoomConfig{APIKey: "test-key", BaseURL: srv.URL, Namespace: "ns"})
	f.UseReconciler(updatesQueue{}, memory.ReconcileConfig{})
	m := f.For("test", "ns")
	t.Cleanup(m.Stop)
	r := newRig(t)
	it0 := r.done("e1", "pick the queue")
	src := memory.Source{Channel: Channel, Boundary: it0.Boundary, Audience: it0.Audience, Operator: true}
	for _, s := range []string{"The retries go through one queue.", "Asha runs the retry service.", "The retry limit is five."} {
		if _, err := m.Save(ctx, memory.MemoryEntry{Content: s, Tags: []string{"retries"}, Category: "context", Source: src}); err != nil {
			t.Fatal(err)
		}
	}
	mm := ManagerMemory{M: m, Shown: func(context.Context, string) (bool, error) { return true, nil }}
	r.f = New(Config{Now: r.c.Now}, r.e, r.j, mm, nil)
	r.j.lasts["pick the queue"] = "The retries go through two queues."
	r.c.Add(11 * time.Minute)
	r.step()
	t.Log("after the first fold", r.status(it0.ID), l.docs)
	if r.status(it0.ID) != work.Folded {
		r.c.Add(2 * time.Minute)
		r.step()
	}
	r.j.lasts["pick the queue"] = "The retries go through three queues."
	r.again(it0, "e2")
	r.step()
	var all []string
	for _, d := range l.docs {
		all = append(all, d.Content)
	}
	text := strings.Join(all, "\n")
	for _, s := range []string{"Asha runs the retry service.", "The retry limit is five."} {
		if !strings.Contains(text, s) {
			t.Errorf("lost: %q", s)
		}
	}
}
