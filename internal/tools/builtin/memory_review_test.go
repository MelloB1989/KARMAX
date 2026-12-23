package builtin

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// T1: an untagged ingest: where it is filed with and without the turn's source.
func TestReviewUntaggedIngestPath(t *testing.T) {
	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	paths := map[string]string{}
	for name, ctx := range map[string]context.Context{
		"base: a claude code turn had no source": context.Background(),
		"branch: the turn's source":              memory.WithSource(context.Background(), memory.ChatSource("whatsapp", "wa", "9199@g.us", "9198@s.whatsapp.net", "m1", time.Now())),
	} {
		m := memory.NewManager("a", "ns"+name[:4], t.TempDir(), db, zap.NewNop())
		tool := &MemoryIngestTool{Store: db, MemoryMgr: m, AgentID: "a"}
		res, err := tool.Execute(ctx, map[string]any{"content": "Kestrel ships on Friday.", "category": "context", "importance": "medium"})
		if err != nil || res.Error != "" {
			t.Fatalf("%v %v", err, res)
		}
		all, _ := m.Recent(5)
		e := all[0]
		e.Category = "context"
		paths[name] = memory.PathFor(e, nil)
		t.Logf("%s: tags=%v path=%s", name, e.Tags, paths[name])
		m.Stop()
	}
	if paths["base: a claude code turn had no source"] != paths["branch: the turn's source"] {
		t.Error("T1: filed under another subject")
	}
}
