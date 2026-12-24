package contextbench

import (
	"context"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/pack"
	"github.com/MelloB1989/karmax/internal/work"
)

// PackSurface is a pack with every part (spec section 6), for a session
// answering the asker in the case's chat. Sessions are given less, pack.Lean:
// see TestBenchPackParts in internal/runtime for what each part brings.
//
// It is read by key and never searched for the question, so what it holds of
// this world is what is pinned, and what is tagged with an open item: a set
// without either measures only what a pack costs and what it must not hold.
type PackSurface struct{}

func (PackSurface) Name() string { return "packs" }

func (PackSurface) Build(ctx context.Context, w *World, c Case) (string, error) {
	p, _ := w.Set.person(c.Asker)
	chat := p.Chat
	if c.Audience != "" && c.Audience != "dm" {
		chat = c.Audience
	}
	src := memory.ChatSource(firstNonEmpty(c.Channel, "whatsapp"), firstNonEmpty(c.Account, "bench"), chat, p.Chat, c.ID, time.Time{})
	b := pack.New(work.New(w.Store, work.Options{Mode: work.On}), w.Org, pack.Options{
		Parts:    pack.Every,
		Location: time.UTC,
		// A search in the bench may start a store of its own; waiting for it is
		// not what is measured.
		MemoryWait: 10 * time.Second,
		About: func() string {
			doc, err := w.Org.ReadProfile()
			if err != nil {
				return ""
			}
			return strings.TrimSpace(doc)
		}})
	got, err := b.Build(ctx, pack.Session{ID: "contextbench", Kind: work.Orchestrator, People: []string{p.ID},
		// The operator's own chat, unless others read it too.
		Asker: memory.Asker{Operator: roleOf(w, c) == RoleOperator && chat == p.Chat, Conversation: src.Conversation}})
	return got.Text, err
}
