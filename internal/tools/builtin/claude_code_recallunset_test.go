package builtin

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/connectorkit"
	"go.uber.org/zap"
)

// taskMemory is a memory everybody shares, and the memory of one person, ana,
// who writes from the chat "ana-1".
func taskMemory(t *testing.T, db *store.Store) (*memory.Scopes, *memory.ManagerFactory) {
	t.Helper()
	t.Setenv("KARMAX_MEMORY_SCOPES", "")
	t.Setenv("KARMAX_MEMORY_FACTS", "")
	if db == nil {
		var err error
		if db, err = store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop()); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
	}
	if err := db.MapMember(store.Member{ExternalKind: "slack", ExternalID: "ana-1", Member: "ana", Name: "Ana"}); err != nil {
		t.Fatal(err)
	}
	f := memory.NewFactory(t.TempDir(), db, zap.NewNop())
	t.Cleanup(f.StopAll)
	sc := memory.NewScopes(f, db, "a", "a", zap.NewNop())
	ana := memory.ChatSource("slack", "main", "ana-1", "ana-1", "", time.Time{})
	for _, w := range []struct {
		to       *memory.Manager
		id, text string
		from     memory.Source
	}{
		{sc.Global(), "1", "The harbour gate opens at six", ana},
		{sc.Global(), "2", "Rent for the pier is due", memory.Internal("test")},
		{sc.ForMember("ana"), "3", "Ana keeps the harbour spare set", ana},
	} {
		if err := w.to.Write(memory.MemoryEntry{ID: w.id, Content: w.text, Category: "context", Source: w.from}); err != nil {
			t.Fatal(err)
		}
	}
	return sc, f
}

// memoryBlock is what a task is told between its heading and the CLI's.
func memoryBlock(t *testing.T, s string) string {
	t.Helper()
	s, ok := strings.CutPrefix(s, "# KARMAX context (auto-injected)\n\n")
	i := strings.Index(s, "## KARMAX CLI")
	if !ok || i < 0 {
		t.Fatalf("no context block: %q", s)
	}
	return s[:i]
}

// Without KARMAX_MEMORY_SCOPES and KARMAX_MEMORY_FACTS a task is told, byte for
// byte, what it was told before memory went by who asks: its first four long
// words are searched one by one, in the shared memory.
func TestATasksRecallUnsetIsAsItWas(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	sc, f := taskMemory(t, nil)
	tool := &ClaudeCodeTool{AgentID: "a", Namespace: "a", MemoryMgr: sc.Global()}
	ana := connectorkit.WithActor(memory.WithSource(context.Background(), memory.ChatSource("slack", "main", "ana-1", "ana-1", "", time.Now())), "ana")
	for prompt, want := range map[string]string{
		"When does the harbour gate open?": "## Possibly relevant memory\n- The harbour gate opens at six\n\n",
		"Is the rent due?":                 "", // no word over four letters
	} {
		// Naming the memory rules in the environment turns nothing on by itself.
		t.Setenv("KARMAX_MEMORY_FACTS", "told")
		for _, mode := range []string{"", "shadow"} {
			t.Setenv("KARMAX_MEMORY_SCOPES", mode)
			f.UseScopes(memory.ScopesFromEnv())
			for _, ctx := range []context.Context{context.Background(), ana} {
				if got := memoryBlock(t, tool.memoryContext(ctx, prompt)); got != want {
					t.Errorf("%q, scopes %q: %q", prompt, mode, got)
				}
			}
		}
	}
}
