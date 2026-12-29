package memory

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// A fact is forgotten and said again before the store has applied the forget.
func TestZSaidAgainBeforeTheForgetLands(t *testing.T) {
	live(t)
	for _, other := range []bool{false, true} {
		l := newTrue(t)
		const p, text = "facts/context/kestrel.md", "Kestrel is in Go."
		e := fact("kestrel", text)
		e.OccurredAt = time.Now()
		l.r.o.queue("test-ns", "test", rowFact, p, e, nil, nil)
		if other {
			o := fact("kestrel", "Kestrel ships on Friday.")
			l.r.o.queue("test-ns", "test", rowFact, p, o, nil, nil)
		}
		l.r.run(60)
		l.held = true
		l.r.o.queue("test-ns", "test", rowFact, p, MemoryEntry{ID: p}, []string{text}, nil)
		l.r.run(1)
		if len(l.queue) != 1 {
			t.Fatal("the forget did not go")
		}
		id, _ := l.r.o.queue("test-ns", "test", rowFact, p, e, nil, nil)
		l.r.run(1)
		l.apply() // a minute late, as GitLoom is
		l.held = false
		l.r.run(24 * 60)
		doc := ""
		if d := l.get(p); d != nil {
			doc = d.content
		}
		if x := rowOf(t, l.r, id); x.Status == store.OutboxSaved && !strings.Contains(doc, text) {
			t.Errorf("other=%v: said again and saved, and the store has %q", other, doc)
		}
	}
}

// The same through the manager's own calls.
func TestZSaidAgainThroughTheManager(t *testing.T) {
	live(t)
	l := newTrue(t)
	const text = "Kestrel is in Go."
	id := l.r.save("kestrel", text).ID
	l.r.run(60)
	l.held = true
	if err := l.r.m.Forget(WithEveryMemory(context.Background()), id); err != nil {
		t.Fatal(err)
	}
	l.r.run(1)
	again := l.r.save("kestrel", text).ID
	l.r.run(1)
	l.apply()
	l.held = false
	l.r.run(24 * 60)
	if x, d := rowOf(t, l.r, again), l.get(kpath); x.Status == store.OutboxSaved && d == nil {
		t.Error("saved, and the store has no document")
	}
}
