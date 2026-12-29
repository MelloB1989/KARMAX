package memory

import (
	"context"
	"strings"
	"testing"
)

// Review of memory-mark-2 (f26349e9). Each test states what should hold and
// fails where the code does otherwise. Synthetic data only.

// A note is kept as it was written: one "same" answer of the model about one
// sentence must not lose the words of the note that say something else.
func TestReviewOneSameAnswerLosesTheRestOfANote(t *testing.T) {
	for name, note := range map[string]string{
		"another sentence": onAlder + " It is slow in the evenings.",
		"other words":      "Kite stages its nightly builds on alder.",
	} {
		t.Run(name, func(t *testing.T) {
			b := newMarks(t)
			at := b.clock.now()
			b.say("m1", onAlder, at.Add(-day))
			got := b.say("m2", note, at)
			lost := strings.TrimSpace(strings.Replace(note, onAlder, "", 1))
			if paths, _ := b.holding(lost); len(paths) == 0 {
				t.Errorf("one answer of the model (%s, judge calls %d, both-true calls %d) and %q is kept nowhere: %+v",
					got.State, b.j.calls, b.j.pairs, lost, got)
			}
		})
	}
}

// An edit that only rewords the newer note leaves what it said so: the older
// sentence it had outdated must not come back as current.
func TestReviewRewordingTheNewerNoteBringsTheOldBack(t *testing.T) {
	ctx := context.Background()
	b := newMarks(t)
	at := b.clock.now()
	b.say("m1", onAlder, at.Add(-day))
	b.say("m2", onBirch, at)
	b.tells("birch", "alder")
	paths, _ := b.holding("birch")
	if len(paths) != 1 {
		t.Fatalf("birch is in %q", paths)
	}
	if err := b.m.Update(WithEveryMemory(ctx), paths[0], "From now on, Kite stages on birch."); err != nil {
		t.Fatal(err)
	}
	b.settle()
	b.tells("birch", "alder")
}

// An edit of the older sentence, in words that still say the same, is still
// outdated by what was said after it.
func TestReviewRewordingTheOlderNoteMakesItCurrentAgain(t *testing.T) {
	ctx := context.Background()
	b := newMarks(t)
	at := b.clock.now()
	b.say("m1", onAlder, at.Add(-day))
	b.say("m2", onBirch, at)
	paths, _ := b.holding("alder")
	if len(paths) != 1 {
		t.Fatalf("alder is in %q", paths)
	}
	if err := b.m.Update(WithEveryMemory(ctx), paths[0], "Kite stages its release candidates on alder!"); err != nil {
		t.Fatal(err)
	}
	b.settle()
	b.tells("birch", "alder")
}

// countJudge answers every question "new" and counts them.
type countJudge struct{ calls int }

func (j *countJudge) Reconcile(context.Context, MemoryEntry, []Candidate) (Decision, error) {
	j.calls++
	return Decision{Verdict: VerdictNew}, nil
}

// With KARMAX_MEMORY_FACTS=told (not mark), a near repeat was known without the
// model before this branch. It must stay so with the mark switch off.
func TestReviewWithMarkOffANearRepeatStillNeedsNoModel(t *testing.T) {
	r := newFactsRig(t)
	j := &countJudge{}
	r.m.reconcile = j
	at := r.clock.now()
	held := "Kite stages its release candidates on alder every single week before the big review with Omar."
	again := "Kite stages its release candidates on alder every single week before the review with Omar."
	src := ChatSource("chat", "acct", "team", "ana", "m1", at)
	r.keep(MemoryEntry{Role: "system", Content: held, Category: "context", Importance: 3, OccurredAt: at, Source: src})
	before := j.calls
	r.keep(MemoryEntry{Role: "system", Content: again, Category: "context", Importance: 3, OccurredAt: at, Source: ChatSource("chat", "acct", "team", "ana", "m2", at)})
	if j.calls != before {
		t.Errorf("the mode is %v and a near repeat asked the model %d times", r.m.facts.Mode, j.calls-before)
	}
}

// Undo of a "same" mark brings back every word of the note it held back.
func TestReviewUndoOfASameMarkBringsTheWholeNoteBack(t *testing.T) {
	ctx := context.Background()
	b := newMarks(t)
	at := b.clock.now()
	b.say("m1", onAlder, at.Add(-day))
	extra := "It is slow in the evenings."
	b.say("m2", onAlder+" "+extra, at)
	if n, err := b.m.UndoMarks(WithEveryMemory(ctx), "", at.Add(-day)); err != nil { // since memory-mark-3 it is kept at once, so there is nothing to undo
		t.Fatalf("undo: %d, %v", n, err)
	}
	b.settle()
	if paths, _ := b.holding(extra); len(paths) == 0 {
		t.Errorf("after undo %q is still kept nowhere", extra)
	}
}

// Two notes said at the same moment that each update the other: one of them
// is current, never neither.
func TestReviewTwoNotesAtOnceLeaveOneCurrent(t *testing.T) {
	b := newMarks(t)
	at := b.clock.now()
	b.say("m1", onAlder, at)
	b.say("m2", onBirch, at)
	got := b.recall(kiteAsk, TheOperator)
	current := 0
	for _, l := range strings.Split(got, "\n") {
		if !strings.Contains(l, earlierUntil) && (strings.Contains(l, "alder") || strings.Contains(l, "birch")) {
			current++
		}
	}
	if current == 0 {
		t.Errorf("neither is current:\n%s", got)
	}
}

// A mark in one namespace says nothing of another's answers.
func TestReviewAMarkElsewhereThrowsAwayEveryAnswer(t *testing.T) {
	b := newMarks(t)
	at := b.clock.now()
	b.say("m1", onAlder, at.Add(-day))
	b.say("m2", onBirch, at)
	old, err := b.m.restsOnOld(Answered{}, TheOperator)
	if err != nil {
		t.Fatal(err)
	}
	other := &Manager{namespace: "elsewhere", db: b.m.db, facts: b.m.facts, log: b.m.log}
	if old2, _ := other.restsOnOld(Answered{}, TheOperator); old2 {
		t.Errorf("an answer with no sources in namespace %q is thrown away for a mark in %q (here: %v)", other.namespace, b.m.namespace, old)
	}
}
