package memory

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// sameSlot says a fact updates a held one with the same mark ("#slot") in
// its text, and counts its calls and what it was shown.
type sameSlot struct {
	calls, most *int
}

func (d sameSlot) Reconcile(_ context.Context, fact MemoryEntry, held []Candidate) (Decision, error) {
	*d.calls++
	*d.most = max(*d.most, len(held))
	if strings.Contains(fact.Content, "birch") {
		for _, h := range held {
			if strings.Contains(h.Text, "staging host") {
				return Decision{Verdict: VerdictUpdates, Of: h.ID, P: 0.9}, nil
			}
		}
	}
	return Decision{Verdict: VerdictNew}, nil
}

// A change worded otherwise than what it changes, about a thing with many
// facts like it in words, still finds the old answer by what it is about and
// the kind of question; and the model is shown a bounded number of answers.
func TestAChangeFindsTheOldAnswerByItsSubject(t *testing.T) {
	for _, off := range []Rules{0, RuleLinkBySubject} {
		t.Run(fmt.Sprint(off), func(t *testing.T) {
			b := newFacts(t, FactsTold, off)
			calls, most := 0, 0
			b.m.reconcile = sameSlot{&calls, &most}
			b.say("ana", "team", host("alder", KindStated))
			for i := range 24 { // facts of the release pipeline, like the change in words
				b.later(time.Hour)
				b.say("ana", "team", Claim{About: "Kite release pipeline", What: fmt.Sprintf("pipeline step %d", i), Value: fmt.Sprint("step ", i),
					Text: fmt.Sprintf("In the Kite release pipeline the release candidate now runs the step %d check before it stages.", i), Kind: KindStated})
			}
			b.later(time.Hour)
			b.say("bo", "team", Claim{About: "Kite release pipeline", What: "where it stages", Value: "birch",
				Text: "From now on the Kite release pipeline stages the release candidate on birch.", Kind: KindChanged})
			got := b.ask("What is the staging host of Kite?", inChat("ana", "team"))
			found := strings.Contains(got, "no longer so") || strings.Contains(got, "Earlier")
			if found != (off == 0) {
				t.Errorf("off %d: the old answer was ended: %v\n%s", off, found, got)
			}
			if most > askedAbout+askedLinked+askedNear {
				t.Errorf("the model was shown %d answers at once", most)
			}
			t.Log(got)
			t.Logf("%d model calls for %d claims, at most %d answers shown", calls, 26, most)
		})
	}
}
