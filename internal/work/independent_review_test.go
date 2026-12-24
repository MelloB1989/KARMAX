package work_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/work/worktest"
)

type contextT = context.Context

func live(t testing.TB, e *work.Engine) []work.Item {
	return must(e.List(ctx, work.Query{Limit: 1000}))(t)
}

// Z1: map the account (not the chat) of an unmapped chat with claimed work.
func TestZ1MappingAccountLeavesChatIsland(t *testing.T) {
	e, c := worktest.New(t)
	th := work.Ref{Kind: work.RefThread, Key: "th1"}
	a := attachOrCreate(t, e, inChat("e1", "x", th)).Item
	must(e.Claim(ctx, work.Claim{Item: a.ID, By: task("t1")}))(t)
	r := must(e.SetMapping(ctx, work.AccountKey("gchat", "bot"), "alpha"))(t)
	c.Add(time.Minute)
	b := attachOrCreate(t, e, inChat("e2", "x", th)).Item
	w := must(e.Claim(ctx, work.Claim{Item: b.ID, By: task("t2")}))(t)
	t.Logf("moved=%v first=%s/%s second=%s/%s won=%v", r.Items, a.Boundary, a.ID, b.Boundary, b.ID, w.Won)
	if n := len(live(t, e)); n != 1 || w.Won {
		t.Fatalf("%d live items for one thread, second claim won=%v", n, w.Won)
	}
}

// Z2: correct a wrong mapping.
func TestZ2RemapLeavesWorkBehind(t *testing.T) {
	e, _ := worktest.New(t)
	o := work.OwnerKey("github.com", "some-org")
	must(e.SetMapping(ctx, o, "alpha"))(t)
	a := attachOrCreate(t, e, prNotice("e1", "l", "some-org/app", 1)).Item
	must(e.Claim(ctx, work.Claim{Item: a.ID, By: task("t1")}))(t)
	must(e.SetMapping(ctx, o, "beta"))(t)
	b := attachOrCreate(t, e, prNotice("e2", "l", "some-org/app", 1)).Item
	w := must(e.Claim(ctx, work.Claim{Item: b.ID, By: task("t2")}))(t)
	if n := len(live(t, e)); n != 1 || w.Won {
		t.Fatalf("%d live items for one PR (%s, %s), second claim won=%v", n, a.Boundary, b.Boundary, w.Won)
	}
}

// Z3: two accounts seen alone, then together.
func TestZ3TwoAccountsIsland(t *testing.T) {
	e, _ := worktest.New(t)
	x, y := work.AccountKey("mail", "a"), work.AccountKey("mail", "b")
	th := work.Ref{Kind: work.RefThread, Key: "th"}
	ev := func(id string, ks ...string) work.Event {
		return work.Event{ID: id, Title: id, Arrival: work.Arrival{Accounts: ks}, Refs: []work.Ref{th}}
	}
	attachOrCreate(t, e, work.Event{ID: "e0", Arrival: work.Arrival{Accounts: []string{y}}})
	a := attachOrCreate(t, e, ev("e1", x, y)).Item
	r := must(e.SetMapping(ctx, y, "alpha"))(t)
	b := attachOrCreate(t, e, ev("e2", x, y)).Item
	if len(live(t, e)) != 2 { // e0's and the thread's
		t.Fatalf("moved %v; a=%s b=%s live=%d", r.Items, a.Boundary, b.Boundary, len(live(t, e)))
	}
}

// Z4: a session whose directory is alpha and remote is beta.
func TestZ4SessionConflictIslandIsClaimedByRemap(t *testing.T) {
	e, _ := worktest.New(t)
	must(e.SetMapping(ctx, work.DirKey("/w/alpha"), "alpha"))(t)
	o := work.OwnerKey("github.com", "beta-org")
	must(e.SetMapping(ctx, o, "beta"))(t)
	b := must(e.SessionBoundary(ctx, "/w/alpha", "git@github.com:beta-org/x.git"))(t)
	must(e.AddNote(ctx, work.Note{Boundary: b, Text: "alpha secret", ExpiresAt: 1 << 40}))(t)
	must(e.SetMapping(ctx, o, "beta"))(t)
	if n := must(e.Notes(ctx, work.NoteQuery{Boundary: "beta"}))(t); len(n) != 0 {
		t.Fatalf("beta now holds %q", n[0].Text)
	}
}

// Z5: a second dead turn.
func TestZ5SecondDeadTurnIsSilent(t *testing.T) {
	e, c := worktest.New(t)
	it := newItem(t, e, "e1")
	for i := 1; i <= 2; i++ {
		must(e.Claim(ctx, work.Claim{Item: it.ID, By: turn(fmt.Sprint("s", i))}))(t)
		c.Add(11 * time.Minute)
		s := must(e.Sweep(ctx, work.Sweep{}))(t)
		n := len(s.Redeliver) + len(s.TakenOver) + len(s.Held) + len(s.Stuck) + len(s.Quiet) + len(s.Ownerless)
		got := must(e.Get(ctx, it.ID))(t)
		t.Logf("death %d: told %d, %s owner %q", i, n, got.Status, got.Owner.Kind)
		if n == 0 {
			t.Errorf("death %d: nobody told", i)
		}
	}
	for d := 0; d < 13; d++ {
		c.Add(24 * time.Hour)
		s := must(e.Sweep(ctx, work.Sweep{}))(t)
		if n := len(s.Redeliver) + len(s.TakenOver) + len(s.Held) + len(s.Stuck) + len(s.Quiet) + len(s.Ownerless); n != 0 {
			return
		}
	}
	t.Fatal("13 days later still nobody told")
}

// Z6: suspended machine: the live turn's item is redelivered.
func TestZ6PausedMachine(t *testing.T) {
	e, c := worktest.New(t)
	it := newItem(t, e, "e1")
	me := turn("s1")
	me.Epoch = must(e.Claim(ctx, work.Claim{Item: it.ID, By: me}))(t).Item.Epoch
	must(e.Sweep(ctx, work.Sweep{}))(t)
	c.Add(30 * time.Minute) // lid closed; the turn is still there
	s := must(e.Sweep(ctx, work.Sweep{Alive: func(_ contextT, _ work.Item) work.Liveness { return work.Alive }}))(t)
	if len(s.Redeliver) != 0 {
		w := must(e.Claim(ctx, work.Claim{Item: it.ID, By: turn("s2")}))(t)
		t.Fatalf("live turn's item redelivered, second claim won=%v", w.Won)
	}
}

// Z7: claimed while the clock was a year ahead.
func TestZ7ClockAhead(t *testing.T) {
	e, c := worktest.New(t)
	it := newItem(t, e, "e1")
	c.Add(365 * 24 * time.Hour)
	must(e.Claim(ctx, work.Claim{Item: it.ID, By: task("t1")}))(t)
	c.Add(-365 * 24 * time.Hour)
	for i := 0; i < 30; i++ {
		c.Add(24 * time.Hour)
		must(e.Sweep(ctx, work.Sweep{Alive: func(contextT, work.Item) work.Liveness { return work.Dead }}))(t)
	}
	if g := must(e.Get(ctx, it.ID))(t); g.Owner.Kind == work.Task {
		t.Fatalf("a dead task still owns it 30 days on; lease until %s", time.Unix(g.Owner.LeaseUntil, 0))
	}
}

// other is another machine on the same GitLoom.
func (r *copyRig) other(t testing.TB) (*work.Engine, *work.Copier) {
	e := worktest.OpenAs(t, worktest.Store(t, ":memory:"), r.c, "another-machine")
	return e, work.NewCopier(e, r.client())
}

// Z8: two installs, one remote: the second is refused, before it takes
// anything over, and says why.
func TestZ8TwoInstalls(t *testing.T) {
	r := newRig(t)
	it := attachOrCreate(t, r.e, prNotice("e1", "l", "some-org/app", 1)).Item
	must(r.e.Claim(ctx, work.Claim{Item: it.ID, By: task("t1")}))(t)
	r.step()
	before := r.srv.Rows()
	e2, c2 := r.other(t)
	attachOrCreate(t, e2, prNotice("e1", "l", "some-org/app", 1)) // written before GitLoom was reached
	for range 3 {
		if _, err := c2.Step(ctx); !errors.Is(err, work.ErrInstall) || !strings.Contains(err.Error(), "karmax work install take") {
			t.Fatalf("the second install is not refused: %v", err)
		}
		r.c.Add(2 * time.Minute)
	}
	if err := c2.Flush(ctx); !errors.Is(err, work.ErrInstall) {
		t.Fatalf("a flush goes past the refusal: %v", err)
	}
	if _, err := e2.Create(ctx, inChat("e2", "x"), nil); !errors.Is(err, work.ErrInstall) {
		t.Fatalf("the second install still writes: %v", err)
	}
	if st := e2.Status(); st.OtherInstall == "" || !st.Degraded {
		t.Fatalf("%+v", st)
	}
	if _, err := e2.Get(ctx, it.ID); !errors.Is(err, work.ErrNotFound) {
		t.Fatalf("the second install took a row over: %v", err)
	}
	if after := r.srv.Rows(); len(after) != len(before) {
		t.Fatal("the second install wrote to GitLoom")
	}
	r.step() // the first goes on
	must(r.e.Create(ctx, inChat("e3", "x"), nil))(t)
}

// Z8b: moving to the other machine. What both had for one PR becomes one item,
// and the machine that was left writes nothing any more.
func TestZ8bMovingToAnotherMachine(t *testing.T) {
	r := newRig(t)
	it := attachOrCreate(t, r.e, prNotice("e1", "l", "some-org/app", 1)).Item
	must(r.e.Claim(ctx, work.Claim{Item: it.ID, By: task("t1")}))(t)
	r.step()
	r.c.Add(time.Second)
	e2, c2 := r.other(t)
	mine := attachOrCreate(t, e2, prNotice("e1", "l", "some-org/app", 1)).Item
	must(e2.Claim(ctx, work.Claim{Item: mine.ID, By: task("t2")}))(t)
	if _, err := c2.Step(ctx); !errors.Is(err, work.ErrInstall) {
		t.Fatal(err)
	}
	if err := e2.TakeInstall(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := c2.Step(ctx); err != nil {
		t.Fatal(err)
	}
	if n := live(t, e2); len(n) != 1 || n[0].ID != it.ID || n[0].Owner.Sessions[0] != "t1" {
		t.Fatalf("one PR is %d live items: %+v", len(n), n)
	}
	s := must(e2.Sweep(ctx, work.Sweep{}))(t)
	if len(s.Displaced) != 1 || s.Displaced[0].OwnerMoves[0].Owner.Sessions[0] != "t2" {
		t.Fatalf("t2 is still at work and nobody says so: %+v", s.Displaced)
	}
	if p := attachOrCreate(t, e2, prNotice("e3", "l", "some-org/app", 1)); p.Item.ID != it.ID {
		t.Fatal("the PR started again")
	}
	r.c.Add(2 * time.Minute)
	if _, err := r.cp.Step(ctx); !errors.Is(err, work.ErrInstall) {
		t.Fatalf("the machine that was left goes on: %v", err)
	}
	if _, err := r.e.Create(ctx, inChat("e2", "x"), nil); !errors.Is(err, work.ErrInstall) {
		t.Fatal(err)
	}
	// Restarting it does not take the record back.
	r.restart()
	if _, err := r.cp.Step(ctx); !errors.Is(err, work.ErrInstall) {
		t.Fatal(err)
	}
}

// A copy of the whole machine has the same install id. The one that started
// last keeps the record; the other stops, and does not take it back.
func TestACopiedMachineIsAnotherInstall(t *testing.T) {
	r := newRig(t)
	r.step()
	e2 := worktest.Open(t, worktest.Store(t, ":memory:"), r.c)
	c2 := work.NewCopier(e2, r.client())
	if _, err := c2.Step(ctx); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		r.c.Add(2 * time.Minute)
		if _, err := r.cp.Step(ctx); !errors.Is(err, work.ErrInstall) {
			t.Fatalf("both copies go on: %v", err)
		}
		if _, err := c2.Step(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

// Z9: a namespace error is not the rows' fault.
func TestZ9NamespaceErrorQuarantinesEverything(t *testing.T) {
	r := newRig(t)
	for i := 0; i < 3; i++ {
		newItem(t, r.e, fmt.Sprint("e", i))
	}
	bad := work.NewCopier(r.e, work.NewStateClient(r.srv.URL, "wrong-ns", worktest.StateKey))
	bad.Step(ctx)
	t.Logf("bad config: %+v", r.e.Status())
	r.restart()
	r.step()
	r.c.Add(25 * time.Hour)
	r.step()
	if s := r.e.Status(); s.Quarantined != 0 || len(r.srv.Rows()) == 0 {
		t.Fatalf("fixed, restarted and compared twice: %d quarantined, %d rows in GitLoom", s.Quarantined, len(r.srv.Rows()))
	}
}

// Z10: long session names and refs overflow the row.
func TestZ10Oversize(t *testing.T) {
	r := newRig(t)
	it := newItem(t, r.e, "e1")
	must(r.e.Claim(ctx, work.Claim{Item: it.ID, By: task(strings.Repeat("s", 40000))}))(t)
	jt := newItem(t, r.e, "e2")
	must(r.e.Update(ctx, jt.ID, operator, work.Change{Watch: strings.Repeat("w", 40000)}))(t)
	ev := inChat("e3", "z")
	for i := 0; i < 40; i++ {
		ev.Refs = append(ev.Refs, work.Ref{Kind: work.RefThread, Key: fmt.Sprint(i, strings.Repeat("k", 1000))})
	}
	attachOrCreate(t, r.e, ev)
	r.step()
	if s := r.e.Status(); s.Quarantined != 0 {
		t.Fatalf("%d quarantined: %v", s.Quarantined, s.Quarantine)
	}
}

// Z11: off still writes.
func TestZ11OffWrites(t *testing.T) {
	st := worktest.Store(t, ":memory:")
	e := work.New(st, work.Options{})
	p, err := e.Create(ctx, inChat("e", "x"), nil)
	if err == nil {
		t.Fatalf("mode %s wrote %s", e.Status().Mode, p.Item.ID)
	}
}

// Z12: join moves the owner and makes its own epoch stale.
func TestZ12JoinStalesTheOwner(t *testing.T) {
	e, _ := worktest.New(t)
	a, b := attachOrCreate(t, e, inChat("a", "x")).Item, attachOrCreate(t, e, inChat("b", "x")).Item
	me := task("t1")
	me.Epoch = must(e.Claim(ctx, work.Claim{Item: a.ID, By: me}))(t).Item.Epoch
	j := must(e.Join(ctx, a.ID, b.ID, operator))(t)
	if !j.Owner.Held && j.Owner.Kind != work.Task {
		t.Fatalf("%+v", j.Owner)
	}
	if _, err := e.Finish(ctx, work.Finish{Item: a.ID, By: me, Outcome: "done"}); err != nil {
		t.Fatalf("the owner's own result is refused: %v", err)
	}
}

// Z13: two processes on one SQLite file.
func TestZ13TwoProcesses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k.db")
	c := worktest.NewClock()
	es := []*work.Engine{worktest.Open(t, worktest.Store(t, path), c), worktest.Open(t, worktest.Store(t, path), c)}
	it := newItem(t, es[0], "e1")
	var wg sync.WaitGroup
	var mu sync.Mutex
	won, errs := 0, map[string]int{}
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := es[i%2].Claim(ctx, work.Claim{Item: it.ID, By: task(fmt.Sprint("t", i))})
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs[err.Error()]++
			}
			if got.Won && err == nil {
				won++
			}
		}()
	}
	wg.Wait()
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := es[i%2].Create(ctx, inChat(fmt.Sprint("n", i), "x"), nil)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs["create: "+err.Error()]++
			}
		}()
	}
	wg.Wait()
	if won != 1 || len(errs) != 0 {
		t.Fatalf("won %d, errors %v", won, errs)
	}
}

// Z14: receipts and routes for ever.
func TestZ14NeverPruned(t *testing.T) {
	e, c := worktest.New(t)
	must(0, e.AddReceipt(ctx, work.Receipt{Session: "s", Hash: "h"}))(t)
	must(e.AddRoute(ctx, work.Route{EventID: "e"}))(t)
	it := newItem(t, e, "e1")
	must(e.Finish(ctx, work.Finish{Item: it.ID, By: operator, Outcome: "x"}))(t)
	c.Add(3 * 365 * 24 * time.Hour)
	must(e.Sweep(ctx, work.Sweep{}))(t)
	a, b := must(e.Receipts(ctx, "s", 0))(t), must(e.Routes(ctx, false, 0))(t)
	d := must(e.List(ctx, work.Query{States: work.AllStates}))(t)
	if len(a)+len(b)+len(d) != 0 {
		t.Fatalf("3 years on: %d receipts, %d routes, %d done items", len(a), len(b), len(d))
	}
}

// Z17: a poison row that always answers 500.
func TestZ17PoisonRow(t *testing.T) {
	r := newRig(t)
	bad := newItem(t, r.e, "bad")
	r.srv.Refuse(func(key, _ string) (int, string) {
		if strings.Contains(key, bad.ID) {
			return 500, "internal"
		}
		return 0, ""
	})
	for i := 0; i < 5; i++ {
		newItem(t, r.e, fmt.Sprint("ok", i))
	}
	var worst time.Duration
	for i := 0; i < 60; i++ {
		it := newItem(t, r.e, fmt.Sprint("n", i))
		at := r.c.Now()
		for {
			r.cp.Step(ctx)
			if _, ok := r.srv.Rows()[it.Boundary+"/item/"+it.ID]; ok {
				break
			}
			r.c.Add(time.Second)
			if r.c.Now().Sub(at) > time.Hour {
				t.Fatal("blocked an hour")
			}
		}
		worst = max(worst, r.c.Now().Sub(at))
		r.c.Add(time.Minute)
	}
	if worst != 0 {
		t.Fatalf("a good row waited %v for the bad one", worst)
	}
}
