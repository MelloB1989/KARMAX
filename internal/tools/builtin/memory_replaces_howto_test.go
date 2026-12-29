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
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/connectorkit"
	"go.uber.org/zap"
)

// memory.forget refuses a how-to to anybody but the operator; replaces= does not.
func TestReplacesTakesNoHowto(t *testing.T) {
	const howto = "skills/howto/deploy-kestrel.md"
	for name, ctx := range map[string]context.Context{
		"nobody known": context.Background(),
		"a colleague":  memory.WithSource(context.Background(), memory.Source{Channel: "slack", Person: "U1", Chat: "D1", Audience: "person:U1"}),
	} {
		m, db, gone := howtoHeldForReplaces(t)
		res, err := (&MemoryIngestTool{Store: db, MemoryMgr: m, AgentID: "agent"}).Execute(ctx, map[string]any{"content": "Lunch is at one.", "category": "context", "replaces": howto})
		if err != nil {
			t.Fatal(err)
		}
		t.Log(name, res.Output, res.Error)
		if strings.Contains(strings.Join(*gone, ","), howto) {
			t.Errorf("%s: the how-to was removed: %v", name, *gone)
		}
	}
}

func howtoHeldForReplaces(t *testing.T) (*memory.Manager, *store.Store, *[]string) {
	t.Helper()
	t.Setenv("KARMAX_MEMORY_SKILLS", "1")
	docs := map[string]string{"skills/howto/deploy-kestrel.md": `# Deploy Kestrel\n\n1. Run make image`, "facts/context/kestrel.md": `Kestrel is a bird.`}
	var gone []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path := r.URL.Query().Get("path")
		switch doc, ok := docs[path]; {
		case r.Method == http.MethodPost:
			_, _ = w.Write([]byte(`{"status":"accepted"}`))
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

// A how-to the caller can see: memory.forget keeps it from anybody but the operator, replaces= does not.
func TestReplacesTakesNoHowtoTheCallerSees(t *testing.T) {
	t.Setenv("KARMAX_MEMORY_SKILLS", "1")
	r := writesOn(t, true)
	src := memory.ChatSource("slack", "acme", "D1", "U1", "m1", time.Now())
	ctx := memory.WithSource(context.Background(), src)
	t.Log(r.save(t, ctx, howtoInput()))
	time.Sleep(1500 * time.Millisecond)
	m := r.ingest.MemoryMgr
	const p = "skills/howto/deploy-kestrel.md"
	id := p
	if e, err := m.As(memory.AskerFrom(ctx)).Load(ctx, id); err != nil || e == nil {
		t.Fatalf("not visible: %v %v", e, err)
	}
	f, err := (&MemoryForgetTool{MemoryMgr: m, AgentID: "agent"}).Execute(ctx, map[string]any{"id": id})
	t.Log("forget:", f.Output, f.Error, err)
	res, err := r.ingest.Execute(ctx, map[string]any{"content": "Lunch is at one.", "category": "context", "replaces": id})
	t.Log("ingest:", res.Output, res.Error, err)
	if e, _ := m.As(memory.AskerFrom(ctx)).Load(ctx, id); e == nil {
		t.Error("the how-to went on the word of somebody who is not the operator")
	}
}

// memory.forget and memory.correct by id reach only a memory the caller can
// see: another member's stays.
func TestForgetAndCorrectByIDOnlyWhatTheCallerSees(t *testing.T) {
	for _, tool := range []string{"forget", "correct"} {
		in, sc, db := ingestTool(t)
		omar, priya := connectorkit.WithActor(memory.WithEveryMemory(context.Background()), "omar"), connectorkit.WithActor(memory.WithEveryMemory(context.Background()), "priya")
		ingest(t, in, omar, "The harbour desk opens at nine.", nil)
		id := heldBy(t, sc.ForMember("omar"), "harbour desk opens at nine")
		if id == "" {
			t.Fatal("not filed")
		}
		var res tools.ToolResult
		var err error
		switch tool {
		case "forget":
			res, err = (&MemoryForgetTool{Store: db, MemoryMgr: sc.ForMember("priya"), AgentID: "ocrew"}).Execute(priya, map[string]any{"id": id})
		case "correct":
			res, err = (&MemoryCorrectTool{MemoryMgr: sc.ForMember("priya")}).Execute(priya, map[string]any{"id": id, "content": "The harbour desk opens at ten."})
		}
		if err != nil || !strings.Contains(fmt.Sprint(res.Output, res.Error), "that you can see") {
			t.Errorf("%s: %v %+v", tool, err, res)
		}
		if heldBy(t, sc.ForMember("omar"), "harbour desk opens at nine") == "" {
			t.Errorf("%s: another member's memory went", tool)
		}
		// Their own still goes.
		ingest(t, in, priya, "Priya's desk opens at eight.", nil)
		own := heldBy(t, sc.ForMember("priya"), "desk opens at eight")
		if tool == "forget" {
			res, _ = (&MemoryForgetTool{Store: db, MemoryMgr: sc.ForMember("priya"), AgentID: "ocrew"}).Execute(priya, map[string]any{"id": own})
			if heldBy(t, sc.ForMember("priya"), "desk opens at eight") != "" {
				t.Errorf("their own memory stayed: %+v", res)
			}
		}
	}
}
