package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// endingLoom ends documents by GitLoom's rule: a ttl is refused outside
// incidents/, it is counted from occurred_at (from the write without one),
// and what ends is the document with everything in it.
type endingLoom struct {
	mu      sync.Mutex
	docs    map[string]endingDoc
	refused int
}

type endingDoc struct {
	content string
	from    time.Time
	lasts   time.Duration // 0: for good
}

func (d endingDoc) end() time.Time { return d.from.Add(d.lasts) }

func (l *endingLoom) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	reply := func(status int, v any) { w.WriteHeader(status); _ = json.NewEncoder(w).Encode(v) }
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v1/memories":
		var b struct {
			Memories []struct {
				Path, Content, TTL string
				OccurredAt         int64 `json:"occurred_at"`
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
			reply(http.StatusBadRequest, map[string]any{"error": map[string]any{"code": "bad_request", "message": err.Error()}})
			return
		}
		for _, m := range b.Memories {
			d := endingDoc{content: m.Content, from: time.Now()}
			if m.OccurredAt != 0 {
				d.from = time.Unix(m.OccurredAt, 0)
			}
			if m.TTL != "" {
				days, rest, _ := strings.Cut(m.TTL, "d")
				n, err := strconv.Atoi(days)
				if err == nil && rest != "" {
					d.lasts, err = time.ParseDuration(rest)
				}
				if d.lasts += time.Duration(n) * 24 * time.Hour; err != nil || !strings.HasPrefix(m.Path, "incidents/") {
					l.refused++
					reply(http.StatusBadRequest, map[string]any{"error": map[string]any{"code": "invalid_ttl", "message": "ttl is only valid on the incidents tier"}})
					return
				}
			}
			l.docs[m.Path] = d
		}
		reply(http.StatusOK, map[string]any{"written": len(b.Memories)})
	case strings.HasPrefix(r.URL.Path, "/v1/memories"):
		p := r.URL.Query().Get("path")
		d, ok := l.docs[p]
		if !ok {
			reply(http.StatusNotFound, map[string]any{"error": map[string]any{"code": "not_found", "message": "none"}})
			return
		}
		out := map[string]any{"path": p, "content": d.content, "updated_at": time.Now().Unix(), "occurred_at": d.from.Unix()}
		if d.lasts > 0 {
			out["expires_at"] = d.end().Unix()
		}
		reply(http.StatusOK, out)
	default:
		reply(http.StatusOK, map[string]any{"status": "ok", "memories": []any{}})
	}
}

// at is everything the store still says at a time.
func (l *endingLoom) at(when time.Time) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var b strings.Builder
	for _, d := range l.docs {
		if d.lasts == 0 || when.Before(d.end()) {
			b.WriteString(d.content + "\n")
		}
	}
	return b.String()
}

// What memory.ingest is told to keep for some days is kept that long and then
// ends, whatever its category, however long ago it happened, and without
// taking along what else is known of its subject.
func TestIngestEndsWhereTheStoreEndsIt(t *testing.T) {
	for _, outbox := range []string{"", "1"} {
		t.Run("outbox="+outbox, func(t *testing.T) {
			t.Setenv("KARMAX_MEMORY_OUTBOX", outbox)
			t.Setenv("KARMAX_MEMORY_RECONCILE", "1")
			l := &endingLoom{docs: map[string]endingDoc{}}
			srv := httptest.NewServer(l)
			t.Cleanup(srv.Close)
			db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { db.Close() })
			f := memory.NewFactory(t.TempDir(), db, zap.NewNop())
			t.Cleanup(f.StopAll)
			f.UseGitLoom(memory.GitLoomConfig{APIKey: "k", BaseURL: srv.URL, Namespace: "ns", PrimaryLocal: "agent"})
			tool := &MemoryIngestTool{Store: db, MemoryMgr: f.For("agent", "agent"), AgentID: "agent"}
			ctx := memory.WithSource(context.Background(), memory.Internal("test"))
			now := time.Now()
			for _, in := range []map[string]any{
				{"content": "Kestrel is the billing service.", "category": "context", "tags": "kestrel"},
				{"content": "Kestrel needs a new certificate.", "category": "task", "tags": "kestrel"},
				{"content": "Kestrel is frozen this week.", "category": "context", "tags": "kestrel", "ttl_days": 5},
				{"content": "Deploys of Kestrel need a second reader.", "category": "decision", "tags": "kestrel", "ttl_days": 20},
				{"content": "Asha stands in for the Kestrel owner.", "category": "relationship", "tags": "kestrel", "ttl_days": 5,
					"occurred_at": now.AddDate(0, 0, -40).Format("2006-01-02")},
				{"content": "Renew the Kestrel domain.", "category": "task", "tags": "kestrel", "ttl_days": 5},
			} {
				res, err := tool.Execute(ctx, in)
				if out := fmt.Sprint(res.Output); err != nil || res.IsError || strings.Contains(out, "NOT kept") {
					t.Fatalf("%v: %v %v %q", in["content"], err, res.Error, out)
				}
			}
			if err := f.FlushOutbox(context.Background()); err != nil {
				t.Fatal(err)
			}
			if l.refused > 0 {
				t.Errorf("the store refused %d writes", l.refused)
			}
			for when, says := range map[time.Time][6]bool{
				now.AddDate(0, 0, 5).Add(-time.Minute):  {true, true, true, true, true, true},
				now.AddDate(0, 0, 8):                    {true, true, false, true, false, false},
				now.AddDate(0, 0, 20).Add(-time.Minute): {true, true, false, true, false, false},
				now.AddDate(0, 0, 23):                   {true, true, false, false, false, false},
			} {
				text := l.at(when)
				for i, words := range []string{"billing service", "new certificate", "frozen", "second reader", "stands in", "domain"} {
					if strings.Contains(text, words) != says[i] {
						t.Errorf("after %.0f days %q is there: %v, want %v", when.Sub(now).Hours()/24, words, !says[i], says[i])
					}
				}
			}
		})
	}
}
