package agent

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
)

// A review of KARMAX_MEMORY_LIVE: what is left of a note where its reader cuts
// it short. A test that fails is a finding. All names are made up.

const reviewNote = "Asha said that acme/payments-gateway#1201 is waiting for review, because the retry of a failed charge is not yet settled with the bank; ask Ravi for the letter before you touch it."

func reviewMemory(t *testing.T) *memory.Manager {
	t.Helper()
	t.Setenv("KARMAX_MEMORY_LIVE", "1")
	dir := t.TempDir()
	db, err := store.New(filepath.Join(dir, "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	m := memory.NewManager("test", "test-ns", dir, db, zap.NewNop())
	t.Cleanup(m.Stop)
	at := time.Now().Add(time.Hour).Unix()
	doc, _ := json.Marshal(work.Item{V: 1, ID: "w1", Boundary: "acme", Status: work.Active})
	if err := db.WorkTx(func(tx *store.WorkTx) error {
		if err := tx.PutItem(store.WorkItemRow{ID: "w1", Boundary: "acme", Kind: "pr", Status: "active", Rev: 1, LastEventAt: at, UpdatedAt: at, Doc: string(doc)}, 0); err != nil {
			return err
		}
		if err := tx.PutRef(store.WorkRefRow{Boundary: "acme", Kind: work.RefPR, Hash: "h", Ref: "acme/payments-gateway#1201", ItemID: "w1", How: "fact", Rev: 1}, 0); err != nil {
			return err
		}
		return tx.AddEvent(store.WorkEventRow{EventID: "0f8b2c4e-1d3a-4b5c-8d7e-9f0a1b2c3d4e", ItemID: "w1", Boundary: "acme", Audience: work.AudienceOperator,
			At: at, Placed: at, What: "github pull_request_review submitted", Title: "label", How: "fact"})
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.Write(memory.MemoryEntry{Role: "system", Content: reviewNote, Tags: []string{"payments"}, Category: "context", Source: memory.Internal("test")}); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestReviewThePromptKeepsTheNoteBesideTheLine(t *testing.T) {
	m := reviewMemory(t)
	got, err := m.As(memory.TheOperator).Recent(context.Background(), recentMemoryInPrompt)
	if err != nil || len(got) != 1 || !strings.HasPrefix(got[0].Content, "[Now") {
		t.Fatalf("%+v %v", got, err)
	}
	if p := buildPromptFromEvent(bus.Event{}, got); !strings.Contains(p, "ask Ravi for the letter") {
		t.Fatalf("the line took the note's room (%d) in the prompt before a turn:\n%s", recentMemoryRunes, p[:min(len(p), 520)])
	}
}

func TestReviewMemRecentKeepsTheNoteBesideTheLine(t *testing.T) {
	m := reviewMemory(t)
	tool := &memRecentTool{mem: m}
	ctx := memory.WithAsker(context.Background(), memory.TheOperator)
	on, err := tool.Execute(ctx, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("KARMAX_MEMORY_LIVE", "")
	off, _ := tool.Execute(ctx, map[string]any{})
	a, _ := json.Marshal(on)
	b, _ := json.Marshal(off)
	if !strings.Contains(string(a), "[Now") {
		t.Fatalf("no line at all: %s", a)
	}
	if !strings.Contains(string(b), "ask Ravi for the letter") {
		t.Fatalf("switched off, the note is whole: %s", b)
	}
	if !strings.Contains(string(a), "ask Ravi for the letter") {
		t.Fatalf("switched on, the line pushes the note out: %s", a)
	}
}
