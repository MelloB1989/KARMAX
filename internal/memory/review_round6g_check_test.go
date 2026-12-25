package memory

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// A removal waits for a replacement the store keeps losing, beside a note to
// the same document: the note goes, and the sender does not look again once
// a second while the removal waits.
func TestYHoldLooksAgainSlowly(t *testing.T) {
	live(t)
	l := newTrue(t)
	r := l.r
	const a, b = "facts/context/a.md", "facts/context/b.md"
	l.docs[a] = &tdoc{content: "Old A."}
	zlose = func(p string) bool { return p == b } // the replacement never arrives
	defer func() { zlose = nil }()
	id := zq(t, r, b, zf(r, "New A."))
	zq(t, r, a, MemoryEntry{ID: a, After: id}, "Old A.")
	r.run(3)
	zq(t, r, a, zf(r, "Ordinary note."))
	passes, short := 0, 0
	end := r.clock.now().Add(30 * time.Minute)
	for r.clock.now().Before(end) {
		next, _ := r.o.pass(context.Background(), false)
		passes++
		if next < 5*time.Second {
			short++
		}
		r.clock.advance(min(max(next, time.Second), time.Minute))
	}
	t.Logf("in 30 minutes: %d passes, %d of them said to look again within 5s; %d requests", passes, short, l.reqs)
	if d := l.get(a); d == nil || !strings.Contains(d.content, "Ordinary") || !strings.Contains(d.content, "Old A.") {
		t.Errorf("a holds %+v; want the note, and the old fact until its replacement arrives", d)
	}
	if short > 60 {
		t.Errorf("the sender looked again within 5s %d times in 30 minutes", short)
	}
}

// A note that has ended is not read any more, and the store has it still: a
// removal takes it out there too, and is not done before.
func TestYEndedNoteIsRemovedFromTheStore(t *testing.T) {
	live(t)
	l := newTrue(t)
	r := l.r
	wallNow = r.clock.now
	defer func() { wallNow = time.Now }()
	const whole, part = "incidents/2026/12/bo.md", "incidents/2026/12/key.md"
	end := r.clock.now().Add(-90 * 24 * time.Hour)
	l.docs[whole] = &tdoc{content: "Bo is on leave.", occ: end.Add(-time.Hour).Unix(), end: end.Unix()}
	l.docs[part] = &tdoc{content: "Asha has the key.\n\n## Kite\n\nKite is quiet.", occ: end.Add(-time.Hour).Unix(), end: end.Unix()}
	a := zq(t, r, whole, MemoryEntry{ID: whole}, "Bo is on leave.")
	b := zq(t, r, part, MemoryEntry{ID: part + "#kite"}, sectionFact("Kite", "Kite is quiet."))
	r.run(2 * 3600)
	if d := l.get(whole); d != nil {
		t.Errorf("the ended note is still there: %q", d.content)
	}
	if d := l.get(part); d != nil && strings.Contains(d.content, "quiet") {
		t.Errorf("the ended section is still there: %q", d.content)
	}
	for _, id := range []string{a, b} {
		if by, err := r.db.MemoryOutboxByID(id); err != nil || len(by) != 1 || by[0].Status != store.OutboxSaved {
			t.Errorf("row %s: %+v %v", id, by, err)
		}
	}
}
