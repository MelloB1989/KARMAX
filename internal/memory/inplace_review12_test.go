package memory

import (
	"context"
	"testing"
	"time"
)

const boFact = "Bo is in Goa until May."

var twoFacts = "Lead line.\n\n## Desk\n\n" + oldFact + "\n\n## Bo\n\n" + boFact

// Two facts of one document wait for a canonical that is refused; the operator
// forgets ONE of them by its section.
func TestInPlaceOneOfTwoWaitingForgottenTheOtherStays(t *testing.T) {
	live(t)
	r := newOutRig(t)
	r.st.set(func() { r.st.files[oldPath] = twoFacts; r.st.refuse = refusing("ten from March") })
	_, kept, err := r.m.SaveInPlaceOf(WithEveryMemory(context.Background()), fact("opening", newFact), oldPath+"#desk", oldPath+"#bo")
	t.Log(kept, err)
	outboxRows(t, r)
	ok, err := r.m.ForgetFact(WithEveryMemory(own()), oldPath+"#desk")
	t.Log("forget", ok, err)
	r.runFor(12 * time.Hour)
	t.Log(r.files())
	if !r.holds(boFact) {
		t.Errorf("the other fact went")
	}
	if r.holds(oldFact) {
		t.Errorf("the forgotten fact is back")
	}
}

// All facts of a document wait; the document is forgotten by its path, which
// ForgetFact refuses for a document of several facts.
func TestInPlaceADocumentOfSeveralIsNotForgottenWhileItsFactsWait(t *testing.T) {
	live(t)
	for _, waiting := range []bool{false, true} {
		r := newOutRig(t)
		r.st.set(func() {
			r.st.files[oldPath] = "## Desk\n\n" + oldFact + "\n\n## Bo\n\n" + boFact
			r.st.refuse = refusing("ten from March")
		})
		if waiting {
			_, kept, err := r.m.SaveInPlaceOf(WithEveryMemory(context.Background()), fact("opening", newFact), oldPath+"#desk", oldPath+"#bo")
			t.Log(kept, err)
		}
		ok, err := r.m.ForgetFact(WithEveryMemory(own()), oldPath)
		t.Log("waiting", waiting, "forget the document:", ok, err)
		outboxRows(t, r)
		r.runFor(12 * time.Hour)
		t.Log(r.files())
		if !ok && err == nil && !r.holds(boFact) || ok {
			t.Errorf("waiting=%v: a document of several facts went: ok=%v, Bo there=%v, desk there=%v", waiting, ok, r.holds(boFact), r.holds(oldFact))
		}
	}
}

// Two sections say the same words; both wait. One is forgotten.
func TestInPlaceOneOfTwoEqualWaitingFactsForgotten(t *testing.T) {
	live(t)
	r := newOutRig(t)
	r.st.set(func() {
		r.st.files[oldPath] = "Lead line.\n\n## Desk\n\n" + oldFact + "\n\n## Counter\n\n" + oldFact
		r.st.refuse = refusing("ten from March")
	})
	_, kept, err := r.m.SaveInPlaceOf(WithEveryMemory(context.Background()), fact("opening", newFact), oldPath+"#desk", oldPath+"#counter")
	t.Log(kept, err)
	ok, err := r.m.ForgetFact(WithEveryMemory(own()), oldPath+"#desk")
	t.Log("forget", ok, err)
	outboxRows(t, r)
	r.runFor(12 * time.Hour)
	t.Log("equal fact under the other header there:", r.holds("## Counter"), r.files())
	if !r.holds("Lead line.") {
		t.Errorf("more than the two went")
	}
}

// Only one of the two equal ones waits, and the OTHER, visible one is forgotten.
func TestInPlaceTheVisibleOfTwoEqualFactsForgotten(t *testing.T) {
	live(t)
	r := newOutRig(t)
	r.st.set(func() {
		r.st.files[oldPath] = "Lead line.\n\n## Desk\n\n" + oldFact + "\n\n## Counter\n\n" + oldFact
		r.st.refuse = refusing("ten from March")
	})
	_, kept, err := r.m.SaveInPlaceOf(WithEveryMemory(context.Background()), fact("opening", newFact), oldPath+"#desk")
	t.Log(kept, err)
	ok, err := r.m.ForgetFact(WithEveryMemory(own()), oldPath+"#counter")
	t.Log("forget", ok, err)
	outboxRows(t, r)
	r.runFor(12 * time.Hour)
	t.Log(r.files())
	if !r.holds("## Desk") {
		t.Errorf("the one that waited went without its replacement")
	}
}

// As the tool does it: what the operator may name, then the forget.
func TestInPlaceTheOperatorSeesAWaitingFact(t *testing.T) {
	live(t)
	r := inPlaceRig(t)
	r.st.set(func() { r.st.refuse = refusing("ten from March") })
	r.inPlaceOfOld(newFact)
	sees, err := r.m.As(TheOperator).Sees(own(), oldPath)
	t.Log("the operator sees it by its id:", sees, err)
	if !sees {
		t.Errorf("memory.forget answers that nothing is there and never reaches ForgetFact")
	}
	r.runFor(12 * time.Hour)
	t.Log("the old fact is there again:", r.holds(oldFact))
}

// The old fact is itself on its way, named by its row.
func TestInPlaceTheOldFactForgottenByItsRow(t *testing.T) {
	live(t)
	r := newOutRig(t)
	r.st.set(func() { r.st.refuse = refusing("ten from March") })
	old := r.save("harbour", oldFact)
	_, kept, err := r.m.SaveInPlaceOf(WithEveryMemory(context.Background()), fact("opening", newFact), old.ID)
	t.Log(kept, err)
	ok, err := r.m.ForgetFact(WithEveryMemory(own()), old.ID)
	t.Log("forget", ok, err)
	outboxRows(t, r)
	r.runFor(12 * time.Hour)
	if r.holds(oldFact) {
		t.Errorf("forgotten (%v %v) and back: %v", ok, err, r.files())
	}
}

// The same words under two people's headers are two facts. Both wait; one is
// forgotten, and the canonical is refused.
func TestInPlaceTheSameWordsOfTwoPeople(t *testing.T) {
	live(t)
	r := newOutRig(t)
	r.st.set(func() {
		r.st.files[oldPath] = "Lead line.\n\n## Asha\n\nIs on leave until Monday.\n\n## Bo\n\nIs on leave until Monday."
		r.st.refuse = refusing("ten from March")
	})
	_, kept, err := r.m.SaveInPlaceOf(WithEveryMemory(context.Background()), fact("opening", newFact), oldPath+"#asha", oldPath+"#bo")
	t.Log(kept, err)
	ok, err := r.m.ForgetFact(WithEveryMemory(own()), oldPath+"#asha")
	t.Log("forget Asha's", ok, err)
	r.runFor(12 * time.Hour)
	t.Log(r.files())
	if r.holds("## Asha") {
		t.Errorf("the forgotten one is back")
	}
	if !r.holds("## Bo") {
		t.Errorf("Bo's, which nobody forgot, went, and what was to take its place was refused")
	}
}
