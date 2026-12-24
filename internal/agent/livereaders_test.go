package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/work"
)

type readingTool struct {
	name string
	ro   bool
}

func (t readingTool) Manifest() tools.ToolManifest {
	return tools.ToolManifest{Name: t.name, ReadOnly: t.ro}
}

func (readingTool) Execute(context.Context, map[string]any) (tools.ToolResult, error) {
	return tools.ToolResult{}, nil
}

func TestOnlyToolsThatOnlyReadAreOfferedToMemory(t *testing.T) {
	held := []tools.ToolManifest{{Name: "monitor.query", ReadOnly: true}, {Name: "github.merge"}, {Name: "tools.search", ReadOnly: true}}
	lent := []tools.Tool{readingTool{"tracker.read", true}, readingTool{"comms.send", false}, readingTool{"monitor.query", true}}
	got := readOnlyNames(held, lent)
	if want := []string{"monitor.query", "tools.search", "tracker.read"}; !slices.Equal(got, want) {
		t.Fatalf("a tool that acts is never named, and each is named once: %v", got)
	}
}

// putPR puts a merged PR in the record of live work, newer than any note.
func putPR(t *testing.T, s *store.Store, id, ref string) {
	t.Helper()
	at := time.Now().Add(time.Hour).Unix()
	doc, _ := json.Marshal(work.Item{V: 1, ID: id, Boundary: "acme", Kind: "pr", Status: work.Done, ClosedAt: at, Refs: []work.Ref{{Kind: work.RefPR, Key: ref}}})
	err := s.WorkTx(func(tx *store.WorkTx) error {
		if err := tx.PutItem(store.WorkItemRow{ID: id, Boundary: "acme", Kind: "pr", Status: string(work.Done), Rev: 1, LastEventAt: at, UpdatedAt: at, Doc: string(doc)}, 0); err != nil {
			return err
		}
		if err := tx.PutRef(store.WorkRefRow{Boundary: "acme", Kind: work.RefPR, Hash: "h-" + id, Ref: ref, ItemID: id, How: "fact", Rev: 1}, 0); err != nil {
			return err
		}
		return tx.AddEvent(store.WorkEventRow{EventID: "ev-" + id, ItemID: id, Boundary: "acme", Audience: work.AudienceOperator, At: at, Placed: at, What: "github author.PR", Outcome: "merged", How: "fact", Refs: `[{"kind":"pr","key":"` + ref + `"}]`})
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestMemoryRetrieveAddsTheStateNowWithOneLimitForAllItsMemories(t *testing.T) {
	t.Setenv("KARMAX_MEMORY_LIVE", "1")
	s, err := store.New(filepath.Join(t.TempDir(), "t.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	var stores []recallIn
	for _, ns := range []string{"org", "mine"} {
		m := memory.NewManager(ns, ns, filepath.Join(t.TempDir(), ns), s, zap.NewNop())
		t.Cleanup(m.Stop)
		for i := range 4 {
			ref := fmt.Sprintf("acme/%s%d#%d", ns, i, i+1)
			putPR(t, s, ns+fmt.Sprint(i), ref)
			if err := m.Write(memory.MemoryEntry{Role: "system", Content: ref + " is waiting for review.", Category: "context", Source: memory.Internal("test")}); err != nil {
				t.Fatal(err)
			}
		}
		stores = append(stores, recallIn{store: m.As(memory.TheOperator), label: ns})
	}
	var asked []string
	var windows []memory.Window
	n, text := 0, ""
	for try := 0; try < 50 && n < 6; try++ { // a busy machine may answer without lines
		out := output(t, retrieveTool(&asked, &windows, nil, stores...), map[string]any{"query": "waiting for review", "limit": 8})
		text, _ = out["results"].(string)
		n = strings.Count(text, "[Now, from KARMAX's own record")
	}
	if n != 6 {
		t.Fatalf("memory.retrieve tells the state now, at most 6 lines for the whole call: %d in\n%s", n, text)
	}
}
