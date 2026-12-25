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
