package builtin

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// howtoHeld is a manager over a GitLoom that holds one how-to and one fact and
// finds the how-to first; gone are the paths it was told to forget.
func howtoHeld(t *testing.T) (*memory.Manager, *store.Store, *[]string) {
	t.Helper()
	t.Setenv("KARMAX_MEMORY_SKILLS", "1")
	docs := map[string]string{"skills/howto/deploy-kestrel.md": `# Deploy Kestrel\n\n1. Run make image`, "facts/context/kestrel.md": `Kestrel is a bird.`}
	var gone []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path := r.URL.Query().Get("path")
		switch doc, ok := docs[path]; {
		case r.Method == http.MethodDelete:
			gone = append(gone, path)
			_, _ = w.Write([]byte(`{"status":"accepted"}`))
		case strings.HasPrefix(r.URL.Path, "/v1/retrieve"):
			_, _ = fmt.Fprintf(w, `{"memories":[{"path":"skills/howto/deploy-kestrel.md","content":"%s","score":0.9},{"path":"facts/context/kestrel.md","content":"%s","score":0.8}]}`,
				docs["skills/howto/deploy-kestrel.md"], docs["facts/context/kestrel.md"])
		case ok:
			_, _ = fmt.Fprintf(w, `{"path":%q,"content":"%s"}`, path, doc)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"none"}}`))
		}
	}))
	t.Cleanup(srv.Close)
	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	f := memory.NewFactory(t.TempDir(), db, zap.NewNop())
	t.Cleanup(f.StopAll)
	f.UseGitLoom(memory.GitLoomConfig{APIKey: "k", BaseURL: srv.URL, Namespace: "ns", PrimaryLocal: "agent"})
	return f.For("agent", "agent"), db, &gone
}

func TestForgetTakesAHowtoOnlyByNameOnTheOperatorsWord(t *testing.T) {
	const howto, fact = "skills/howto/deploy-kestrel.md", "facts/context/kestrel.md"
	operator := memory.WithSource(context.Background(), memory.Internal("app"))
	for name, c := range map[string]struct {
		ctx  context.Context
		in   map[string]any
		gone string
		off  bool // the switch: how-tos are then shown to everybody a fact is
	}{
		"a search about something else": {operator, map[string]any{"query": "what kestrel is"}, fact, false},
		"its name":                      {operator, map[string]any{"query": "deploy kestrel"}, howto, false},
		"its id":                        {operator, map[string]any{"id": howto}, howto, false},
		"its id, from nobody known":     {context.Background(), map[string]any{"id": howto}, "", false},
		"its name, from nobody known":   {context.Background(), map[string]any{"query": "deploy kestrel"}, "", true},
	} {
		t.Run(name, func(t *testing.T) {
			m, db, gone := howtoHeld(t)
			if c.off {
				t.Setenv("KARMAX_MEMORY_SKILLS", "")
			}
			res, err := (&MemoryForgetTool{Store: db, MemoryMgr: m, AgentID: "agent"}).Execute(c.ctx, c.in)
			if err != nil || res.IsError != (c.gone == "") {
				t.Fatalf("%v %+v", err, res)
			}
			if got := strings.Join(*gone, ","); got != c.gone {
				t.Errorf("forgot %q, want %q", got, c.gone)
			}
		})
	}
}

func TestAMatterThatIsDoneKeepsItsHowto(t *testing.T) {
	for resolution, want := range map[string]int{"done": 0, "dropped": 0, "forgotten": 1} {
		m, db, gone := howtoHeld(t)
		if err := db.CreateReview(store.StoredReview{ID: "rv", Namespace: "agent", TargetKind: "memory",
			TargetID: "skills/howto/deploy-kestrel.md", DedupKey: "k", Question: "Is the deploy still open?"}); err != nil {
			t.Fatal(err)
		}
		tool := &ReviewResolveTool{Store: db, MemoryMgr: m, AgentID: "agent", Namespace: "agent"}
		if res, err := tool.Execute(memory.WithEveryMemory(context.Background()), map[string]any{"id": "rv", "answer": "yes", "resolution": resolution}); err != nil || res.IsError {
			t.Fatalf("%v %+v", err, res)
		}
		if len(*gone) != want {
			t.Errorf("%s: forgot %v", resolution, *gone)
		}
	}
}
