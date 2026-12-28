package builtin

import (
	"context"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
)

// A real event does not say whose company its chat is: the record of work does.
func TestANoteOpenToACompanyLeavesItsGroupsTheirOwn(t *testing.T) {
	r, bg := writesOn(t, false), context.Background()
	shared := memory.NewScopes(r.f, r.db, "agent", "agent", zap.NewNop())
	if err := shared.UseShared(map[string]string{"acme": "acme-shared"}); err != nil {
		t.Fatal(err)
	}
	if _, err := shared.Put(bg, memory.MemoryEntry{Role: "system", Content: "Merlin deploys on Friday.", Category: "project", Source: memory.Internal("open")},
		memory.For{Shared: "acme"}, memory.Trail{ID: "open:acme:x", By: "person:op"}); err != nil {
		t.Fatal(err)
	}
	record := work.New(r.db, work.Options{Mode: work.On})
	chat := func(id string) memory.Source {
		return memory.ChatSource("whatsapp", "phone", id, "U1", "m", time.Now())
	}
	for id, company := range map[string]string{"1@g.us": "acme", "2@g.us": "globex"} {
		if _, err := record.SetMapping(bg, work.ChatKey(chat(id).Conversation), company); err != nil {
			t.Fatal(err)
		}
	}
	for what, x := range map[string]struct {
		chat, mode    string
		direct        bool
		apart, unsure bool
	}{
		"a group of the company":          {"1@g.us", "on", false, false, false},
		"the same after a direct chat":    {"1@g.us", "on", true, true, false},
		"a group of another":              {"2@g.us", "on", false, false, true},
		"a group nobody placed":           {"3@g.us", "on", false, false, true},
		"while the record of work is off": {"1@g.us", "off", false, false, true},
	} {
		t.Setenv("KARMAX_WORK", x.mode)
		ctx := memory.WithSource(memory.InTurn(bg, new(memory.Turn)), chat(x.chat))
		if x.direct {
			memory.Saw(ctx, memory.ChatSource("slack", "w", "D1", "U1", "m", time.Now()))
		}
		if got, err := r.f.For("agent", "acme-shared").As(memory.TheOperator).Search(ctx, memory.Query{Text: "Merlin", TopK: 1}); err != nil || len(got) != 1 {
			t.Fatal(got, err)
		}
		src, _, err := r.ingest.given(ctx, map[string]any{"content": "c", "category": "project"})
		if err != nil || src.Apart != x.apart || src.Unsure != x.unsure || src.Boundary != "" {
			t.Errorf("%s: apart %v, unsure %v, boundary %q, %v", what, src.Apart, src.Unsure, src.Boundary, err)
		}
	}
}
