package agent

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"go.uber.org/zap"
)

// Over the API the asker is named beside the source of the work. Every tool
// that reads memory for an asker shows them what they may see, scopes on or off.
func TestTheMemoryToolsAnswerTheirAsker(t *testing.T) {
	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	mgr := memory.NewFactory(t.TempDir(), db, zap.NewNop()).For("a", "a")
	a := &Agent{memory: mgr, log: zap.NewNop()}
	dana := memory.ChatSource("whatsapp", "", "dana@example", "dana", "m1", time.Now())
	ravi := memory.ChatSource("whatsapp", "", "ravi@example", "ravi", "m2", time.Now())
	for text, from := range map[string]memory.Source{"zebra note of the operator": memory.Internal("app"), "zebra note told by d": dana} {
		if _, err := mgr.Save(t.Context(), memory.MemoryEntry{Content: text, Source: from}); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.SavePageIndexNodes("a", []store.PageIndexNode{{Namespace: "a", NodeID: "cat:memory", Title: "zebra note of the operator", SearchText: "zebra note of the operator"}}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		tool tools.Tool
		in   map[string]any
	}{
		{a.buildMemoryRetrieveTool(a.memoryModel), map[string]any{"query": "zebra"}},
		{&memSearchTool{mem: mgr}, map[string]any{"query": "zebra"}},
		{&memRecentTool{mem: mgr}, nil},
		{&pageIndexTool{mem: mgr}, map[string]any{"query": "zebra"}},
		{&treeNavigateTool{mem: mgr}, map[string]any{"node_id": "cat:memory"}},
		{&builtin.MemoryForgetTool{MemoryMgr: mgr}, map[string]any{"query": "zebra note of the operator"}},
	} {
		name := c.tool.Manifest().Name
		sees := func(who memory.Asker) string {
			t.Helper()
			ctx := memory.WithAsker(context.Background(), who)
			if who.Operator {
				ctx = memory.WithEveryMemory(ctx)
			}
			res, err := c.tool.Execute(ctx, c.in)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			raw, _ := json.Marshal(res)
			return string(raw)
		}
		for _, s := range []memory.Source{ravi, {}} {
			who := s.Asker()
			who.Strict = true
			if got := sees(who); strings.Contains(got, "zebra note") {
				t.Errorf("%s shows %+v what is not theirs: %s", name, who, got)
			}
		}
		if got := sees(memory.TheOperator); !strings.Contains(got, "note of the operator") {
			t.Errorf("%s does not show the operator their own: %s", name, got)
		}
	}
}

func TestAStrictTurnIsStrictForItsOwnSource(t *testing.T) {
	ctx := memory.WithSource(memory.WithStrict(context.Background()), memory.Internal("app"))
	if who := memory.AskerFrom(ctx); !who.Strict || !who.Operator {
		t.Errorf("%+v", who)
	}
	if who := memory.AskerFrom(memory.WithAsker(ctx, memory.Asker{Conversation: "conv:x"})); !who.Strict || who.Operator {
		t.Errorf("%+v", who)
	}
}
