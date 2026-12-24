package builtin

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work/worktest"
	"github.com/MelloB1989/karmax/pkg/connectorkit"
	"go.uber.org/zap"
)

type writesRig struct {
	f      *memory.ManagerFactory
	m      *memory.Manager
	db     *store.Store
	ingest *MemoryIngestTool
	forget *MemoryForgetTool
}

// writesOn is the memory tools over the local store, or over a GitLoom that
// accepts every write and holds nothing yet.
func writesOn(t *testing.T, remote bool) writesRig {
	t.Helper()
	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	f := memory.NewFactory(t.TempDir(), db, zap.NewNop())
	t.Cleanup(f.StopAll)
	if remote {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/memories") {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"none"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"written":1,"memories":[]}`))
		}))
		t.Cleanup(srv.Close)
		f.UseGitLoom(memory.GitLoomConfig{APIKey: "k", BaseURL: srv.URL, Namespace: "ns", PrimaryLocal: "agent"})
	}
	m := f.For("agent", "agent")
	return writesRig{f: f, m: m, db: db, ingest: &MemoryIngestTool{Store: db, MemoryMgr: m, AgentID: "agent"},
		forget: &MemoryForgetTool{Store: db, MemoryMgr: m, AgentID: "agent"}}
}

func (r writesRig) save(t *testing.T, ctx context.Context, in map[string]any) string {
	t.Helper()
	res, err := r.ingest.Execute(ctx, in)
	if err != nil || res.IsError {
		t.Fatalf("%v %v", err, res.Error)
	}
	return fmt.Sprint(res.Output)
}

func TestIngestSaysWhetherTheExpiryWasKept(t *testing.T) {
	in := func(category string) map[string]any {
		return map[string]any{"content": "Kestrel is frozen this week.", "category": category, "ttl_days": 5}
	}
	for name, c := range map[string]struct {
		remote   bool
		category string
		kept     bool
	}{
		"local":              {false, "context", true},
		"remote":             {true, "context", false},
		"remote, but a task": {true, "task", true},
	} {
		out := writesOn(t, c.remote).save(t, context.Background(), in(c.category))
		if kept := strings.Contains(out, "(expires "); kept != c.kept || strings.Contains(out, "NOT kept") == c.kept {
			t.Errorf("%s: %q", name, out)
		}
	}
}

func TestIngestWithAnExpiryIsANoteWhenNotesAreOn(t *testing.T) {
	ctx := memory.WithSource(context.Background(), memory.Internal("test"))
	r := writesOn(t, false)
	notes, clock := worktest.New(t)
	clock.Add(time.Since(clock.Now()))
	r.f.UseNotes(notes)
	if out := r.save(t, ctx, map[string]any{"content": "Kestrel is frozen this week.", "category": "context", "ttl_days": 5}); !strings.HasPrefix(out, "Noted until ") {
		t.Fatalf("%q", out)
	}
	if all, _ := r.m.Recent(10); len(all) != 0 {
		t.Errorf("it is a memory too: %+v", all)
	}
	res, err := r.forget.Execute(ctx, map[string]any{"query": "Kestrel frozen"})
	if err != nil || res.IsError || !strings.Contains(fmt.Sprint(res.Output), "Forgot") {
		t.Fatalf("%+v, %v", res, err)
	}
	if got, _ := r.m.SearchSemantic("Kestrel frozen", 5); len(got) != 0 {
		t.Errorf("still there: %+v", got)
	}
}

func TestIngestKeepsTheTurnsSource(t *testing.T) {
	from := memory.ChatSource("slack", "work", "C1", "U1", "m1", time.Unix(1700000000, 0))
	ctx := connectorkit.WithActor(memory.WithSource(context.Background(), from), "somebody else")
	r := writesOn(t, false)
	r.save(t, ctx, map[string]any{"content": "Kestrel ships on Friday.", "category": "context",
		"source": map[string]any{"audience": "boundary"}, "audience": "boundary"})
	all, err := r.m.Recent(10)
	if err != nil || len(all) != 1 {
		t.Fatal(all, err)
	}
	if got := r.m.SourceOfFacts([]string{all[0].ID}); got.Audience != from.Audience || got.Person != "U1" || got.MessageID != "m1" {
		t.Errorf("source = %+v", got)
	}
}

// The local rows and nodes stopped changing when GitLoom became the store, so
// what they say is no reason to drop a fact.
func TestAFrozenRowIsNoDuplicate(t *testing.T) {
	const said = "Kestrel ships on Friday."
	for _, remote := range []bool{true, false} {
		for _, scopes := range []memory.Scoping{memory.ScopesOff, memory.ScopesOn} {
			r := writesOn(t, remote)
			r.f.UseScopes(scopes)
			if err := r.db.InsertMemoryEntry(store.StoredMemoryEntry{ID: "old", AgentID: "agent", Namespace: "agent", Role: "system", Content: said}); err != nil {
				t.Fatal(err)
			}
			if err := r.db.SavePageIndexNodes("agent", []store.PageIndexNode{{ID: "n1", NodeID: "n1", Title: "Kestrel", SearchText: said}}); err != nil {
				t.Fatal(err)
			}
			ctx := memory.WithSource(context.Background(), memory.Internal("test"))
			out := r.save(t, ctx, map[string]any{"content": said, "category": "context"})
			if skipped := strings.Contains(out, "already exists"); skipped == remote {
				t.Errorf("remote %v, scopes %v: %q", remote, scopes, out)
			}
		}
	}
}

// Who said it and where are not what a fact is about: they must not decide its
// document, nor crowd its opening words out of what it is found by.
func TestATurnsSourceDoesNotMoveAFact(t *testing.T) {
	from := memory.ChatSource("slack", "work", "C1", "U1", "m1", time.Unix(1700000000, 0))
	filed := map[bool]string{}
	for _, sourced := range []bool{false, true} {
		ctx := context.Background()
		if sourced {
			ctx = memory.WithSource(ctx, from)
		}
		r := writesOn(t, false)
		r.save(t, ctx, map[string]any{"content": "Kestrel ships on Friday.", "category": "context"})
		all, err := r.m.Recent(5)
		if err != nil || len(all) != 1 {
			t.Fatal(all, err)
		}
		e := all[0]
		e.Category = "context"
		filed[sourced] = memory.PathFor(e, nil) + fmt.Sprint(memory.ToGitLoom(e, "p.md", nil).Cues)
	}
	if filed[true] != filed[false] {
		t.Errorf("filed as %q, and with a source as %q", filed[false], filed[true])
	}
}
