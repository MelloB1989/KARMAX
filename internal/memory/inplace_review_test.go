package memory

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

const newPath = "facts/context/opening.md"

func refusing(words string) func(string) int {
	return func(c string) int {
		if strings.Contains(c, words) {
			return http.StatusUnprocessableEntity
		}
		return 0
	}
}

// 1. The old fact is still on its way itself (the store was down) when it is

// replaced, and the store refuses the replacement.

func TestInPlaceTheOldFactsOwnWriteIsNotCancelled(t *testing.T) {
	live(t)
	r := newOutRig(t)
	r.st.set(func() { r.st.refuse = refusing("ten from March") })
	old := r.save("harbour", oldFact)
	_, kept, err := r.m.SaveInPlaceOf(WithEveryMemory(context.Background()), fact("opening", newFact), old.ID)
	t.Log(kept, err)
	r.runFor(6 * time.Hour)
	if !r.holds(oldFact) {
		t.Errorf("neither fact is in the store: %v", r.files())
	}
}

// 2. The operator forgets the new fact while the removal of the old one waits.

func TestInPlaceTheNewFactForgottenWhileTheOldWaits(t *testing.T) {
	live(t)
	r := inPlaceRig(t)
	r.st.set(func() { r.st.held = true })
	saved, kept := r.inPlaceOfOld(newFact)
	t.Log(saved, kept)
	ok, err := r.m.ForgetFact(WithEveryMemory(own()), saved.ID)
	t.Log("forget", ok, err)
	r.st.set(func() { r.st.held = false })
	r.st.apply()
	r.runFor(6 * time.Hour)
	if !r.holds(oldFact) {
		t.Errorf("the new fact was never in the store, and the old one went: %v", r.files())
	}
}

// 3. The new fact was forgotten before the removal is asked for (merge: many ids, seconds apart).

func TestInPlaceTheNewFactForgottenBetweenTheCalls(t *testing.T) {
	live(t)
	r := inPlaceRig(t)
	saved := r.save("opening", newFact)
	if ok, err := r.m.ForgetFact(WithEveryMemory(own()), saved.ID); !ok || err != nil {
		t.Fatal(ok, err)
	}
	t.Log(r.m.inPlaceOf(WithEveryMemory(context.Background()), oldPath, saved))
	r.runFor(6 * time.Hour)
	if !r.holds(oldFact) {
		t.Errorf("nothing took its place, and the old fact went: %v", r.files())
	}
}

// 4. The new fact is in the store already, in the document the old one is in:

// what memory.ingest itself says to do ("call again with replaces=").

func TestInPlaceTheNewFactInTheSameDocument(t *testing.T) {
	live(t)
	r := newOutRig(t)
	for _, f := range []string{"Lead fact about lunch.", oldFact, newFact} {
		r.save("kestrel", f)
		r.settle()
	}
	doc := r.st.doc(kpath)
	t.Log(doc)
	r.m.reconcile, r.m.reconcileCfg.Merge = &decider{verdict: VerdictSame, of: "ten from March", p: 1}, true
	for _, h := range []string{kpath + "#" + serverSlug(sectionHeaders(doc)[0])} {
		e, _ := r.m.load(context.Background(), h)
		t.Log(h, e)
		saved, kept, err := r.m.SaveInPlaceOf(WithEveryMemory(context.Background()), fact("kestrel", newFact), h)
		t.Logf("%+v %v %v", saved, kept, err)
	}
	r.settle()
	if got := r.st.doc(kpath); strings.Contains(got, "nine") {
		t.Errorf("the old fact stays for ever beside the new one:\n%s", got)
	}
}

// 5. The save replaces ANOTHER section of the same document.

func TestInPlaceTheSaveReplacedAnotherSection(t *testing.T) {
	live(t)
	r := newOutRig(t)
	for _, f := range []string{"Lead fact about lunch.", oldFact, "The harbour desk opens at half past nine."} {
		r.save("kestrel", f)
		r.settle()
	}
	doc := r.st.doc(kpath)
	r.m.reconcile, r.m.reconcileCfg.Merge = &decider{verdict: VerdictUpdates, of: "half past nine", p: 1}, true
	h := kpath + "#" + serverSlug(sectionHeaders(doc)[0])
	saved, kept, err := r.m.SaveInPlaceOf(WithEveryMemory(context.Background()), fact("kestrel", newFact), h)
	t.Logf("%s %+v %v %v", h, saved, kept, err)
	r.settle()
	if got := r.st.doc(kpath); kept[0] == nil && strings.Contains(got, oldFact) {
		t.Errorf("said to be going, and it stays:\n%s", got)
	}
}

// 6. A how-to is the operator's to forget; replaces= must not get round it.

func TestInPlaceAHowto(t *testing.T) {
	live(t)
	r := newOutRig(t)
	p := howtoDir + "deploy.md"
	if !IsHowtoPath(p) {
		t.Skip("path")
	}
	r.st.set(func() { r.st.files[p] = "# Deploy\n\nWhen to use: a release\n\n1. Build\n2. Ship" })
	saved, kept, err := r.m.SaveInPlaceOf(WithEveryMemory(context.Background()), fact("opening", newFact), p)
	t.Log(saved, kept, err)
	r.settle()
	if r.st.doc(p) == "" {
		t.Error("a how-to went, for an asker who is not the operator")
	}
}

// 7. Two loops replace the same old fact; the second new one is refused.

func TestInPlaceTwoLoops(t *testing.T) {
	live(t)
	r := inPlaceRig(t)
	r.st.set(func() { r.st.refuse = refusing("eleven") })
	_, k1 := r.inPlaceOfOld(newFact)
	_, k2, err := r.m.SaveInPlaceOf(WithEveryMemory(context.Background()), fact("summer", "The harbour desk opens at eleven."), oldPath)
	t.Log(k1, k2, err)
	r.runFor(6 * time.Hour)
	if !r.holds(newFact) {
		t.Errorf("%v", r.files())
	}
	un, _ := r.o.unsaved("test-ns")
	for _, u := range un {
		t.Log("left", u.Path, u.Status, u.was)
	}
}

// 8. Memory loops update a chain: old -> new -> newer, with new refused / newer refused.

func TestInPlaceAChain(t *testing.T) {
	const newer = "The harbour desk opens at eleven."
	for _, bad := range []string{"ten from March", "eleven", "harbour desk opens at t", "opens at"} {
		live(t)
		r := inPlaceRig(t)
		r.st.set(func() { r.st.refuse = refusing(bad) })
		saved, kept := r.inPlaceOfOld(newFact)
		_, k2, err := r.m.SaveInPlaceOf(WithEveryMemory(context.Background()), fact("summer", newer), saved.ID)
		r.runFor(6 * time.Hour)
		if !r.holds(oldFact) && !r.holds(newFact) && !r.holds(newer) {
			t.Errorf("refusing %q: nothing is left (%v %v %v): %v", bad, kept, k2, err, r.files())
		}
		t.Logf("refusing %q: %v", bad, r.files())
	}
}

// 9. The new fact ends before the store takes it.

func TestInPlaceTheNewFactEnds(t *testing.T) {
	live(t)
	r := inPlaceRig(t)
	wallNow = r.clock.now
	defer func() { wallNow = time.Now }()
	r.st.set(func() { r.st.held = true })
	e := fact("opening", "The harbour desk is closed today.")
	x := r.clock.now().Add(3 * time.Hour)
	e.ExpiresAt = &x
	saved, kept, err := r.m.SaveInPlaceOf(WithEveryMemory(context.Background()), e, oldPath)
	t.Log(saved, kept, err)
	r.runFor(5 * time.Hour)
	r.st.set(func() { r.st.held, r.st.queue = false, nil })
	r.runFor(5 * time.Hour)
	if !r.holds(oldFact) {
		t.Errorf("the new fact never got to the store, and the old one went: %v", r.files())
	}
}

// 10. The first loop's new fact is refused, the second's is not.

func TestInPlaceTwoLoopsTheFirstRefused(t *testing.T) {
	live(t)
	r := inPlaceRig(t)
	r.st.set(func() { r.st.refuse = refusing("ten from March") })
	r.inPlaceOfOld(newFact)
	_, k2, err := r.m.SaveInPlaceOf(WithEveryMemory(context.Background()), fact("summer", "The harbour desk opens at eleven."), oldPath)
	t.Log(k2, err)
	r.runFor(6 * time.Hour)
	if r.holds(oldFact) {
		t.Errorf("the old fact stays beside the second loop's: %v", r.files())
	}
}

// 11. A merge takes its canonical back (no original may go) while another

// loop's removal waits for that canonical.

func TestInPlaceACanonicalTakenBack(t *testing.T) {
	live(t)
	r := inPlaceRig(t)
	r.st.set(func() { r.st.held = true })
	canon := r.save("opening", newFact)
	r.m.reconcile, r.m.reconcileCfg.Merge = &decider{verdict: VerdictSame, of: "ten from March", p: 1}, true
	saved, kept := r.inPlaceOfOld(newFact) // the other loop says the same
	t.Logf("%+v %v", saved, kept)
	r.m.ForgetFact(WithEveryMemory(context.Background()), canon.ID)
	r.st.set(func() { r.st.held = false })
	r.st.apply()
	r.runFor(6 * time.Hour)
	if !r.holds(oldFact) && !r.holds(newFact) {
		t.Errorf("neither is left: %v", r.files())
	}
}

// Real store: the plain way, and a slow, refused one can not be made there.

func own() context.Context { return WithOwnToken(context.Background()) }

// The replacement is refused: the old fact is in the store, and can it be recalled?

func TestInPlaceTheOldFactIsRecalledAfterARefusal(t *testing.T) {
	live(t)
	r := inPlaceRig(t)
	r.st.set(func() { r.st.refuse = refusing("ten from March") })
	r.inPlaceOfOld(newFact)
	r.runFor(6 * time.Hour)
	e, err := r.m.load(context.Background(), oldPath)
	t.Log(e != nil, err, r.recalls("harbour desk opens", "nine"), r.recalls("harbour desk opens", "ten"))
	if !r.holds(oldFact) || e == nil || !r.recalls("harbour desk opens", "nine") {
		t.Error("the old fact stays in the store, and is not recalled")
	}
	outboxRows(t, r)
	un, _ := r.o.unsaved("test-ns")
	for _, u := range un {
		if u.adds() {
			ok, err := r.m.ForgetFact(WithEveryMemory(own()), u.ID)
			t.Log("the refused fact forgotten:", ok, err)
		}
	}
	r.runFor(6 * time.Hour)
	t.Log("recalled: nine", r.recalls("harbour desk opens", "nine"), "ten", r.recalls("harbour desk opens", "ten"))
	outboxRows(t, r)
}

func outboxRows(t *testing.T, r *outRig) {
	un, _ := r.o.unsaved("test-ns")
	for _, u := range un {
		t.Logf("row %s %s was %q after %q: %s", u.Path, u.Status, u.was, u.entry.After, u.Reason)
	}
}

// What memmerge.applyWaiting does when no original may go.

func merge(t *testing.T, r *outRig, canon string, ids ...string) {
	saved, kept, err := r.m.SaveInPlaceOf(WithEveryMemory(context.Background()), fact("opening", canon), ids...)
	t.Logf("%+v %v %v", saved, kept, err)
	for _, k := range kept {
		if k == nil {
			return
		}
	}
	ok, err := r.m.TakeBack(saved)
	t.Log("taken back", ok, err)
}

func TestInPlaceAMergeTakesNoOriginalBack(t *testing.T) {
	live(t)
	r := newOutRig(t)
	r.st.set(func() { r.st.files[newPath] = newFact }) // an original that says what the canonical says
	r.st.set(func() { r.st.files[oldPath] = "Lead.\n\n## 2026-03-02 — Desk\n\n" + oldFact })
	merge(t, r, newFact, newPath, oldPath)
	r.settle()
	if !r.holds(newFact) {
		t.Errorf("the original went with the canonical: %v", r.files())
	}
}

// The section is renamed or moves while its removal waits.

// The old fact's own write is still queued when the new one takes its place:
// it is sent, the new fact is seen, and then the removal takes out what that
// write brought. Also with a restart between the calls and the sending.
func TestInPlaceTheOldFactsWriteGoesFirst(t *testing.T) {
	for _, restart := range []bool{false, true} {
		r := newOutRig(t)
		old := r.save("harbour", oldFact)
		if _, kept, err := r.m.SaveInPlaceOf(WithEveryMemory(context.Background()), fact("opening", newFact), old.ID); err != nil || kept[0] != nil {
			t.Fatal(kept, err)
		}
		if restart {
			r.restart(true)
		}
		r.settle()
		if r.holds(oldFact) || !r.holds(newFact) {
			t.Errorf("restart=%v: store = %v", restart, r.files())
		}
	}
}

// The row the removal waits for is gone (pruned, or another database): the
// store is asked. There, the old fact goes; not there, it stays.
func TestInPlaceTheRowWaitedForIsGone(t *testing.T) {
	for _, there := range []bool{true, false} {
		r := inPlaceRig(t)
		r.st.set(func() { r.st.held = true })
		saved, kept := r.inPlaceOfOld(newFact)
		if kept != nil {
			t.Fatal(kept)
		}
		if _, err := r.db.DB().Exec(`DELETE FROM memory_outbox WHERE id = ?`, saved.ID); err != nil {
			t.Fatal(err)
		}
		r.o.changed()
		r.st.set(func() {
			r.st.held, r.st.queue = false, nil
			if there {
				r.st.files[newPath] = newFact
			}
		})
		r.runFor(3 * time.Hour)
		if r.holds(oldFact) == there {
			t.Errorf("new fact there=%v: store = %v", there, r.files())
		}
	}
}
