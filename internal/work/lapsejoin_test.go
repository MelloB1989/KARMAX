package work_test

import (
	"slices"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/work/worktest"
)

// A sweep lets a loop run's item go after the run's lease ran out, and names
// nothing then: the item is listed as ownerless when the sweep ends. Another
// process joins an item into it in between, so its owner has it when the sweep
// reads. That the loop run lost the work is still on record.
func TestALapseIsOnRecordWhenAJoinTakesTheItemBeforeTheSweepEnds(t *testing.T) {
	t.Parallel()
	e, c := worktest.New(t)
	other := newItem(t, e, "y")
	c.Add(time.Second)
	x := newItem(t, e, "x") // newer: the sweep comes to it first
	// A first turn died on x: it is redelivered once.
	must(e.Claim(ctx, work.Claim{Item: x.ID, By: turn("t0")}))(t)
	c.Add(11 * time.Minute)
	if s := must(e.Sweep(ctx, work.Sweep{}))(t); len(s.Redeliver) != 1 {
		t.Fatalf("%+v", s)
	}
	run := work.Actor{Kind: work.Loop, Session: "s39"}
	run.Epoch = must(e.Claim(ctx, work.Claim{Item: x.ID, By: run}))(t).Item.Epoch
	must(e.Claim(ctx, work.Claim{Item: other.ID, By: task("ty")}))(t)
	c.Add(31 * time.Minute)
	n := newItem(t, e, "n")
	joined := false
	sweep := work.Sweep{Every: time.Minute, Alive: func(_ contextT, it work.Item) work.Liveness {
		if it.ID == x.ID {
			return work.LifeUnknown // it may be alive, on a machine that slept
		}
		if now := must(e.Get(ctx, x.ID))(t); !joined && now.Owner.Kind == "" {
			joined = true
			must(e.Claim(ctx, work.Claim{Item: n.ID, By: work.Actor{Kind: work.Loop, Session: "s11"}}))(t)
			joinIn(t, e, n, x)
		}
		return work.LifeUnknown // a task's lease is kept a while then
	}}
	must(e.Sweep(ctx, sweep))(t) // the first after a long gap excuses every lease once
	c.Add(time.Minute)
	s := must(e.Sweep(ctx, sweep))(t)
	if !joined {
		t.Fatal("the sweep did not come to the other item after x")
	}
	it := follow(t, e, x.ID)
	named := slices.ContainsFunc(slices.Concat(s.Redeliver, s.TakenOver, s.Held, s.Stuck, s.Ownerless, s.Displaced), func(i work.Item) bool { return i.ID == it.ID })
	lost := slices.ContainsFunc(it.OwnerMoves, func(m work.OwnerMove) bool { return m.Lost() && slices.Contains(m.Owner.Sessions, "s39") })
	if !named && !lost {
		t.Fatalf("s39 held %s at epoch %d, and nothing says that it does not any more: epoch %d, owner %+v, moves %+v", it.ID, run.Epoch, it.Epoch, it.Owner, it.OwnerMoves)
	}
}

// A turn dies on an item, and the process that swept dies before it passes
// the redelivery on. Another joins an item with an owner into it: that the
// turn lost the work is on record, and the next sweep names it.
func TestARedeliveryLostWithItsProcessIsNotErasedByAJoin(t *testing.T) {
	t.Parallel()
	e, c := worktest.New(t)
	x := newItem(t, e, "x")
	dead := turn("t0")
	dead.Epoch = must(e.Claim(ctx, work.Claim{Item: x.ID, By: dead}))(t).Item.Epoch
	c.Add(11 * time.Minute)
	if s := must(e.Sweep(ctx, work.Sweep{}))(t); len(s.Redeliver) != 1 {
		t.Fatalf("%+v", s) // and nobody hears of it: the process is gone
	}
	n := newItem(t, e, "n")
	must(e.Claim(ctx, work.Claim{Item: n.ID, By: work.Actor{Kind: work.Loop, Session: "s11"}}))(t)
	joinIn(t, e, n, x)
	c.Add(time.Minute)
	s := must(e.Sweep(ctx, work.Sweep{Alive: func(contextT, work.Item) work.Liveness { return work.Alive }}))(t)
	it := follow(t, e, x.ID)
	if !slices.ContainsFunc(s.Displaced, func(i work.Item) bool {
		return i.ID == it.ID && slices.ContainsFunc(i.OwnerMoves, func(m work.OwnerMove) bool { return m.Lost() && slices.Contains(m.Owner.Sessions, "t0") })
	}) {
		t.Fatalf("t0 held %s at epoch %d, and nothing says that it does not any more: epoch %d, owner %+v, moves %+v", it.ID, dead.Epoch, it.Epoch, it.Owner, it.OwnerMoves)
	}
}
