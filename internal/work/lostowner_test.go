package work_test

import (
	"slices"
	"testing"

	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/work/worktest"
)

// A task loses its item to a join into another owner's, and that one is then
// joined into an item the task owns. The task has all the work again: the
// epoch it lost leads to the one there is, as when its own item is joined
// straight into its other one, and nothing says it lost the work.
func TestAnOwnerWhoLostWorkToAJoinGetsItBackWithTheirOwnItem(t *testing.T) {
	t.Parallel()
	e, _ := worktest.New(t)
	a, b, d := newItem(t, e, "a"), newItem(t, e, "b"), newItem(t, e, "d")
	s2 := task("s2")
	s2.Epoch = must(e.Claim(ctx, work.Claim{Item: a.ID, By: s2}))(t).Item.Epoch
	must(e.Claim(ctx, work.Claim{Item: b.ID, By: work.Actor{Kind: work.Fleet, Session: "s25"}}))(t)
	s9 := task("s9")
	s9.Epoch = must(e.Claim(ctx, work.Claim{Item: d.ID, By: s9}))(t).Item.Epoch
	must(e.Release(ctx, d.ID, s9, work.Actor{}))(t)
	if must(e.Claim(ctx, work.Claim{Item: d.ID, By: task("s2")}))(t).Item.Epoch == s2.Epoch {
		t.Fatal("d is at a's epoch")
	}
	joinIn(t, e, a, b) // s2 loses a to s25
	it := joinIn(t, e, b, d)
	if it.Owner.Kind != work.Task || !slices.Contains(it.Owner.Sessions, "s2") {
		t.Fatalf("owner %+v", it.Owner)
	}
	if slices.ContainsFunc(it.OwnerMoves, func(m work.OwnerMove) bool { return m.Lost() && slices.Contains(m.Owner.Sessions, "s2") }) {
		t.Errorf("s2 owns %s and is on record as having lost it: %+v", it.ID, it.OwnerMoves)
	}
	step := "x"
	if _, err := e.Update(ctx, a.ID, s2, work.Change{NextStep: &step}); err != nil {
		t.Errorf("s2 at epoch %d of %s, now epoch %d: %v; moves %+v", s2.Epoch, a.ID, it.Epoch, err, it.OwnerMoves)
	}
}

// As above, and the item the task lost had come to it by a join: the epoch it
// had before that join counts again too.
func TestAnOwnerWhoGetsWorkBackKeepsTheEpochThatLedToTheLostOne(t *testing.T) {
	t.Parallel()
	e, _ := worktest.New(t)
	a, b, c, d := newItem(t, e, "a"), newItem(t, e, "b"), newItem(t, e, "c"), newItem(t, e, "d")
	s1 := task("s1")
	s1.Epoch = must(e.Claim(ctx, work.Claim{Item: a.ID, By: s1}))(t).Item.Epoch
	if got := joinIn(t, e, a, b); got.Epoch == s1.Epoch || got.Owner.Kind != work.Task {
		t.Fatalf("epoch %d, owner %+v", got.Epoch, got.Owner)
	}
	must(e.Claim(ctx, work.Claim{Item: c.ID, By: work.Actor{Kind: work.Fleet, Session: "s5"}}))(t)
	joinIn(t, e, b, c) // s1 loses the work to s5
	s9 := task("s9")
	s9.Epoch = must(e.Claim(ctx, work.Claim{Item: d.ID, By: s9}))(t).Item.Epoch
	must(e.Release(ctx, d.ID, s9, work.Actor{}))(t)
	must(e.Claim(ctx, work.Claim{Item: d.ID, By: task("s1")}))(t)
	it := joinIn(t, e, c, d)
	if !slices.Contains(it.Owner.Sessions, "s1") || it.Epoch == s1.Epoch {
		t.Fatalf("epoch %d, owner %+v", it.Epoch, it.Owner)
	}
	step := "x"
	if _, err := e.Update(ctx, a.ID, s1, work.Change{NextStep: &step}); err != nil {
		t.Errorf("s1 at epoch %d of %s, now epoch %d: %v; moves %+v", s1.Epoch, a.ID, it.Epoch, err, it.OwnerMoves)
	}
}
