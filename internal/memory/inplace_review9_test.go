package memory

import (
	"context"
	"testing"
	"time"
)

// The new fact went out (the store has not applied it yet) when the operator
// forgets it: no cancelling, a removal is queued behind it.
func TestInPlaceTheNewFactForgottenAfterItWasSent(t *testing.T) {
	live(t)
	r := inPlaceRig(t)
	r.st.set(func() { r.st.held = true })
	saved, kept := r.inPlaceOfOld(newFact)
	r.runFor(3 * time.Minute)
	t.Log(saved.State, kept, rowOf(t, r, saved.ID).Status)
	r.st.set(func() { r.st.queue = nil }) // the store lost it
	ok, err := r.m.ForgetFact(WithEveryMemory(own()), saved.ID)
	t.Log("forget", ok, err)
	r.st.set(func() { r.st.held = false })
	r.runFor(12 * time.Hour)
	outboxRows(t, r)
	if !r.holds(oldFact) {
		t.Errorf("the new fact never was in the store, and the old one went: %v", r.files())
	}
}

// The same, reworded instead of forgotten, and the rewording is refused.
func TestInPlaceTheNewFactRewordedAfterItWasSent(t *testing.T) {
	live(t)
	r := inPlaceRig(t)
	r.st.set(func() { r.st.held = true })
	saved, _ := r.inPlaceOfOld(newFact)
	r.runFor(3 * time.Minute)
	// The store loses what was sent and refuses both wordings: only the old
	// fact can be left.
	r.st.set(func() {
		r.st.queue = nil
		r.st.refuse = func(c string) int { return max(refusing("half past ten")(c), refusing("ten from March")(c)) }
	})
	ok, err := r.m.Correct(WithEveryMemory(own()), saved.ID, "The harbour desk opens at half past ten.")
	t.Log("correct", ok, err)
	r.st.set(func() { r.st.held = false })
	r.runFor(12 * time.Hour)
	outboxRows(t, r)
	if !r.holds(oldFact) && !r.holds(newFact) {
		t.Errorf("none is left: %v", r.files())
	}
}

// The canonical says what an original says, in its document, and is seen there
// (saved) before that original's turn.
func TestInPlaceSavedBeforeTheOriginalsTurn(t *testing.T) {
	live(t)
	r := newOutRig(t)
	r.st.set(func() { r.st.files[newPath] = newFact })
	saved := r.save("opening", newFact)
	r.pass()
	t.Log(rowOf(t, r, saved.ID).Status)
	r.runFor(10 * time.Minute)
	t.Log(rowOf(t, r, saved.ID).Status)
	kept := r.m.inPlaceOf(WithEveryMemory(context.Background()), newPath, saved)
	t.Log("kept:", kept)
	r.runFor(6 * time.Hour)
	if !r.holds(newFact) {
		t.Errorf("the canonical and the original both went: %v", r.files())
	}
}

// The operator forgets the old fact while its removal waits; the new one is refused.
func TestInPlaceTheOldFactForgottenWhileItWaits(t *testing.T) {
	live(t)
	r := inPlaceRig(t)
	r.st.set(func() { r.st.refuse = refusing("ten from March") })
	r.inPlaceOfOld(newFact)
	ok, err := r.m.ForgetFact(WithEveryMemory(own()), oldPath)
	t.Log("forget", ok, err)
	r.runFor(12 * time.Hour)
	if r.holds(oldFact) {
		t.Errorf("the operator forgot the old fact (%v %v), and it is back: %v", ok, err, r.files())
	}
}
