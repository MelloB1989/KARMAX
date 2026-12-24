package chatmemory

import (
	"context"
	"testing"

	"github.com/MelloB1989/karmax/internal/memory"
)

func TestAChatNeitherChangesNorForgetsAHowto(t *testing.T) {
	for _, op := range []string{
		`{"ops":[{"op":"forget","memory":1}]}`,
		`{"ops":[{"op":"update","memory":1,"fact":"Kestrel is deployed by hand now.","subject":"kestrel","category":"project","importance":"medium","when":"2026-10-29"}]}`,
	} {
		h := newHarness(t, Config{})
		h.mem.hits = []memory.SearchResult{{Entry: memory.MemoryEntry{ID: "skills/howto/deploy-kestrel.md", Content: "# Deploy Kestrel\n\n1. Run make image"}}}
		h.chat("111@s.whatsapp.net", "Omar Haddad", false, msg("a", "111@s.whatsapp.net", "111@s.whatsapp.net", "we deploy kestrel by hand now", t0, false))
		h.ask.replies = []string{op}
		if _, err := h.s.Tick(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(h.mem.forgotten) != 0 {
			t.Errorf("%s forgot %v", op, h.mem.forgotten)
		}
	}
}
