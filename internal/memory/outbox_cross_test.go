package memory

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"
)

// Corrected twice before the first write landed.
func TestZCorrectedTwiceBeforeItLands(t *testing.T) {
	live(t)
	l := newTrue(t)
	const p = "facts/context/kestrel.md"
	add := func(text string, was []string) string {
		e := fact("kestrel", text)
		e.OccurredAt = time.Now()
		if was != nil {
			e.Role, e.ID = roleEdit, p
		}
		id, _ := l.r.o.queue("test-ns", "test", rowFact, p, e, was, nil)
		return id
	}
	l.held = true
	add("Kestrel is in Go.", nil)
	l.r.run(1)
	first := add("Kestrel is in Rust.", []string{"Kestrel is in Go."})
	add("Kestrel is in Zig.", []string{"Kestrel is in Rust."})
	l.r.run(2)
	l.apply()
	l.held = false
	l.r.run(24 * 60)
	st, _ := l.r.o.status()
	if d := l.get(p); st.Unsaved == 0 && strings.Contains(d.content, "is in Go.") {
		t.Errorf("row %v, all saved, and the store has %q", rowOf(t, l.r, first).Status, d.content)
	}
}

// Answers whose standing and end change, with loss and lag, facts on.
func TestZAnswerSim(t *testing.T) {
	t.Cleanup(func() { wallNow = time.Now })
	live(t)
	t.Setenv("KARMAX_MEMORY_FACTS", "on")
	for seed := range int64(25) {
		rnd := rand.New(rand.NewSource(seed))
		l := newTrue(t)
		faults := true
		wallNow = l.r.clock.now // hours pass here, and ends are counted by it
		l.held = true
		l.lose = func() bool { return faults && rnd.Intn(6) == 0 }
		l.fail = func() int {
			if faults && rnd.Intn(6) == 0 {
				return 503
			}
			return 0
		}
		type w struct {
			text, tag string
			end       time.Time
			gone      bool
		}
		want := map[string]w{}
		for i := range 50 {
			k := rnd.Intn(5)
			p := fmt.Sprintf("incidents/2026/12/answers/s%d/a.md", k)
			x := want[p]
			if rnd.Intn(8) == 0 && x.text != "" && !x.gone {
				l.r.o.queue("test-ns", "test", rowAnswer, p, MemoryEntry{ID: p}, []string{x.text}, nil)
				x.gone = true
			} else {
				old := x.text
				x = w{text: fmt.Sprintf("Value %d of %d.", rnd.Intn(3), k), tag: fmt.Sprintf("t%d", rnd.Intn(3)), end: time.Now().Add(time.Duration(5+10*rnd.Intn(3)) * 24 * time.Hour)}
				e := fact("s", x.text)
				e.Tags, e.ExpiresAt, e.OccurredAt = []string{x.tag}, &x.end, time.Now()
				var was []string
				if old != "" && old != x.text {
					was = []string{old}
				}
				l.r.o.queue("test-ns", "test", rowAnswer, p, e, was, nil)
			}
			want[p] = x
			for range rnd.Intn(8) {
				l.r.pass()
				if rnd.Intn(3) == 0 {
					l.apply()
				}
				l.r.clock.advance(time.Minute)
			}
			_ = i
		}
		faults = false
		for range 24 * 60 {
			l.r.pass()
			l.apply()
			l.r.clock.advance(time.Minute)
		}
		if st, _ := l.r.o.status(); st.Unsaved+st.Quarantined != 0 {
			t.Errorf("seed %d: %+v", seed, st)
		}
		for p, x := range want {
			d := l.get(p)
			if x.gone != (d == nil) || d != nil && (d.content != x.text || !strings.Contains(strings.Join(d.tags, ","), x.tag) || time.Unix(d.end, 0).Sub(x.end).Abs() > 26*time.Hour) {
				t.Errorf("seed %d %s want %+v, has %+v", seed, p, x, d)
			}
		}
	}
}
