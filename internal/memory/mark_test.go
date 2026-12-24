package memory

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// slotDecider says a note updates a held memory about the same thing ("the
// Kite host"), and is the same as one that says the same value.
type slotDecider struct{ calls *int }

func (d slotDecider) Reconcile(_ context.Context, fact MemoryEntry, held []Candidate) (Decision, error) {
	*d.calls++
	for _, h := range held {
		if strings.Contains(h.Text, "Kite") && strings.Contains(fact.Content, "Kite") {
			if strings.Contains(h.Text, "birch") == strings.Contains(fact.Content, "birch") {
				return Decision{Verdict: VerdictSame, Of: h.ID, P: 0.95}, nil
			}
			return Decision{Verdict: VerdictUpdates, Of: h.ID, P: 0.95}, nil
		}
	}
	return Decision{Verdict: VerdictNew}, nil
}

// KARMAX_MEMORY_FACTS=mark: a note is kept as it is, the one it makes out of
// date is marked and ended, and a repeat in nearly the same words is not kept
// again, without asking the model.
func TestMarkKeepsNotesAndMarksWhatIsOld(t *testing.T) {
	for _, off := range []Rules{0, RuleNearRepeat} {
		t.Run(fmt.Sprint(off), func(t *testing.T) {
			r := newFactsRig(t)
			r.m.facts.Mode, r.m.facts.off = FactsMark, off
			reads := 0
			r.m.facts.Read = func(context.Context, MemoryEntry) (Reading, error) { reads++; return Reading{Drop: "nothing"}, nil }
			calls := 0
			r.m.reconcile = slotDecider{&calls}
			src := func(id string) Source { return ChatSource("chat", "acct", "team", "ana", id, r.clock.now()) }
			note := func(id, text string) MemoryEntry {
				return MemoryEntry{Role: "system", Content: text, Category: "context", Importance: 3, OccurredAt: r.clock.now(), Source: src(id)}
			}
			const old, again, moved = "Kite stages its release candidates on alder, the small host.", "Kite stages its release candidates on alder, the small host!", "From now on Kite stages on birch."
			r.keep(note("m1", old))
			r.clock.advance(day)
			before := calls
			if got := r.keep(note("m2", again)); (got.State == SaveSame) != true {
				t.Errorf("a repeat is kept again: %+v", got)
			}
			if asked := calls > before; asked != (off != 0) {
				t.Errorf("off %d: the model was asked of a repeat: %v", off, asked)
			}
			r.clock.advance(day)
			r.keep(note("m3", moved))
			if p, _ := r.holding("birch"); len(p) == 0 {
				t.Error("the new note is not kept as it is")
			}
			got := r.recall("Where does Kite stage?", TheOperator)
			if !strings.Contains(got, noLonger) || !strings.Contains(got, "alder") {
				t.Errorf("the old note is not marked: %q", got)
			}
			if reads != 0 {
				t.Errorf("a note was taken apart %d times", reads)
			}
			if err := r.m.Learn(context.Background(), r.message("ana", host("oak", KindStated))); err != ErrFactsOff {
				t.Errorf("Learn: %v", err)
			}
		})
	}
}
