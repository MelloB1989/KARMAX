package memory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// What a mark says holds through every way to edit a note, before the note is
// compared again and after it.
func TestAnEditKeepsTheMarks(t *testing.T) {
	ctx := context.Background()
	const more = " The rack is grey."
	ways := map[string]func(b markBench, path, was, is string) error{
		"update": func(b markBench, path, _, is string) error { return b.m.Update(WithEveryMemory(ctx), path, is) },
		"correct": func(b markBench, path, _, is string) error {
			_, err := b.m.Correct(WithEveryMemory(ctx), path, is)
			return err
		},
		"replace": func(b markBench, path, was, is string) error {
			_, err := b.m.ReplaceFact(WithEveryMemory(ctx), path, was, b.note("m9", is, b.clock.now()))
			return err
		},
	}
	for name, edit := range ways {
		for what, c := range map[string]struct {
			which, was, is string
			calls          bool
			now, old       string
		}{
			"other words beside the older": {"alder", onAlder, onAlder + more, false, "birch", "alder"},
			"other words beside the newer": {"birch", onBirch, onBirch + more, false, "birch", "alder"},
			"the older reworded":           {"alder", onAlder, "Kite stages on alder, in the north rack.", true, "birch", "alder"},
			"the newer reworded":           {"birch", onBirch, "Kite stages on birch, in the north rack.", true, "birch", "alder"},
			"the newer means another":      {"birch", onBirch, "Kite stages on cedar now.", true, "cedar", "alder"},
		} {
			t.Run(name+"/"+what, func(t *testing.T) {
				if name == "replace" && c.which == "alder" && c.calls {
					t.Skip("the new words are said today, so they are the newer ones")
				}
				b := newMarks(t)
				at := b.clock.now()
				b.say("m1", onAlder, at.Add(-3*day))
				b.say("m2", onBirch, at.Add(-day))
				b.compared()
				b.tells("birch", "alder")
				paths, _ := b.holding(c.which)
				if err := edit(b, paths[0], c.was, c.is); err != nil {
					t.Fatal(err)
				}
				b.settle()
				if got := leaks(b.recall(kiteAsk, TheOperator)); len(got) > 0 && !(name == "correct" && c.which == "alder") {
					t.Errorf("before it is compared again: %q", got)
				}
				b.compared()
				if name != "correct" || c.which != "alder" { // which says the old note is right as of today
					b.tells(c.now, c.old)
				}
				rows, err := b.db.MarksOn([]string{docKey(b.m.namespace, paths[0])})
				if err != nil || slices.ContainsFunc(rows, func(r store.MarkRow) bool { return r.Kind == store.MarkEdited }) {
					t.Errorf("marks still wait: %+v, %v", rows, err)
				}
			})
		}
	}
}

// A changed note is not compared while there is no model, and what was known of
// it holds that long.
func TestAnEditWithTheModelAway(t *testing.T) {
	b := newMarks(t)
	at := b.clock.now()
	b.say("m1", onAlder, at.Add(-3*day))
	b.say("m2", onBirch, at.Add(-day))
	b.compared()
	b.j.down = true
	paths, _ := b.holding("birch")
	if err := b.m.Update(WithEveryMemory(context.Background()), paths[0], "Kite stages on birch, in the north rack."); err != nil {
		t.Fatal(err)
	}
	b.settle()
	_ = b.m.SettleFacts(context.Background())
	if got := leaks(b.recall(kiteAsk, TheOperator)); len(got) > 0 {
		t.Errorf("told as current: %q", got)
	}
	b.j.down = false
	b.clock.advance(time.Hour)
	b.compared()
	b.tells("birch", "alder")
}

// An edit cut off by a crash leaves the marks right, whether it was written or
// not.
func TestACrashInAnEdit(t *testing.T) {
	for _, written := range []bool{false, true} {
		t.Run(fmt.Sprint("written ", written), func(t *testing.T) {
			ctx := context.Background()
			b := newMarks(t)
			at := b.clock.now()
			b.say("m1", onAlder, at.Add(-3*day))
			b.say("m2", onBirch, at.Add(-day))
			b.compared()
			paths, _ := b.holding("birch")
			const is = "Kite stages on birch, in the north rack."
			b.m.editing(ctx, paths[0], is, time.Time{}, nil, false) // and nothing after it
			if written {
				b.st.set(func() { b.st.files[paths[0]] = strings.Replace(b.st.files[paths[0]], onBirch, is, 1) })
			}
			if got := leaks(b.recall(kiteAsk, TheOperator)); len(got) > 0 {
				t.Errorf("after the crash: %q", got)
			}
			b.clock.advance(pendingCap + time.Hour)
			b.compared()
			b.tells("birch", "alder")
			rows, err := b.db.SaidIn([]string{docKey(b.m.namespace, paths[0])})
			if err != nil || len(rows) != 1 || rows[0].Open != 0 {
				t.Errorf("notes %+v, %v", rows, err)
			}
		})
	}
}

// What another company says never marks this one's notes, nor is it held back
// for them.
func TestMarksStayInACompany(t *testing.T) {
	b := newMarks(t)
	at := b.clock.now()
	from := func(id, chat, company, text string, at time.Time) MemoryEntry {
		e := b.note(id, text, at)
		e.Source = ChatSource("chat", "acct", chat, "ana", id, at)
		e.Source.Audience, e.Source.Boundary = AudienceBoundary, company
		return e
	}
	b.keep(from("m1", "team", "north", onAlder, at.Add(-3*day)))
	b.keep(from("m2", "south", "south", onBirch, at.Add(-2*day)))
	b.compared()
	rows, err := b.db.MarksSince(b.m.namespace, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		src, err := b.m.factSources([]string{r.Old.Path, r.New.Path})
		if err != nil {
			t.Fatal(err)
		}
		of := func(s store.MarkSide) string { return src[s.Doc][s.Fact][0].Boundary }
		if of(r.Old) != of(r.New) {
			t.Errorf("%s of %s marks %s of %s", r.New.Text, of(r.New), r.Old.Text, of(r.Old))
		}
	}
	if s := b.keep(from("m3", "south", "south", onAlder, at.Add(-day))); s.State == SaveSame {
		t.Errorf("held back for another company's note: %+v", s)
	}
}

// The questions the reading path asks of the marks use an index.
func TestMarksAreFoundByIndex(t *testing.T) {
	b := newMarks(t)
	for _, q := range []string{
		"SELECT 1 FROM memory_marks WHERE namespace = 'n' AND kind = 'outdated' AND undone = 0 LIMIT 1",
		"SELECT * FROM memory_marks WHERE old_doc IN ('a','b') OR new_doc IN ('a','b')",
		"SELECT * FROM memory_said WHERE doc IN ('a','b')",
	} {
		rows, err := b.db.DB().Query("EXPLAIN QUERY PLAN " + q)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var a, c, d int
			var how string
			if err := rows.Scan(&a, &c, &d, &how); err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(how, "SCAN") {
				t.Errorf("%s: %s", q, how)
			}
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			t.Fatal(err)
		}
	}
}

// TestMarksTiming times a save and a search beside 10,000 notes and 2,000 marks.
// KARMAX_TIMING=1 runs it.
func TestMarksTiming(t *testing.T) {
	if os.Getenv("KARMAX_TIMING") == "" {
		t.Skip("KARMAX_TIMING is not set")
	}
	for _, mode := range []FactsMode{FactsOff, FactsMark} {
		b := newMarks(t)
		b.m.facts.Mode = mode
		at := b.clock.now()
		b.say("m1", onAlder, at.Add(-3*day))
		b.say("m2", onBirch, at.Add(-day))
		b.compared()
		c := store.NoteChange{Namespace: b.m.namespace, Seen: -1, At: at.UnixMilli()}
		side := func(i int) store.MarkSide {
			path := fmt.Sprintf("facts/context/n%d.md", i)
			text := fmt.Sprintf("Shed %d holds %d crates.", i/2, i)
			doc := docKey(b.m.namespace, path)
			c.Said = append(c.Said, store.SaidRow{ID: saidID(doc, factHash(text)), Namespace: b.m.namespace, Doc: doc, Path: path, Fact: factHash(text), At: at.Add(time.Duration(i-20000) * time.Minute).UnixMilli()})
			b.st.files[path] = text
			return store.MarkSide{Doc: doc, Path: path, Fact: factHash(text), Text: text, At: c.Said[len(c.Said)-1].At}
		}
		b.st.set(func() {
			for i := 0; i < 10000; i += 2 {
				r := store.MarkRow{Namespace: b.m.namespace, Kind: store.MarkOutdated, Old: side(i), New: side(i + 1), At: c.At}
				if r.ID = markID(r); i < 4000 {
					c.Marks = append(c.Marks, r)
				}
			}
		})
		if err := b.db.SaveNoteChange(c); err != nil {
			t.Fatal(err)
		}
		times := func(n int, do func(i int)) string {
			all := make([]time.Duration, n)
			for i := range all {
				from := time.Now()
				do(i)
				all[i] = time.Since(from)
			}
			slices.Sort(all)
			return fmt.Sprintf("median %v, slowest %v", all[n/2].Round(10*time.Microsecond), all[n-1].Round(10*time.Microsecond))
		}
		t.Logf("mode %v: search %s", mode, times(50, func(int) { b.recall(kiteAsk, TheOperator) }))
		t.Logf("mode %v: save   %s", mode, times(50, func(i int) { b.say(fmt.Sprint("t", i), fmt.Sprintf("Barn %d is painted.", i), at) }))
	}
}

// A note that says a held one again in other words is kept, and news that ends
// the one ends the other, though the model is shown only one of them.
func TestWhatSaysTheSameEndsWithIt(t *testing.T) {
	b := newMarks(t)
	at := b.clock.now()
	again := "The shop's Kite candidates are staged on alder."
	b.say("m1", onAlder, at.Add(-3*day))
	if s := b.say("m2", again, at.Add(-2*day)); s.State == SaveSame || s.State == SaveReplaced {
		t.Errorf("a repeat in other words: %+v", s)
	}
	b.compared()
	b.j.hide = "The shop's"
	b.say("m3", onBirch, at.Add(-day))
	b.compared()
	b.tells("birch", "alder")
	all, err := b.m.Marks(time.Time{}, 10)
	if err != nil || len(all) != 2 || all[0].Kind != store.MarkOutdated || all[1].Kind != store.MarkOutdated {
		t.Errorf("marks %+v, %v", all, err)
	}
}
