package chatmemory

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

type updates struct{}

func (updates) Reconcile(_ context.Context, _ memory.MemoryEntry, held []memory.Candidate) (memory.Decision, error) {
	for _, c := range held {
		if strings.Contains(c.Text, "Friday") {
			return memory.Decision{Verdict: memory.VerdictUpdates, Of: c.ID, P: 1}, nil
		}
	}
	return memory.Decision{}, nil
}

func realMemory(t *testing.T) (*memory.ManagerFactory, *memory.Manager) {
	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	f := memory.NewFactory(t.TempDir(), db, zap.NewNop())
	t.Cleanup(f.StopAll)
	return f, f.For("a", "a")
}

func contents(t *testing.T, m *memory.Manager) (out string) {
	all, err := m.Recent(20)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range all {
		out += e.Content + "\n"
	}
	return
}

// C1: with a reconciler, an update replaces the fact in place, and is then forgotten by the old handle.
func TestC1UpdateThenForget(t *testing.T) {
	f, m := realMemory(t)
	f.UseReconciler(updates{}, memory.ReconcileConfig{})
	src := memory.ChatSource("whatsapp", "", "c1", "", "", time.Now())
	if err := m.Write(memory.MemoryEntry{Content: "The Kestrel release moved to Friday.", Tags: []string{"kestrel"}, Category: "context", Source: src}); err != nil {
		t.Fatal(err)
	}
	shown, _ := m.SearchWith("Kestrel release", 5, memory.SearchOpts{})
	s := New(Config{Name: "wa", Service: "WhatsApp", Tag: "whatsapp", Location: time.UTC}, nil, m, nil, nil, nil, zap.NewNop())
	var res Result
	s.apply(context.Background(), []op{{Op: "update", Memory: 1, Fact: "The Kestrel release moved to Monday.", Subject: "kestrel"}}, shown, src, &res)
	if got := contents(t, m); !strings.Contains(got, "Monday") {
		t.Errorf("C1: result=%+v memory now holds %q", res, got)
	}
}

// C2: an update of an operator-only memory is filed for the chat.
func TestC2UpdateOfAPrivateFact(t *testing.T) {
	f, m := realMemory(t)
	f.UseScopes(memory.ScopesOn)
	if err := m.Write(memory.MemoryEntry{Content: "HR: Priya is paid 90k and joins on Friday.", Tags: []string{"priya"}, Category: "context", Source: memory.Internal("me")}); err != nil {
		t.Fatal(err)
	}
	src := memory.ChatSource("whatsapp", "", "c1", "", "", time.Now())
	s := New(Config{Name: "wa", Service: "WhatsApp", Tag: "whatsapp", Location: time.UTC}, nil, m, nil, nil, nil, zap.NewNop())
	shown := s.recall(Chat{ID: "c1"}, []string{"Priya"})
	if len(shown) == 0 {
		t.Fatal("not shown")
	}
	var res Result
	s.apply(context.Background(), []op{{Op: "update", Memory: 1, Fact: "Priya is paid 90k and joins on Monday.", Subject: "priya"}}, shown, src, &res)
	got, err := m.Recall(context.Background(), memory.Query{Text: "Priya", TopK: 5}, src.Asker())
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range got.Results {
		if strings.Contains(r.Entry.Content, "90k") {
			t.Errorf("C2: the chat is told %q", r.Entry.Content)
		}
	}
}

// C3: the key of a chat as chatmemory files it and as a live turn asks.
func TestC3Keys(t *testing.T) {
	filed := memory.ChatSource("whatsapp", "", "9199@g.us", "", "", time.Now())
	live := memory.SourceOf(bus.Event{Kind: bus.EventCommsMessage, Payload: map[string]any{"channel_type": "whatsapp", "karmax_channel_id": "wa-main", "channel_id": "9199@g.us"}})
	if filed.Conversation != live.Conversation {
		t.Errorf("C3: filed %s, asked as %s", filed.Conversation, live.Conversation)
	}
}
