package pack

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/work/worktest"
	"go.uber.org/zap"
)

var t0 = time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)

// rig is the real record of work and the real local memory, holding rows a
// test wrote with ids and times of its own.
type rig struct {
	t     testing.TB
	st    *store.Store
	clock *worktest.Clock
	rec   *work.Engine
	mem   *memory.Manager
	b     *Builder
}

const rulesText = "# Rules\n\nNever deploy on a Friday.\nAsk before spending."

func newRig(t testing.TB, scopes memory.Scoping) *rig {
	st := worktest.Store(t, ":memory:")
	c := worktest.NewClock()
	f := memory.NewFactory(t.TempDir(), st, zap.NewNop())
	f.UseScopes(scopes)
	t.Cleanup(f.StopAll)
	r := &rig{t: t, st: st, clock: c, rec: worktest.Open(t, st, c), mem: f.For("a", "a")}
	r.b = New(r.rec, r.mem, r.options())
	return r
}

func (r *rig) options() Options {
	return Options{Parts: Every, Now: r.clock.Now, Location: time.UTC,
		Rules: func() string { return rulesText }, About: func() string { return "Runs a small studio." }}
}

func (r *rig) check(err error) {
	r.t.Helper()
	if err != nil {
		r.t.Fatal(err)
	}
}

func ago(d time.Duration) int64 { return t0.Add(-d).Unix() }

func (r *rig) item(it work.Item) {
	r.t.Helper()
	it.V, it.Rev = 1, 1
	if it.Status == "" {
		it.Status = work.Open
	}
	if it.Kind == "" {
		it.Kind = work.KindWork
	}
	doc, _ := json.Marshal(it)
	r.check(r.st.WorkTx(func(t *store.WorkTx) error {
		return t.PutItem(store.WorkItemRow{ID: it.ID, Boundary: it.Boundary, Kind: string(it.Kind), Status: string(it.Status),
			OwnerKind: string(it.Owner.Kind), Rev: 1, LastEventAt: it.LastEvent.At, Doc: string(doc)}, 0)
	}))
}

func (r *rig) event(item, id, audience, what string, at int64) {
	r.t.Helper()
	r.check(r.st.WorkTx(func(t *store.WorkTx) error {
		return t.AddEvent(store.WorkEventRow{EventID: id, ItemID: item, Audience: audience, What: what, At: at})
	}))
}

func (r *rig) note(n work.Note) {
	r.t.Helper()
	n.V, n.Rev = 1, 1
	doc, _ := json.Marshal(n)
	r.check(r.st.WorkTx(func(t *store.WorkTx) error {
		return t.PutNote(store.WorkNoteRow{ID: n.ID, Boundary: n.Boundary, Audience: n.Audience, ItemID: n.Item, Rev: 1,
			CreatedAt: n.CreatedAt, ExpiresAt: n.ExpiresAt, Doc: string(doc)}, 0)
	}))
}

func (r *rig) memory(id, text string, at int64, src memory.Source, tags ...string) {
	r.t.Helper()
	r.check(r.mem.Write(memory.MemoryEntry{ID: id, Role: "fact", Content: text, Tags: tags, Source: src}))
	_, err := r.st.DB().Exec(`UPDATE memory_entries SET created_at = ? WHERE id = ?`, time.Unix(at, 0).UTC(), id)
	r.check(err)
}

func (r *rig) build(s Session) Pack {
	r.t.Helper()
	p, err := r.b.Build(context.Background(), s)
	r.check(err)
	if !p.Valid() {
		r.t.Fatalf("the pack is not valid: %d characters\n%s", size(p.Text), p.Text)
	}
	return p
}

func chat(c, boundary string) memory.Source {
	return memory.Source{Channel: "test", Conversation: c, Audience: c, Boundary: boundary}
}

// desk is the operator's own terminal in a company's directory.
func desk(boundary string) Session {
	return Session{ID: "desk-1", Kind: work.Operator, Asker: memory.Asker{Operator: true}, Boundary: boundary}
}

func asks(conversation string) Session {
	return Session{ID: "loop-1", Kind: work.Loop, Asker: memory.Asker{Conversation: conversation}}
}

// fillWorld writes many rows of every kind, in the order rnd gives.
func (r *rig) fillWorld(rnd *rand.Rand) {
	var rows []func()
	add := func(f func()) { rows = append(rows, f) }
	for i := range 60 {
		it := work.Item{ID: fmt.Sprintf("w_%02d", i), Boundary: "acme", Audience: work.AudienceOperator, Title: fmt.Sprintf("Item number %d", i),
			LastEvent: work.LastEvent{At: ago(time.Duration(i/4) * time.Hour)}}
		switch i % 5 {
		case 0:
			it.Refs = []work.Ref{work.PRRef("acme/site", i)}
		case 1:
			it.Severity = "critical"
		case 2:
			it.Boundary, it.Title = "globex", "Another company's item"
		}
		if i == 8 {
			it.Owner = work.Owner{Kind: work.Operator, Sessions: []string{"desk-1"}}
			it.Refs = []work.Ref{work.PRRef("acme/site", 900)}
			it.Summary, it.NextStep, it.Count = strings.Repeat("What was found so far. ", 90), "Merge it", 34
		}
		add(func() { r.item(it) })
	}
	for i := range 34 {
		add(func() {
			r.event("w_08", fmt.Sprintf("e%02d", i), work.AudienceOperator, fmt.Sprintf("event %d", i), ago(time.Duration(i/3)*time.Minute))
		})
	}
	for i := range 30 {
		n := work.Note{ID: fmt.Sprintf("n_%02d", i), Boundary: "acme", Audience: work.AudienceOperator, Text: fmt.Sprintf("Fact %d holds for some days.", i),
			CreatedAt: ago(time.Duration(i/3) * time.Hour), ExpiresAt: ago(-72 * time.Hour)}
		if i%4 == 0 {
			n.Item = "w_08"
		}
		add(func() { r.note(n) })
	}
	for i := range 40 {
		tags := []string{"work:w_08"}
		if i%3 == 0 {
			tags = []string{TagPinned}
		}
		add(func() {
			r.memory(fmt.Sprintf("m%02d", i), fmt.Sprintf("Memory %d about the site.", i), ago(time.Duration(i/4)*24*time.Hour), chat("test:x", "acme"), tags...)
		})
	}
	rnd.Shuffle(len(rows), func(i, j int) { rows[i], rows[j] = rows[j], rows[i] })
	for _, f := range rows {
		f()
	}
}

// manyMemories writes n memories at once, a few of them pinned or about items.
func (r *rig) manyMemories(n int) {
	r.t.Helper()
	tx, err := r.st.DB().Begin()
	r.check(err)
	for i := range n {
		tags := fmt.Sprintf(`["pr:acme/site#%d"]`, i%5000)
		if i%500 == 0 {
			tags = `["pinned"]`
		}
		_, err := tx.Exec(`INSERT INTO memory_entries (id, agent_id, namespace, role, content, tags, created_at) VALUES (?, 'a', 'a', 'fact', ?, ?, ?)`,
			fmt.Sprintf("m%05d", i), fmt.Sprintf("Memory %d. %s", i, strings.Repeat("Some more words. ", 12)), tags, time.Unix(ago(time.Duration(i)*time.Minute), 0).UTC())
		r.check(err)
	}
	r.check(tx.Commit())
}
