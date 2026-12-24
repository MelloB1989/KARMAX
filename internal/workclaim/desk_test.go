package workclaim

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/work/worktest"
)

type given struct {
	to string
	m  Message
}

type rig struct {
	*Desk
	t      *testing.T
	rec    *work.Engine
	st     *store.Store
	clock  *worktest.Clock
	fail   map[string]error // by owner as named
	given  []given
	pages  []string
	noPage error
	judge  Judge
	one    bool // Options.OneActor
	wire   func(work.Owner) bool
	routed []string // what today's route was given to act on, with why
	uptake func(context.Context, work.Item, string, time.Time) Uptake
	answer time.Duration // Options.AnswerWait
}

func (r *rig) RouteActs(_ context.Context, item, event, log, why string) error {
	r.routed = append(r.routed, event+": "+why)
	return nil
}

func newRig(t *testing.T) *rig { return rigOn(t, ":memory:") }

func rigOn(t *testing.T, path string) *rig {
	r := &rig{t: t, st: worktest.Store(t, path), clock: worktest.NewClock(), fail: map[string]error{}}
	r.rec = worktest.Open(t, r.st, r.clock)
	r.restart()
	return r
}

func (r *rig) restart() {
	r.Desk = New(r.rec, r.st, Options{Hands: r, Judge: r.judge, Now: r.clock.Now, OneActor: r.one, AtTheWire: r.wire, Uptake: r.uptake, AnswerWait: r.answer})
}

func (r *rig) Give(_ context.Context, to work.Owner, m Message) error {
	if err := r.fail[named(to)]; err != nil && !errors.Is(err, ErrUnconfirmed) {
		return err
	}
	r.given = append(r.given, given{named(to), m})
	return r.fail[named(to)]
}

func (r *rig) Page(_ context.Context, title, text string) error {
	if r.noPage == nil {
		r.pages = append(r.pages, title+": "+text)
	}
	return r.noPage
}

func (r *rig) item(id string) work.Item {
	r.t.Helper()
	p, err := r.rec.Create(r.t.Context(), work.Event{ID: id, Title: "the lift", What: "message", Refs: []work.Ref{work.PRRef("acme/web", len(id))},
		Arrival: work.Arrival{Chats: []string{work.ChatKey("conv:gchat:x")}}, At: r.clock.Now()}, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	return p.Item
}

func (r *rig) owned(id string, by work.Actor) work.Item {
	r.t.Helper()
	it := r.item(id)
	got, err := r.rec.Claim(r.t.Context(), work.Claim{Item: it.ID, By: by})
	if err != nil || !got.Won {
		r.t.Fatal(got, err)
	}
	return got.Item
}

func (r *rig) now(id string) work.Item {
	r.t.Helper()
	it, err := r.rec.Get(r.t.Context(), id)
	if err != nil {
		r.t.Fatal(err)
	}
	return it
}

func (r *rig) tick(after time.Duration) {
	r.t.Helper()
	r.clock.Add(after)
	_ = r.Tick(r.t.Context())
}

// to is who was given what, in order.
func (r *rig) to() string {
	var out []string
	for _, g := range r.given {
		out = append(out, g.to+" "+string(g.m.Kind))
	}
	return strings.Join(out, ", ")
}

var (
	main_ = work.Actor{Kind: work.Orchestrator, Session: "main/a"}
	loop  = work.Actor{Kind: work.Loop, Session: "l1"}
	task  = work.Actor{Kind: work.Task, Session: "t1"}
	fleet = work.Actor{Kind: work.Fleet, Session: "f1"}
	oper  = work.Actor{Kind: work.Operator, Session: "s1"}
)

func TestOneOfFiftyGetsTheWork(t *testing.T) {
	r := newRig(t)
	it := r.item("e1")
	var won, may atomic.Int64
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			g, err := r.Begin(t.Context(), it.ID, work.Actor{Kind: work.Task, Session: fmt.Sprint("t", i)})
			if err != nil {
				t.Error(err)
			}
			if g.Owns {
				won.Add(1)
			}
			if g.May {
				may.Add(1)
			} else if !strings.Contains(g.Say, "do not do the work") {
				t.Errorf("a loser was told %q", g.Say)
			}
		}()
	}
	wg.Wait()
	if won.Load() != 1 || may.Load() != 1 {
		t.Errorf("%d own it, %d may work", won.Load(), may.Load())
	}
}

func TestSomebodyElsesWorkNeedsAReason(t *testing.T) {
	for _, owner := range []work.Actor{task, oper} {
		r := newRig(t)
		it := r.owned("e1", owner)
		if g, err := r.Begin(t.Context(), it.ID, main_); err != nil || g.May || !strings.Contains(g.Say, named(it.Owner)) {
			t.Errorf("without a reason: %+v %v", g, err)
		}
		why := main_
		why.Reason = "the owner asked me to run the tests"
		g, err := r.Begin(t.Context(), it.ID, why)
		if err != nil || !g.May || g.Owns {
			t.Errorf("with a reason: %+v %v", g, err)
		}
		now := r.now(it.ID)
		if !owns(now.Owner, owner) || len(now.Helpers) != 1 || now.Helpers[0].Session != "main/a" {
			t.Errorf("%+v %+v", now.Owner, now.Helpers)
		}
		lines, err := r.rec.Events(t.Context(), it.ID, "", 10)
		if err != nil || !strings.Contains(fmt.Sprint(lines), "asked me to run the tests") {
			t.Errorf("the reason is not kept: %+v %v", lines, err)
		}
		if g, err := r.Begin(t.Context(), it.ID, owner); err != nil || !g.Owns || g.Epoch != it.Epoch {
			t.Errorf("the owner, again: %+v %v", g, err)
		}
	}
}

func TestOffIsAsToday(t *testing.T) {
	for _, o := range []work.Options{{}, {Mode: work.Shadow, Claims: true}, {Mode: work.On}} {
		r := newRig(t)
		it := r.owned("e1", task)
		r.rec = work.New(r.st, o)
		r.restart()
		g, err := r.Begin(t.Context(), it.ID, main_)
		if err != nil || !g.May || !g.AsToday {
			t.Errorf("%+v: %+v %v", o, g, err)
		}
		if d := r.Arrived(t.Context(), Arrival{Event: "e2", Item: it.ID, Handler: main_}); d.Role != Works {
			t.Errorf("%+v: %+v", o, d)
		}
		stale := Stamp{it.ID, work.Actor{Kind: work.Task, Session: "t0", Epoch: 77}}
		if !r.Result(t.Context(), stale, "r1", "a report", "text") {
			t.Errorf("%+v: a result was held back", o)
		}
		if err := r.Tick(t.Context()); err != nil || r.to() != "" || len(r.pages) != 0 {
			t.Errorf("%+v: %v, given %s", o, err, r.to())
		}
	}
	var none *Desk
	if none.On() {
		t.Error("no desk is on")
	}
}

// The record breaks: nobody is stopped and no event is kept from anybody.
func TestABrokenRecordIsAsToday(t *testing.T) {
	r := newRig(t)
	it := r.owned("e1", task)
	r.st.Close()
	if g, err := r.Begin(t.Context(), it.ID, main_); err != nil || !g.May || !g.AsToday {
		t.Errorf("%+v %v", g, err)
	}
	if d := r.Arrived(t.Context(), Arrival{Event: "e2", Item: it.ID, Handler: main_}); d.Role != Works {
		t.Errorf("%+v", d)
	}
	if !r.Result(t.Context(), Stamp{it.ID, work.Actor{Kind: work.Task, Session: "t1", Epoch: 1}}, "r1", "", "") {
		t.Error("a result was held back")
	}
}

func TestTheFirstOwnerIsWhoeverHandlesTheEvent(t *testing.T) {
	r := newRig(t)
	it := r.item("e1")
	if d := r.Arrived(t.Context(), Arrival{Event: "e1", Item: it.ID, Handler: loop}); d.Role != Works || d.Epoch != 1 {
		t.Errorf("%+v", d)
	}
	if now := r.now(it.ID); !owns(now.Owner, loop) {
		t.Errorf("%+v", now.Owner)
	}
	if d := r.Arrived(t.Context(), Arrival{Event: "e2", Item: it.ID, Handler: loop}); d.Role != Works || r.to() != "" {
		t.Errorf("its owner handles it: %+v, given %s", d, r.to())
	}
}

func TestANewEventGoesToTheOwner(t *testing.T) {
	for _, owner := range []work.Actor{loop, task, fleet, main_} {
		r := newRig(t)
		it := r.owned("e1", owner)
		handler := main_
		if owner == main_ {
			handler = loop
		}
		a := Arrival{Event: "e1", Item: it.ID, What: "a comment", Handler: handler}
		for range 2 {
			if d := r.Arrived(t.Context(), a); d.Role != Leaves || !owns(d.Owner, owner) {
				t.Errorf("%s: %+v", owner.Kind, d)
			}
		}
		r.restart()
		r.tick(time.Hour)
		if want := named(it.Owner) + " event"; r.to() != want {
			t.Errorf("given %s, want %s", r.to(), want)
		}
		lines, err := r.rec.Events(t.Context(), it.ID, "", 5)
		if err != nil || lines[len(lines)-1].Delivery != work.DeliveryDelivered {
			t.Errorf("%+v %v", lines, err)
		}
	}
}

func TestWhoElseGetsATurn(t *testing.T) {
	say := func(yes bool, err error) Judge {
		return func(context.Context, work.Item, string) (bool, error) { return yes, err }
	}
	for name, tc := range map[string]struct {
		a     Arrival
		judge Judge
		want  Role
	}{
		"nothing special":     {Arrival{}, nil, Leaves},
		"urgent":              {Arrival{Urgent: true}, nil, Answers},
		"the operator speaks": {Arrival{FromOperator: true}, nil, Answers},
		"a person can wait":   {Arrival{Person: true}, say(false, nil), Leaves},
		"a person cannot":     {Arrival{Person: true}, say(true, nil), Answers},
		"nobody can judge it": {Arrival{Person: true}, say(false, errors.New("down")), Answers},
		"there is no judge":   {Arrival{Person: true}, nil, Answers},
	} {
		r := newRig(t)
		r.judge = tc.judge
		r.restart()
		it := r.owned("e1", task)
		tc.a.Event, tc.a.Item, tc.a.Handler = "e1", it.ID, main_
		d := r.Arrived(t.Context(), tc.a)
		if d.Role != tc.want || (d.Say != "") != (tc.want == Answers) {
			t.Errorf("%s: %+v", name, d)
		}
		if r.to() != "task t1 event" {
			t.Errorf("%s: the owner was given %q", name, r.to())
		}
	}
}

func TestAFailedDeliveryGoesToTheOrchestrator(t *testing.T) {
	for name, tc := range map[string]struct {
		err    error
		within time.Duration
	}{
		"it fails":            {errors.New("busy"), 5 * time.Minute},
		"it is not confirmed": {ErrUnconfirmed, 5 * time.Minute},
		"there is no way":     {ErrNoWay, 0},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			it := r.owned("e1", fleet)
			r.fail["fleet f1"] = tc.err
			start := r.clock.Now()
			r.Arrived(t.Context(), Arrival{Event: "e1", Item: it.ID, What: "a comment"})
			for r.clock.Now().Sub(start) < 20*time.Minute {
				if got := strings.Contains(r.to(), "orchestrator"); got != (r.clock.Now().Sub(start) >= tc.within) {
					t.Fatalf("after %v: %s", r.clock.Now().Sub(start), r.to())
				}
				r.restart()
				r.tick(time.Minute)
			}
			if n := strings.Count(r.to(), "the orchestrator event"); n != 1 {
				t.Fatalf("given %s", r.to())
			}
			last := r.given[len(r.given)-1].m
			if last.Missed != "fleet f1" || !strings.Contains(last.Words(), "fleet f1") {
				t.Errorf("%+v", last)
			}
			if n := strings.Count(r.to(), "fleet f1"); tc.err == ErrUnconfirmed && n != 1 {
				t.Errorf("what is on its way was given %d times", n)
			}
			if now := r.now(it.ID); !owns(now.Owner, fleet) {
				t.Errorf("the owner changed: %+v", now.Owner)
			}
		})
	}
}

func TestAConfirmedDeliveryIsOver(t *testing.T) {
	r := newRig(t)
	it := r.owned("e1", fleet)
	r.fail["fleet f1"] = ErrUnconfirmed
	r.Arrived(t.Context(), Arrival{Event: "e1", Item: it.ID})
	for range 2 {
		if err := r.Confirm(t.Context(), r.given[0].m.ID, "wd_unknown"); err != nil {
			t.Fatal(err)
		}
	}
	r.tick(time.Hour)
	if r.to() != "fleet f1 event" {
		t.Errorf("given %s", r.to())
	}
}

// Nobody can be reached: it is tried on, and the operator hears of it once.
func TestNobodyIsThere(t *testing.T) {
	r := newRig(t)
	it := r.owned("e1", task)
	r.fail["task t1"], r.fail["the orchestrator"] = errors.New("no"), errors.New("no")
	r.Arrived(t.Context(), Arrival{Event: "e1", Item: it.ID})
	for range 180 {
		r.tick(time.Minute)
	}
	if len(r.pages) != 1 || !strings.Contains(r.pages[0], "reaches nobody") {
		t.Errorf("pages %q", r.pages)
	}
	r.fail = map[string]error{}
	r.tick(5 * time.Minute)
	r.tick(5 * time.Minute)
	if r.to() != "the orchestrator event" {
		t.Errorf("given %s", r.to())
	}
}

// The owner dies with an event on its way: the next owner gets it, and what
// the dead one sends after all does not go out.
func TestADeadOwnersWorkGoesOn(t *testing.T) {
	r := newRig(t)
	it := r.owned("e1", task)
	r.fail["task t1"] = errors.New("it does not answer")
	r.Arrived(t.Context(), Arrival{Event: "e1", Item: it.ID})
	r.clock.Add(31 * time.Minute)
	out, err := r.rec.Sweep(t.Context(), work.Sweep{Alive: func(context.Context, work.Item) work.Liveness { return work.Dead }})
	if err != nil || len(out.TakenOver) != 1 {
		t.Fatalf("%+v %v", out, err)
	}
	r.tick(0)
	if r.to() != "the orchestrator event" || r.given[0].m.Missed != "" {
		t.Fatalf("given %s %+v", r.to(), r.given)
	}
	old := Stamp{it.ID, work.Actor{Kind: work.Task, Session: "t1", Epoch: it.Epoch}}
	if err := r.Fresh(t.Context(), old); !errors.Is(err, work.ErrStale) {
		t.Errorf("%v", err)
	}
	for range 2 {
		if r.Result(t.Context(), old, "round-9", "a report", "the lift is mended") {
			t.Error("a late result was sent")
		}
	}
	if r.to() != "the orchestrator event, the orchestrator stale" || r.given[1].m.Text != "the lift is mended" {
		t.Errorf("given %s", r.to())
	}
	new_ := Stamp{it.ID, work.Actor{Kind: work.Orchestrator, Session: "main/a", Epoch: r.now(it.ID).Epoch}}
	if !r.Result(t.Context(), new_, "r2", "", "") || !r.Result(t.Context(), Stamp{Item: it.ID, By: task}, "r3", "", "") || !r.Result(t.Context(), Stamp{}, "r4", "", "") {
		t.Error("a good result, one without an epoch or one without an item was held back")
	}
}

// Text that was held back does not stay in the database.
func TestAGivenResultIsForgotten(t *testing.T) {
	r := newRig(t)
	it := r.owned("e1", task)
	r.Result(t.Context(), Stamp{it.ID, work.Actor{Kind: work.Loop, Session: "l1", Epoch: 77}}, "r1", "a report", "words nobody else needs")
	var n int
	if err := r.st.DB().QueryRow("SELECT COUNT(*) FROM work_deliveries WHERE doc LIKE '%nobody else%'").Scan(&n); err != nil || n != 0 || len(r.given) != 1 {
		t.Errorf("%d rows, %v, given %s", n, err, r.to())
	}
	r.tick(8 * 24 * time.Hour)
	if err := r.st.DB().QueryRow("SELECT COUNT(*) FROM work_deliveries").Scan(&n); err != nil || n != 0 {
		t.Errorf("%d rows, %v", n, err)
	}
}

func TestAJoinedItemsOwnerIsNotStale(t *testing.T) {
	r := newRig(t)
	a, b := r.owned("e1", task), r.item("e22")
	if _, err := r.rec.Join(t.Context(), a.ID, b.ID, work.Actor{Kind: work.Operator}); err != nil {
		t.Fatal(err)
	}
	it, err := r.Desk.item(t.Context(), a.ID)
	if err != nil || it.ID != b.ID {
		t.Fatalf("%+v %v", it, err)
	}
	by := work.Actor{Kind: work.Task, Session: "t1", Epoch: a.Epoch}
	if err := r.Fresh(t.Context(), Stamp{a.ID, by}); (err == nil) != owns(it.Owner, by) {
		t.Errorf("owner %+v: %v", it.Owner, err)
	}
}

// A join leaves one owner. The other is stopped, however often the sweep lists
// the item, and the one who stays goes on under the epoch it had.
func TestAJoinStopsOneOwnerAndKeepsTheOther(t *testing.T) {
	r := newRig(t)
	a, b := r.owned("e1", task), r.owned("e22", loop)
	joined, err := r.rec.Join(t.Context(), a.ID, b.ID, work.Actor{Kind: work.Operator})
	if err != nil {
		t.Fatal(err)
	}
	displaced := func() []work.Item {
		t.Helper()
		out, err := r.rec.Sweep(t.Context(), work.Sweep{})
		if err != nil {
			t.Fatal(err)
		}
		return out.Displaced
	}
	list := displaced()
	if len(list) != 1 {
		t.Fatalf("%+v", list)
	}
	for range 2 { // the second as if the first had died before the record was told
		r.clock.Add(time.Minute)
		if err := r.Displaced(t.Context(), list[0]); err != nil {
			t.Fatal(err)
		}
		r.restart()
	}
	if r.to() != "task t1 stop" || !strings.Contains(r.given[0].m.Say, a.ID) || !strings.Contains(r.given[0].m.Say, joined.ID) {
		t.Errorf("given %s %+v", r.to(), r.given)
	}
	if left := displaced(); len(left) != 0 {
		t.Errorf("still listed: %+v", left)
	}
	if err := r.Fresh(t.Context(), Stamp{a.ID, work.Actor{Kind: work.Task, Session: "t1", Epoch: a.Epoch}}); !errors.Is(err, work.ErrStale) {
		t.Errorf("the stopped one's result goes out: %v", err)
	}
	if err := r.Fresh(t.Context(), Stamp{b.ID, work.Actor{Kind: work.Loop, Session: "l1", Epoch: b.Epoch}}); err != nil {
		t.Errorf("the other's does not: %v", err)
	}
}

// Only who lost the work and has not heard of it is stopped.
func TestWhoIsNotStopped(t *testing.T) {
	r := newRig(t)
	it := r.owned("e1", loop)
	owner := func(id string) work.Owner { return work.Owner{Kind: work.Task, Sessions: []string{id}} }
	it.OwnerMoves = []work.OwnerMove{
		{Item: "w_a", Owner: owner("told"), Epoch: 1, At: 1, Told: true},
		{Item: "w_b", Owner: owner("moved"), Epoch: 1, At: 1, Now: it.Epoch},
		{Item: "w_c", Owner: owner("lost"), Epoch: 1, At: 1},
	}
	if err := r.Displaced(t.Context(), it); err != nil {
		t.Fatal(err)
	}
	if r.to() != "task lost stop" {
		t.Errorf("given %s", r.to())
	}
}

// The owner that moves along learns its new epoch when it next asks.
func TestAMovedOwnerGetsItsNewEpoch(t *testing.T) {
	r := newRig(t)
	a, b := r.owned("e1", task), r.item("e22")
	joined, err := r.rec.Join(t.Context(), a.ID, b.ID, work.Actor{Kind: work.Operator})
	if err != nil {
		t.Fatal(err)
	}
	g, err := r.Begin(t.Context(), a.ID, work.Actor{Kind: work.Task, Session: "t1", Epoch: a.Epoch})
	if err != nil || !g.Owns || g.Item != joined.ID || g.Epoch != joined.Epoch {
		t.Errorf("%+v %v, want epoch %d of %s", g, err, joined.Epoch, joined.ID)
	}
	if len(r.given) != 0 {
		t.Errorf("given %s", r.to())
	}
}

// Stopping one owner says nothing about the item having none.
func TestAStopDoesNotSettleANewOwner(t *testing.T) {
	r := newRig(t)
	a, b := r.owned("e1", task), r.owned("e22", loop)
	if _, err := r.rec.Join(t.Context(), a.ID, b.ID, work.Actor{Kind: work.Operator}); err != nil {
		t.Fatal(err)
	}
	dead := func() (out work.Swept) {
		t.Helper()
		var err error
		if out, err = r.rec.Sweep(t.Context(), work.Sweep{Every: time.Minute, Alive: func(context.Context, work.Item) work.Liveness { return work.Dead }}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	dead()
	var out work.Swept
	for i := 0; len(out.Ownerless) == 0 && i < 300; i++ {
		r.clock.Add(time.Minute)
		out = dead()
	}
	if len(out.Ownerless) != 1 || len(out.Displaced) != 1 {
		t.Fatalf("%+v", out)
	}
	if err := r.Displaced(t.Context(), out.Displaced[0]); err != nil {
		t.Fatal(err)
	}
	if out = dead(); len(out.Ownerless) != 1 || len(out.Displaced) != 0 {
		t.Errorf("%d ownerless, %d displaced", len(out.Ownerless), len(out.Displaced))
	}
	if strings.Contains(r.given[0].m.Say, "nobody") {
		t.Error(r.given[0].m.Say)
	}
}

func TestTheOperatorTakesOver(t *testing.T) {
	r := newRig(t)
	it := r.owned("e1", task)
	got, err := r.Take(t.Context(), it.ID, "s1", work.Taken)
	if err != nil || !got.Won || r.now(it.ID).Owner.Kind != work.Operator {
		t.Fatalf("%+v %v", got, err)
	}
	if r.to() != "task t1 stop" || !strings.Contains(r.given[0].m.Say, "Write down where you stopped") {
		t.Errorf("given %s %+v", r.to(), r.given)
	}
	if r.Result(t.Context(), Stamp{it.ID, work.Actor{Kind: work.Task, Session: "t1", Epoch: it.Epoch}}, "r1", "a report", "x") {
		t.Error("the task's result went out")
	}
	if _, err := r.Take(t.Context(), it.ID, "s2", work.Taken); err != nil || r.to() != "task t1 stop" {
		t.Errorf("a second terminal: %v, given %s", err, r.to())
	}
	back, err := r.GiveBack(t.Context(), it.ID)
	if err != nil || back.Owner.Kind != work.Orchestrator || !strings.HasSuffix(r.to(), "the orchestrator yours") {
		t.Errorf("%+v %v, given %s", back.Owner, err, r.to())
	}
	if g, err := r.Begin(t.Context(), it.ID, main_); err != nil || !g.Owns {
		t.Errorf("the orchestrator cannot go on: %+v %v", g, err)
	}
}

func TestWhatTheOperatorDoesTakesTheWork(t *testing.T) {
	r := newRig(t)
	it := r.owned("e1", task)
	act := Act{Boundary: it.Boundary, Refs: []work.Ref{work.PRRef("acme/web", 2), work.PRRef("acme/web", 2), work.PRRef("acme/web", 99)}, Session: "s1", Viewed: true}
	if taken, err := r.OperatorDid(t.Context(), act); err != nil || len(taken) != 0 {
		t.Fatalf("%+v %v", taken, err)
	}
	if now := r.now(it.ID); now.Owner.Kind != work.Task || len(now.Watching) != 1 {
		t.Errorf("viewing: %+v", now)
	}
	act.Viewed = false
	for want := 1; want >= 0; want-- {
		if taken, err := r.OperatorDid(t.Context(), act); err != nil || len(taken) != want {
			t.Fatalf("%+v %v", taken, err)
		}
	}
	if now := r.now(it.ID); now.Owner.Kind != work.Operator || now.Owner.Taken != work.Inferred || r.to() != "task t1 stop" {
		t.Errorf("%+v, given %s", now.Owner, r.to())
	}
}

func TestTheOperatorsEventsWaitForTheirPrompt(t *testing.T) {
	r := newRig(t)
	it := r.owned("e1", oper)
	r.Arrived(t.Context(), Arrival{Event: "e1", Item: it.ID, What: "a comment"})
	r.tick(time.Hour)
	if r.to() != "" || len(r.pages) != 0 {
		t.Fatalf("given %s, pages %q", r.to(), r.pages)
	}
	for range 2 { // the first prompt was given up
		ms, err := r.ForPrompt(t.Context(), 10)
		if err != nil || len(ms) != 1 || ms[0].About != "a comment" {
			t.Fatalf("%+v %v", ms, err)
		}
	}
	ms, _ := r.ForPrompt(t.Context(), 10)
	if err := r.Confirm(t.Context(), ms[0].ID); err != nil {
		t.Fatal(err)
	}
	if ms, err := r.ForPrompt(t.Context(), 10); err != nil || len(ms) != 0 {
		t.Errorf("again: %+v %v", ms, err)
	}

	r.Arrived(t.Context(), Arrival{Event: "e2", Item: it.ID, What: "it is on fire", Urgent: true})
	r.tick(time.Hour)
	if ms, _ := r.ForPrompt(t.Context(), 10); len(r.pages) != 1 || len(ms) != 1 || r.to() != "" {
		t.Errorf("urgent: pages %q, prompt %+v, given %s", r.pages, ms, r.to())
	}
	// They give it back before they prompt: its owner gets it now.
	if _, err := r.rec.Release(t.Context(), it.ID, work.Actor{Kind: work.Operator}, task); err != nil {
		t.Fatal(err)
	}
	r.tick(heldAgain)
	if r.to() != "task t1 event" {
		t.Errorf("given %s", r.to())
	}
}

func TestAPageThatFailsGoesToTheOrchestrator(t *testing.T) {
	r := newRig(t)
	it := r.owned("e1", oper)
	r.noPage = errors.New("no channel")
	r.Arrived(t.Context(), Arrival{Event: "e1", Item: it.ID, Urgent: true})
	for range 7 {
		r.tick(time.Minute)
	}
	if r.to() != "the orchestrator event" || r.given[0].m.Missed != "the operator" {
		t.Errorf("given %s", r.to())
	}
}

func TestAHeldItemIsAskedAbout(t *testing.T) {
	r := newRig(t)
	it := r.owned("e1", oper)
	r.clock.Add(2*time.Hour + time.Minute)
	if out, err := r.rec.Sweep(t.Context(), work.Sweep{}); err != nil || len(out.Held) != 1 {
		t.Fatalf("%+v %v", out, err)
	}
	r.tick(11 * time.Hour)
	if len(r.pages) != 0 {
		t.Errorf("too early: %q", r.pages)
	}
	for range 3 {
		r.tick(2 * time.Hour)
	}
	if len(r.pages) != 1 {
		t.Errorf("asked %d times: %q", len(r.pages), r.pages)
	}
	for range 2 {
		r.Arrived(t.Context(), Arrival{Event: "e2", Item: it.ID, Person: true})
	}
	if len(r.pages) != 2 || !strings.Contains(r.pages[1], "cannot wait") {
		t.Errorf("pages %q", r.pages)
	}
}

func TestAPushNobodyKnowsPausesTheWork(t *testing.T) {
	r := newRig(t)
	it := r.owned("e1", task)
	p := Push{Boundary: it.Boundary, Ref: work.PRRef("acme/web", 2), Head: "abc"}
	for want := true; ; want = false {
		if paused, err := r.Pushed(t.Context(), p); err != nil || paused != want {
			t.Fatalf("%v %v, want %v", paused, err, want)
		}
		if !want {
			break
		}
	}
	now := r.now(it.ID)
	if now.Status != work.Blocked || !owns(now.Owner, task) || r.to() != "task t1 pause" || len(r.pages) != 1 {
		t.Errorf("%+v, given %s, pages %q", now, r.to(), r.pages)
	}
	if _, err := r.Take(t.Context(), it.ID, "s1", work.Taken); err != nil {
		t.Fatal(err)
	}
	p.Head = "def"
	if paused, err := r.Pushed(t.Context(), p); err != nil || paused {
		t.Errorf("their own item: %v %v", paused, err)
	}
}

// Two daemons, or one that starts while the other stops: one message.
func TestTwoProcessesGiveOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k.db")
	a := rigOn(t, path)
	b := rigOn(t, path)
	b.clock = a.clock
	b.restart()
	it := a.owned("e1", task)
	a.fail["task t1"] = errors.New("busy")
	a.Arrived(t.Context(), Arrival{Event: "e1", Item: it.ID})
	a.fail = map[string]error{}
	a.clock.Add(time.Minute)
	var wg sync.WaitGroup
	for _, r := range []*rig{a, b} {
		wg.Add(1)
		go func() { defer wg.Done(); _ = r.Tick(t.Context()) }()
	}
	wg.Wait()
	if n := len(a.given) + len(b.given); n != 1 {
		t.Errorf("given %d times", n)
	}
}

// Two turns of the orchestrator are one owner: the turn that has an event is
// not sent it again.
func TestTheOrchestratorIsOneOwner(t *testing.T) {
	r := newRig(t)
	it := r.owned("e1", main_)
	if d := r.Arrived(t.Context(), Arrival{Event: "e2", Item: it.ID, Handler: work.Actor{Kind: work.Orchestrator, Session: "main/b"}}); d.Role != Works || r.to() != "" {
		t.Errorf("%+v, given %s", d, r.to())
	}
}

// Who handles an event today may show a moment after it was placed.
func TestAnArrivalWaitsForTodaysRoute(t *testing.T) {
	for _, tc := range []struct {
		handler work.Actor
		want    string
	}{{main_, ""}, {task, "the orchestrator event"}, {work.Actor{}, "the orchestrator event"}} {
		r := newRig(t)
		it := r.owned("e1", main_)
		if _, err := r.rec.Release(t.Context(), it.ID, main_, work.Actor{Kind: work.Orchestrator}); err != nil {
			t.Fatal(err)
		}
		r.Desk = New(r.rec, r.st, Options{Hands: r, Now: r.clock.Now, Handled: func(string) work.Actor { return tc.handler }})
		r.Arrived(t.Context(), Arrival{Event: "e2", Item: it.ID})
		if r.to() != "" {
			t.Errorf("given at once: %s", r.to())
		}
		r.tick(time.Minute)
		if got := strings.Replace(r.to(), "orchestrator main/a", "the orchestrator", 1); got != tc.want {
			t.Errorf("%s: given %q", tc.handler.Kind, got)
		}
	}
}
