package runtime

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/work/worktest"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// sweeps answers one prepared sweep after another, the last one for ever.
type sweeps struct {
	work.Owners
	out []work.Swept
	err error
}

func (s *sweeps) Sweep(context.Context, work.Sweep) (work.Swept, error) {
	out := s.out[0]
	if len(s.out) > 1 {
		s.out = s.out[1:]
	}
	return out, s.err
}

func TestASweepThatRepeatsItselfIsSaidOnce(t *testing.T) {
	core, logs := observer.New(zap.InfoLevel)
	died := func(id string, epoch int) work.Item {
		it := work.Item{ID: id}
		it.Epoch += int64(epoch)
		return it
	}
	f := &sweeps{out: []work.Swept{
		{Redeliver: []work.Item{died("w_1", 1)}},
		{Redeliver: []work.Item{died("w_1", 1), died("w_2", 1)}}, // a later sweep has news too
		{Redeliver: []work.Item{died("w_1", 1), died("w_2", 1)}},
		{Redeliver: []work.Item{died("w_1", 2)}}, // claimed, and died again
	}}
	s := &workSweeper{svc: f, log: zap.New(core)}
	for i, want := range []int{1, 2, 2, 3} {
		s.sweep(t.Context())
		if logs.Len() != want {
			t.Fatalf("after sweep %d: %d lines, want %d", i+1, logs.Len(), want)
		}
	}
	// A sweep that fails halfway has still done what it returns.
	f.out, f.err = []work.Swept{{Stuck: []work.Item{died("w_3", 1)}}}, errors.New("disk full")
	s.sweep(t.Context())
	if logs.FilterField(zap.String("item", "w_3")).Len() != 1 {
		t.Error("what a failed sweep returned was lost")
	}
}

func TestWhoIsAlive(t *testing.T) {
	rt := workRuntime(t)
	turn := func(event string) {
		t.Helper()
		if ok, err := rt.store.StartAgentTurn(store.AgentTurn{ID: "t-" + event, AgentID: "a", EventID: event, EventKind: "k", EventJSON: "{}", StartedAt: time.Now()}); !ok || err != nil {
			t.Fatal(ok, err)
		}
	}
	turn("running")
	turn("ended")
	if err := rt.store.FinishAgentTurn("ended", store.TurnOK, ""); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"run1", "run2"} {
		if err := rt.store.StartLoopRun(store.LoopRun{ID: id, Loop: id, StartedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	if err := rt.store.FinishLoopRun("run2", "run2", "ok", "", 1, nil); err != nil {
		t.Fatal(err)
	}
	task := func(status string) string {
		t.Helper()
		made, err := rt.store.CreateTask(store.Task{AgentID: "a", Title: "x", Goal: "x"})
		if err == nil {
			err = rt.store.SetTaskStatus(made.ID, status)
		}
		if err != nil {
			t.Fatal(err)
		}
		return made.ID
	}
	open, over := task(store.TaskWorking), task(store.TaskDone)

	for _, tc := range []struct {
		kind work.OwnerKind
		ids  []string
		want work.Liveness
	}{
		{work.Orchestrator, []string{"running"}, work.Alive},
		{work.Orchestrator, []string{"ended"}, work.Dead},
		{work.Orchestrator, []string{"never heard of"}, work.LifeUnknown},
		{work.Orchestrator, []string{"ended", "running"}, work.Alive},
		{work.Orchestrator, []string{"ended", "never heard of"}, work.LifeUnknown},
		{work.Orchestrator, nil, work.LifeUnknown},
		{work.Loop, []string{"run1"}, work.Alive},
		{work.Loop, []string{"run2"}, work.Dead},
		{work.Task, []string{open}, work.Alive},
		{work.Task, []string{over}, work.Dead},
		{work.Fleet, []string{"f1"}, work.LifeUnknown},
	} {
		if got := rt.workAlive(t.Context(), work.Item{Owner: work.Owner{Kind: tc.kind, Sessions: tc.ids}}); got != tc.want {
			t.Errorf("%s %v: %v, want %v", tc.kind, tc.ids, got, tc.want)
		}
	}
}

// With claims enforced an item without an owner goes to the orchestrator's
// next turn, and one that owner after owner died on to the operator: once for
// each death, over restarts and failures too.
func TestAnOwnerlessItemGetsAnOwnerOnce(t *testing.T) {
	e, clock := worktest.New(t)
	p, err := e.Create(t.Context(), work.Event{ID: "e1", Title: "the lift", Arrival: work.Arrival{Chats: []string{"chat:a"}}, At: clock.Now()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	id := p.Item.ID
	var woken, told []string
	var broken error
	newSweeper := func() *workSweeper { // another one is a daemon that was restarted
		return &workSweeper{svc: e, log: zap.NewNop(), alive: func(context.Context, work.Item) work.Liveness { return work.Dead },
			hands: &workHands{told: e.MarkTold,
				wake: func(id, _, _, about string) error { woken = append(woken, id+"\n"+about); return broken },
				tell: func(title, _ string) error { told = append(told, title); return broken }}}
	}
	s := newSweeper()
	s.sweep(t.Context())
	die := func(n int) {
		t.Helper()
		got, err := e.Claim(t.Context(), work.Claim{Item: id, By: work.Actor{Kind: work.Orchestrator, Session: fmt.Sprint("turn", n)}})
		if err != nil || !got.Won {
			t.Fatalf("claim %d: %+v %v", n, got, err)
		}
		for range 3 * 60 { // past every lease, without a gap that looks like sleep
			clock.Add(time.Minute)
			s.sweep(t.Context())
		}
	}
	die(1)
	if len(woken) != 1 || !strings.Contains(woken[0], id) || len(told) != 0 {
		t.Fatalf("the first death: woken %q told %q", woken, told)
	}
	newSweeper().sweep(t.Context())
	if len(woken) != 1 {
		t.Fatalf("a restart wakes again: %q", woken)
	}

	broken = errors.New("the bus is closed")
	die(2)
	if len(woken) < 3 {
		t.Fatalf("what failed was not tried again: %q", woken)
	}
	if last := woken[len(woken)-1]; last != woken[1] {
		t.Errorf("another try is another turn: %q", woken)
	}
	broken, woken = nil, nil
	newSweeper().sweep(t.Context()) // over a restart as well
	newSweeper().sweep(t.Context())
	if len(woken) != 1 || len(told) != 0 {
		t.Fatalf("after a restart: woken %q told %q", woken, told)
	}

	die(3)
	if len(told) != 1 || !strings.Contains(told[0], "the lift") || len(woken) != 1 {
		t.Fatalf("the third death: woken %q told %q", woken, told)
	}
}

// An item can owe two things: a new owner to itself, and a stop to somebody a
// join took it from. Seeing to the first says nothing about the second.
func TestANewOwnerDoesNotSettleAStop(t *testing.T) {
	e, clock := worktest.New(t)
	var ids []string
	for i, session := range []string{"t1", "t2"} {
		p, err := e.Create(t.Context(), work.Event{ID: session, Title: "the lift", Refs: []work.Ref{work.PRRef("acme/web", i+1)}, Arrival: work.Arrival{Chats: []string{"chat:a"}}, At: clock.Now()}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := e.Claim(t.Context(), work.Claim{Item: p.Item.ID, By: work.Actor{Kind: work.Loop, Session: session}}); err != nil || !got.Won {
			t.Fatal(got, err)
		}
		ids = append(ids, p.Item.ID)
	}
	if _, err := e.Join(t.Context(), ids[0], ids[1], work.Actor{Kind: work.Operator}); err != nil {
		t.Fatal(err)
	}
	woken := 0
	s := &workSweeper{svc: e, log: zap.NewNop(), alive: func(context.Context, work.Item) work.Liveness { return work.Dead },
		hands: &workHands{told: e.MarkTold, wake: func(string, string, string, string) error { woken++; return nil }, tell: func(string, string) error { return nil },
			stop: func(context.Context, work.Item) error { return nil }}}
	for range 3 * 60 {
		clock.Add(time.Minute)
		s.sweep(t.Context())
	}
	out, err := e.Sweep(t.Context(), work.Sweep{})
	if err != nil || woken != 1 || len(out.Ownerless) != 0 {
		t.Fatalf("woken %d, %+v %v", woken, out.Ownerless, err)
	}
	if len(out.Displaced) != 1 {
		t.Error("the owner a join displaced was taken for told")
	}
}

// Nobody is told and nothing is marked while the hands are off.
func TestWhatIsOnlyLoggedStaysOwed(t *testing.T) {
	it := work.Item{ID: "w_1", Status: work.Active, DeadOwners: 1}
	f := &sweeps{out: []work.Swept{{Ownerless: []work.Item{it}, Displaced: []work.Item{it}}}}
	core, logs := observer.New(zap.InfoLevel)
	s := &workSweeper{svc: f, log: zap.New(core)} // MarkTold on it would panic
	s.sweep(t.Context())
	s.sweep(t.Context())
	if logs.Len() != 2 {
		t.Errorf("%d lines, want one for each: %v", logs.Len(), logs.All())
	}
}

func TestShadowWakesNobody(t *testing.T) {
	for _, tc := range []struct{ mode, claims string }{{"shadow", "1"}, {"on", ""}, {"on", "1"}} {
		t.Setenv("KARMAX_WORK", tc.mode)
		t.Setenv("KARMAX_WORK_CLAIMS", tc.claims)
		rt := workRuntime(t)
		s := rt.newSweeper()
		if acts := s.hands != nil; acts != (tc.mode == "on" && tc.claims == "1") {
			t.Errorf("%+v: acts %v", tc, acts)
		}
	}
}
