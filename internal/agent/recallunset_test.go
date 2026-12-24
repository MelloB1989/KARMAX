package agent

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/connectorkit"
	"go.uber.org/zap"
)

// recallAgent is an agent over a memory everybody shares and the memory of
// one person, ana, who writes from the chat "ana-1".
func recallAgent(t *testing.T) (*Agent, *memory.ManagerFactory) {
	t.Helper()
	t.Setenv("KARMAX_MEMORY_SCOPES", "")
	t.Setenv("KARMAX_MEMORY_FACTS", "")
	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.MapMember(store.Member{ExternalKind: "slack", ExternalID: "ana-1", Member: "ana", Name: "Ana"}); err != nil {
		t.Fatal(err)
	}
	f := memory.NewFactory(t.TempDir(), db, zap.NewNop())
	t.Cleanup(f.StopAll)
	sc := memory.NewScopes(f, db, "a", "a", zap.NewNop())
	for text, m := range map[string]*memory.Manager{
		"The harbour review is on Friday.":    sc.Global(),
		"The harbour review is at Ana's desk": sc.ForMember("ana"),
	} {
		if err := m.Write(memory.MemoryEntry{ID: "id-" + strings.Fields(text)[4], Content: text, Category: "context", Source: memory.ChatSource("slack", "main", "ana-1", "ana-1", "", time.Time{})}); err != nil {
			t.Fatal(err)
		}
	}
	return &Agent{memory: sc.Global(), scopes: sc, store: db, log: zap.NewNop()}, f
}

func recallMessage(audience string, unverified bool) bus.Event {
	p := map[string]any{"channel_type": "slack", "karmax_channel_id": "main", "channel_id": "ana-1", "sender_id": "ana-1",
		"audience": audience, "content": "The harbour review is"}
	if unverified {
		p["sender_unverified"] = true
	}
	return bus.Event{Kind: bus.EventCommsMessage, Payload: p}
}

// Without KARMAX_MEMORY_SCOPES and KARMAX_MEMORY_FACTS a turn is told, byte
// for byte, what it was told before memory went by who asks.
func TestRecallUnsetIsAsItWas(t *testing.T) {
	a, f := recallAgent(t)
	want := "## What memory already holds about this\n\n" +
		"_Found by searching long-term memory for what this turn is about. Old time-sensitive facts may be stale; correct one with memory.correct if this changes it._\n\n" +
		"- The harbour review is on Friday. [stored " + time.Now().UTC().Format("2006-01-02") + "] (id: id-on)\n\n"
	// Naming the memory rules in the environment turns nothing on by itself.
	t.Setenv("KARMAX_MEMORY_FACTS", "told")
	for _, mode := range []string{"", "shadow"} {
		t.Setenv("KARMAX_MEMORY_SCOPES", mode)
		f.UseScopes(memory.ScopesFromEnv())
		for _, audience := range []string{"dm", "group", ""} {
			evt := recallMessage(audience, false)
			ctx := memory.WithSource(context.Background(), a.memorySource(evt))
			for _, ctx := range []context.Context{ctx, connectorkit.WithActor(ctx, "ana")} {
				if got := a.buildRelatedMemoryContext(ctx, evt); got != want {
					t.Errorf("%q %q:\n%s", mode, audience, got)
				}
			}
			// Naming the asker is what has always opened their memory here.
			for actor, n := range map[string]int{"": 1, "ana": 2} {
				if got := len(a.scopes.Read(connectorkit.WithActor(ctx, actor))); got != n {
					t.Errorf("%q %q, acting for %q: %d memories, want %d", mode, audience, actor, got, n)
				}
			}
		}
	}
}
