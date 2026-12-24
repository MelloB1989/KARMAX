package memory

import (
	"context"
	"strings"
	"testing"
)

// What a reader makes of a note: dropped with a reason, or facts that last or
// fade, with the note beside them for a while when it tells more.

func (r factsRig) reads(what map[string]Reading) {
	r.m.facts.Read = func(_ context.Context, e MemoryEntry) (Reading, error) { return what[e.Content], nil }
}

func (r factsRig) keep(e MemoryEntry) Saved {
	r.t.Helper()
	got, err := r.m.Save(context.Background(), e)
	if err != nil {
		r.t.Fatal(err)
	}
	r.settle()
	return got
}

// holding is where the store has a text, and for how long.
func (r factsRig) holding(text string) (paths []string, ttl string) {
	r.st.set(func() {
		for p, d := range r.st.last {
			if strings.Contains(r.st.files[p], text) {
				paths = append(paths, p)
				ttl = d.TTL
			}
		}
	})
	return paths, ttl
}

func TestANoteNotWorthKeeping(t *testing.T) {
	r := newFactsRig(t)
	const note = "The nightly build of Kite passed."
	r.reads(map[string]Reading{note: {Drop: "a build ran"}})
	if got := r.keep(fact("kite", note)); got.State != SaveDropped || got.Why != "a build ran" {
		t.Errorf("%+v", got)
	}
	if p, _ := r.holding("nightly"); len(p) != 0 {
		t.Errorf("the store has it at %v", p)
	}
	pinned := fact("kite", note)
	pinned.Pinned = true
	if got := r.keep(pinned); got.State == SaveDropped {
		t.Error("what somebody pinned was dropped")
	}
	if p, _ := r.holding("nightly"); len(p) != 1 {
		t.Errorf("the store has the pinned one at %v", p)
	}
}

// What is dropped still ends what it makes out of date, and only that.
func TestADroppedNoteEndsWhatIsHeld(t *testing.T) {
	r := newFactsRig(t)
	const moved, news = "Kite was moved to birch, as the log says.", "The mailer was moved to cedar, as the log says."
	other := Claim{About: "mailer", What: "host", Value: "cedar", Text: "The mailer runs on cedar.", Kind: KindChanged}
	r.reads(map[string]Reading{moved: {Drop: "logged", Claims: []Claim{host("birch", KindChanged)}}, news: {Drop: "logged", Claims: []Claim{other}}})
	r.alderInStore()
	if got := r.keep(fact("kite", moved)); got.State != SaveQueued {
		t.Errorf("%+v", got)
	}
	r.movedInStore(t)
	if got := r.keep(fact("mailer", news)); got.State != SaveDropped || got.Why != "logged" {
		t.Errorf("%+v", got)
	}
	if p, _ := r.holding("cedar"); len(p) != 0 {
		t.Errorf("news of nothing that is known is at %v", p)
	}

	r = newFactsRig(t) // and what a plain memory says
	r.reads(map[string]Reading{moved: {Drop: "logged", Claims: []Claim{host("birch", KindChanged)}}})
	r.hold("facts/projects/kite.md", "The staging host of Kite is alder.", fact("kite", moved).Source)
	r.m.reconcile = always(VerdictUpdates)
	if got := r.keep(fact("kite", moved)); got.State != SaveQueued {
		t.Errorf("%+v", got)
	}
}

// What lasts is not left to a memory that ends some day.
func TestWhatLastsIsNotTheSameAsWhatEnds(t *testing.T) {
	r := newFactsRig(t)
	r.hold("incidents/2026/12/kite.md", "The staging host of Kite is alder.", ChatSource("chat", "acct", "team", "ana", "m0", r.clock.now()))
	r.m.reconcile = always(VerdictSame)
	fading := host("alder", KindStated)
	fading.Fades = r.clock.now().Add(14 * day)
	r.learn(r.message("bo", fading))
	r.settle()
	if f := r.files(); len(f) != 0 {
		t.Errorf("held already for as long, and written again: %q", f)
	}
	r.learn(r.message("bo", host("alder", KindStated)))
	r.settle()
	if f := r.files(); len(f) != 1 {
		t.Errorf("it lasts, and the store has %q", f)
	}
}

func TestAStoryIsItsFactAndANoteThatEnds(t *testing.T) {
	r := newFactsRig(t)
	const story = "Ana and Bo argued about the hosts of Kite for a week, and in the end Ana chose alder over birch."
	until := r.clock.now().Add(45 * day)
	r.reads(map[string]Reading{story: {Claims: []Claim{host("alder", KindStated)}, Note: until}})
	r.keep(fact("kite", story))
	if p, end := r.holding("argued"); len(p) != 1 || !endsAsAWhole(p[0]) || IsFactPath(p[0]) || end != "45d" && end != "46d" {
		t.Errorf("the story is at %v for %q", p, end)
	}
	if p, end := r.holding("is alder"); len(p) != 1 || !IsFactPath(p[0]) || end != "" {
		t.Errorf("its fact is at %v for %q", p, end)
	}
	r.keep(fact("kite", story))
	if p, _ := r.holding("argued"); len(p) != 1 {
		t.Errorf("told again, it is at %v", p)
	}
}

// What fades is not shown, nor sent again, when its time has passed; a later
// word on the same question that lasts keeps all of it.
func TestAFactFades(t *testing.T) {
	r := newFactsRig(t)
	fading := host("alder", KindStated)
	fading.Fades = r.clock.now().Add(14 * day)
	r.learn(r.message("ana", fading))
	r.settle()
	if p, end := r.holding("alder"); len(p) != 1 || !endsAsAWhole(p[0]) || end != "14d" && end != "15d" {
		t.Errorf("it is at %v for %q", p, end)
	}
	r.clock.advance(13 * day)
	if got := r.ask(); !strings.Contains(got, "alder") {
		t.Errorf("on the day before: %q", got)
	}
	r.clock.advance(2 * day)
	if got := r.ask(); strings.Contains(got, "alder") {
		t.Errorf("two weeks on: %q", got)
	}

	r = newFactsRig(t)
	fading.Fades = r.clock.now().Add(14 * day)
	r.learn(r.message("ana", fading))
	r.clock.advance(day)
	r.learn(r.message("bo", host("birch", KindChanged)))
	r.settle()
	r.clock.advance(60 * day)
	r.moved(t) // with what it was before, which is part of the answer
	if p, end := r.holding("Earlier, until"); len(p) != 1 || end != "" {
		t.Errorf("what was is at %v for %q, want it to stay", p, end)
	}
}

// The same matter in other words is found by its subject and its question.
func TestWhatIsHeldIsFoundByItsSubject(t *testing.T) {
	r := newFactsRig(t)
	r.hold("facts/projects/kite.md", "Kite deploys: nobody may ship after Thursday noon.", ChatSource("chat", "acct", "team", "ana", "m0", r.clock.now()))
	d := &decider{verdict: VerdictNew, p: 1}
	r.m.reconcile = d
	c := Claim{About: "Kite", What: "deploys", Value: "allowed all week", Text: "The team lifted the old limit, any weekday is fine now.", Kind: KindStated}
	r.learn(r.message("ana", c))
	if len(d.shown) != 1 || !strings.Contains(d.shown[0].Text, "Thursday") {
		t.Errorf("compared with %+v", d.shown)
	}
}
