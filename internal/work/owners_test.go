package work_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/work/worktest"
)

func ids(items []work.Item) (out []string) {
	for _, it := range items {
		out = append(out, it.ID)
	}
	return
}

func TestAnOwnerlessItemIsNamedUntilSomebodySeesToIt(t *testing.T) {
	t.Parallel()
	e, c := worktest.New(t)
	it := newItem(t, e, "1")
	die := func(who string) work.Swept {
		must(e.Claim(ctx, work.Claim{Item: it.ID, By: turn(who)}))(t)
		c.Add(11 * time.Minute)
		return must(e.Sweep(ctx, work.Sweep{}))(t)
	}
	named := func() []work.Item { c.Add(time.Minute); return must(e.Sweep(ctx, work.Sweep{}))(t).Ownerless }
	first := die("s1")
	if len(first.Redeliver) != 1 || len(first.Ownerless) != 1 || len(named()) != 1 {
		t.Fatalf("%+v", first)
	}
	if err := e.MarkTold(ctx, first.Ownerless[0]); err != nil {
		t.Fatal(err)
	}
	if n := named(); len(n) != 0 {
		t.Fatalf("told, and named again: %v", ids(n))
	}
	if s := die("s2"); len(s.Ownerless) != 1 { // a new death is told again
		t.Fatalf("%+v", s)
	}
	if err := e.MarkTold(ctx, first.Ownerless[0]); err != nil { // the old answer says nothing about it
		t.Fatal(err)
	}
	if len(named()) != 1 {
		t.Fatal("an old MarkTold hid a new death")
	}
	must(e.Claim(ctx, work.Claim{Item: it.ID, By: turn("s3")}))(t)
	if n := named(); len(n) != 0 {
		t.Fatalf("claimed, and named: %v", ids(n))
	}
	must(e.Release(ctx, it.ID, turn("s3"), work.Actor{}))(t)
	if n := named(); len(n) != 0 {
		t.Fatalf("let go by an owner who lives: %v", ids(n))
	}
}

func TestAJoinNamesBothOwnersAndKeepsAMovedEpochGood(t *testing.T) {
	t.Parallel()
	e, c := worktest.New(t)
	a, b, d := newItem(t, e, "a"), newItem(t, e, "b"), newItem(t, e, "d")
	epoch := func(it work.Item, by work.Actor) work.Actor {
		by.Epoch = must(e.Claim(ctx, work.Claim{Item: it.ID, By: by}))(t).Item.Epoch
		return by
	}
	t1 := epoch(a, task("t1"))
	step := "x"
	// a into b, b into d: t1 moves twice, and its first epoch still counts.
	got := joinIn(t, e, a, b)
	if len(got.OwnerMoves) != 1 || got.OwnerMoves[0].Lost() || got.OwnerMoves[0].Now != got.Epoch {
		t.Fatalf("%+v", got.OwnerMoves)
	}
	joinIn(t, e, b, d)
	must(e.Update(ctx, a.ID, t1, work.Change{NextStep: &step}))(t)
	_, err := e.Update(ctx, a.ID, work.Actor{Kind: work.Task, Session: "t9", Epoch: t1.Epoch}, work.Change{NextStep: &step})
	if err == nil {
		t.Fatal("somebody else used the moved epoch")
	}
	// Both owned: into's stays, and from's is told until marked.
	f := newItem(t, e, "f")
	t2 := epoch(f, task("t2"))
	joinIn(t, e, f, d)
	_, err = e.Update(ctx, f.ID, t2, work.Change{NextStep: &step})
	if err == nil {
		t.Fatal("the displaced owner still writes")
	}
	alive := work.Sweep{Alive: func(contextT, work.Item) work.Liveness { return work.Alive }}
	for range 3 {
		c.Add(time.Minute)
		if s := must(e.Sweep(ctx, alive))(t); len(s.Displaced) != 1 {
			t.Fatalf("%+v", s.Displaced)
		}
	}
	s := must(e.Sweep(ctx, alive))(t)
	if err := e.MarkTold(ctx, s.Displaced[0]); err != nil {
		t.Fatal(err)
	}
	if s := must(e.Sweep(ctx, alive))(t); len(s.Displaced) != 0 {
		t.Fatalf("%+v", s.Displaced)
	}
	// The operator is never displaced by a machine.
	g := newItem(t, e, "g")
	must(e.Claim(ctx, work.Claim{Item: g.ID, By: operator}))(t)
	if got := joinIn(t, e, g, d); got.Owner.Kind != work.Operator {
		t.Fatalf("%+v", got.Owner)
	}
}

// Two items of one owner, at the same epoch by chance: every epoch that led to
// either still counts.
func TestAJoinOfOneOwnersItemsKeepsEveryEpoch(t *testing.T) {
	t.Parallel()
	e, _ := worktest.New(t)
	a, b, d, f := newItem(t, e, "a"), newItem(t, e, "b"), newItem(t, e, "d"), newItem(t, e, "f")
	t1 := task("t1")
	t1.Epoch = must(e.Claim(ctx, work.Claim{Item: a.ID, By: t1}))(t).Item.Epoch
	joinIn(t, e, a, b)
	want := joinIn(t, e, b, d).Epoch
	for got := int64(0); got != want; {
		if got > want {
			t.Fatalf("epoch %d, past %d", got, want)
		}
		if got > 0 {
			by := task("t1")
			by.Epoch = got
			must(e.Release(ctx, f.ID, by, work.Actor{}))(t)
		}
		got = must(e.Claim(ctx, work.Claim{Item: f.ID, By: task("t1")}))(t).Item.Epoch
	}
	joinIn(t, e, d, f)
	step := "x"
	must(e.Update(ctx, a.ID, t1, work.Change{NextStep: &step}))(t)
}

// joinIn joins two items of unmapped chats by mapping them to one company.
func joinIn(t testing.TB, e *work.Engine, from, into work.Item) work.Item {
	t.Helper()
	for _, it := range []work.Item{from, into} {
		it = follow(t, e, it.ID)
		if work.IsIsland(it.Boundary) {
			must(e.SetMapping(ctx, it.Arrival.Chats[0], "alpha"))(t)
		}
	}
	return must(e.Join(ctx, from.ID, into.ID, operator))(t)
}

func TestAfterASleepEachLeaseIsExcusedOnce(t *testing.T) {
	t.Parallel()
	e, c := worktest.New(t)
	it := newItem(t, e, "1")
	must(e.Claim(ctx, work.Claim{Item: it.ID, By: turn("s1")}))(t)
	every := work.Sweep{Every: time.Minute}
	must(e.Sweep(ctx, every))(t)
	c.Add(30 * time.Minute)
	if s := must(e.Sweep(ctx, every))(t); len(s.Ownerless) != 0 {
		t.Fatal("the machine slept, and the turn was given away")
	}
	if w := must(e.Claim(ctx, work.Claim{Item: it.ID, By: turn("s2")}))(t); w.Won {
		t.Fatal("a second claim won")
	}
	c.Add(time.Minute)
	if s := must(e.Sweep(ctx, every))(t); len(s.Ownerless) != 1 {
		t.Fatal("a turn that did not come back is never let go")
	}
	// Sweeps that are always far apart must not excuse it for ever.
	must(e.Claim(ctx, work.Claim{Item: it.ID, By: turn("s3")}))(t)
	n := 0
	for range 3 {
		c.Add(time.Hour)
		n += len(must(e.Sweep(ctx, every))(t).Ownerless)
	}
	if n == 0 {
		t.Fatal("excused for ever")
	}
	// A live turn keeps its item however long it takes.
	must(e.Claim(ctx, work.Claim{Item: it.ID, By: turn("s4")}))(t)
	for range 50 {
		c.Add(time.Minute)
		s := must(e.Sweep(ctx, work.Sweep{Alive: func(contextT, work.Item) work.Liveness { return work.Alive }}))(t)
		if len(s.Ownerless) != 0 {
			t.Fatal("a live turn lost its item")
		}
	}
}

func TestNoLeaseIsLongerThanADay(t *testing.T) {
	t.Parallel()
	e, c := worktest.New(t)
	it := newItem(t, e, "1")
	limit := func() {
		t.Helper()
		if g := follow(t, e, it.ID); g.Owner.LeaseUntil > c.Now().Add(24*time.Hour).Unix() {
			t.Fatalf("until %v", time.Unix(g.Owner.LeaseUntil, 0))
		}
	}
	must(e.Claim(ctx, work.Claim{Item: it.ID, By: task("t1"), Lease: 1000 * time.Hour}))(t)
	limit()
	c.Add(300 * 24 * time.Hour)
	must(e.Claim(ctx, work.Claim{Item: it.ID, By: task("t1")}))(t)
	must(e.Heartbeat(ctx, work.Beat{Session: "t1", Kind: work.Task, Directory: "/x"}))(t)
	c.Add(-300 * 24 * time.Hour)
	step := "x"
	must(e.Update(ctx, it.ID, task("t1"), work.Change{NextStep: &step}))(t)
	limit()
	must(e.Heartbeat(ctx, work.Beat{Session: "t1", Kind: work.Task, Directory: "/x"}))(t)
	limit()
}

func TestEverythingFitsAndNothingIsKeptForEver(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	long := strings.Repeat("é", 5000)
	var refs []work.Ref
	for i := range 60 {
		refs = append(refs, work.Ref{Kind: work.RefBranch, Key: fmt.Sprint(i, strings.Repeat("k", 180))})
	}
	ev := inChat("1", "one", refs...)
	ev.Title, ev.What, ev.Audience = long, long, "conv:"+long
	it := must(r.e.Create(ctx, ev, nil))(t).Item
	by := task(long)
	must(r.e.Claim(ctx, work.Claim{Item: it.ID, By: by}))(t)
	for i := range 40 {
		s := fmt.Sprint(i, long)
		must(r.e.Update(ctx, it.ID, by, work.Change{Summary: &long, NextStep: &long, WaitingFor: &long, Watch: s, Help: &work.Helper{Session: s, Role: long}}))(t)
	}
	must(r.e.Heartbeat(ctx, work.Beat{Session: long, Kind: work.Task, Directory: "/" + long, Remote: long, Branch: long, Head: long}))(t)
	must(r.e.AddNote(ctx, work.Note{Item: it.ID, Text: long[:2000], Audience: "conv:" + long, ExpiresAt: r.c.Now().Add(time.Hour).Unix()}))(t)
	if v := must(r.e.View(ctx, it.ID, "conv:"+long))(t); v.Count != 1 {
		t.Fatal("a long chat name is not itself")
	}
	r.step()
	r.same()
	if s := r.e.Status(); s.Quarantined != 0 {
		t.Fatalf("%+v", s)
	}
	if err := r.e.AddReceipt(ctx, work.Receipt{Session: "s", Hash: "h", At: r.c.Now().Unix()}); err != nil {
		t.Fatal(err)
	}
	must(r.e.Finish(ctx, work.Finish{Item: it.ID, By: by, Outcome: "ok"}))(t)
	r.step()
	r.c.Add(200 * 24 * time.Hour)
	must(r.e.Sweep(ctx, work.Sweep{}))(t)
	if _, err := r.e.Get(ctx, it.ID); err == nil {
		t.Fatal("finished work is kept for ever")
	}
	if n := must(r.e.Receipts(ctx, "s", 10))(t); len(n) != 0 {
		t.Fatal("receipts are kept for ever")
	}
	if err := r.st.WorkRead(func(tx *store.WorkTx) error {
		p, err := tx.PlacesOfKind("arrival")
		if len(p) != 0 {
			return fmt.Errorf("%d places left", len(p))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSwitchedOffNothingIsWritten(t *testing.T) {
	t.Parallel()
	st, c := worktest.Store(t, ":memory:"), worktest.NewClock()
	srv := worktest.NewStateServer(t, c.Now)
	e := work.New(st, work.Options{Now: c.Now})
	_, err := e.Create(ctx, inChat("1", "one"), nil)
	wantErr(t, err, work.ErrOff)
	_, err = e.Heartbeat(ctx, work.Beat{Session: "s", Kind: work.Task, Directory: "/x"})
	wantErr(t, err, work.ErrOff)
	wantErr(t, e.TakeInstall(ctx), work.ErrOff)
	must(e.Boundary(ctx, inChat("1", "one").Arrival))(t)
	work.NewCopier(e, work.NewStateClient(srv.URL, worktest.StateNamespace, worktest.StateKey)).Run(ctx)
	if srv.Puts() != 0 {
		t.Fatal("wrote to GitLoom")
	}
	if err := st.WorkRead(func(tx *store.WorkTx) error {
		p, err := tx.PlacesOfKind("arrival")
		if _, ok, _ := tx.Install(); ok || len(p) != 0 {
			return fmt.Errorf("rows: install %v, %d places", ok, len(p))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAWrongNamespaceWaitsForItsSetting(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	newItem(t, r.e, "1")
	r.cp = work.NewCopier(r.e, work.NewStateClient(r.srv.URL, "wrong", worktest.StateKey))
	for range 20 {
		_, err := r.cp.Step(ctx)
		if s := r.e.Status(); s.Quarantined != 0 || s.StuckSince == 0 {
			t.Fatalf("%v %+v", err, s)
		}
		r.c.Add(6 * time.Minute)
	}
	r.restart() // with the setting put right
	r.c.Add(6 * time.Minute)
	r.step()
	r.same()
}

// A write can be stored and its answer lost. The install's row, too, is then
// found again and not written twice, and is not taken for another install's.
func TestALostAnswerWritesNothingTwice(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	seen := map[string]bool{}
	r.srv.Lose(func(key string) bool { was := seen[key]; seen[key] = true; return !was })
	r.busy()
	for range 10 {
		_, _ = r.cp.Step(ctx)
		r.c.Add(6 * time.Minute)
	}
	r.same()
	for k, row := range r.srv.Rows() {
		if row.Version != 1 {
			t.Errorf("%s was written %d times", k, row.Version)
		}
	}
}

// However often an item is joined after, whoever lost it is still told.
func TestManyJoinsForgetNobody(t *testing.T) {
	t.Parallel()
	e, _ := worktest.New(t)
	into, lost := newItem(t, e, "into"), newItem(t, e, "lost")
	must(e.Claim(ctx, work.Claim{Item: into.ID, By: operator}))(t)
	must(e.Claim(ctx, work.Claim{Item: lost.ID, By: task("t1")}))(t)
	joinIn(t, e, lost, into)
	for i := range 14 {
		more := newItem(t, e, fmt.Sprint("n", i))
		must(e.Claim(ctx, work.Claim{Item: more.ID, By: operator}))(t)
		must(e.Release(ctx, more.ID, operator, work.Actor{}))(t)
		must(e.Claim(ctx, work.Claim{Item: more.ID, By: operator}))(t)
		joinIn(t, e, more, into)
	}
	alive := work.Sweep{Every: time.Minute, Alive: func(contextT, work.Item) work.Liveness { return work.Alive }}
	d := must(e.Sweep(ctx, alive))(t).Displaced
	if len(d) != 1 || !slices.ContainsFunc(d[0].OwnerMoves, func(m work.OwnerMove) bool { return m.Lost() && slices.Contains(m.Owner.Sessions, "t1") }) {
		t.Fatalf("%+v", d)
	}
}

// Many owners still to be told do not end the epoch the owner works under.
func TestUntoldOwnersDoNotEndAnEpoch(t *testing.T) {
	t.Parallel()
	e, _ := worktest.New(t)
	first, into := newItem(t, e, "first"), newItem(t, e, "into")
	me := task("me")
	me.Epoch = must(e.Claim(ctx, work.Claim{Item: first.ID, By: me}))(t).Item.Epoch
	joinIn(t, e, first, into) // me's epoch leads to a later one now
	const others = 25
	for i := range others {
		it := newItem(t, e, fmt.Sprint("n", i))
		must(e.Claim(ctx, work.Claim{Item: it.ID, By: task(fmt.Sprint("t", i))}))(t)
		got := joinIn(t, e, it, into)
		if !got.OwnerMoves[0].Lost() || got.Owner.Sessions[0] != "me" {
			t.Fatalf("%+v", got)
		}
	}
	step := "x"
	must(e.Update(ctx, first.ID, me, work.Change{NextStep: &step}))(t)
}

// An owner died, and before anybody heard of it the item was joined into one
// that never had an owner, by hand or by the map.
func TestAJoinCarriesADeadOwner(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"by hand", "by the map"} {
		e, c := worktest.New(t)
		for _, a := range []string{"a", "b"} {
			if how == "by hand" || a == "a" {
				must(e.SetMapping(ctx, work.AccountKey("mail", a), "alpha"))(t)
			}
		}
		thread := "T2"
		if how == "by the map" {
			thread = "T1"
		}
		into := attachOrCreate(t, e, mailOn("m1", "a", "one", "T1")).Item
		from := attachOrCreate(t, e, mailOn("m2", "b", "two", thread)).Item
		must(e.Claim(ctx, work.Claim{Item: from.ID, By: task("t1")}))(t)
		dead := work.Sweep{Every: time.Minute, Alive: func(contextT, work.Item) work.Liveness { return work.Dead }}
		for range 3 { // the first after a lease ran out excuses it
			c.Add(40 * time.Minute)
			must(e.Sweep(ctx, dead))(t)
		}
		if how == "by hand" {
			must(e.Join(ctx, from.ID, into.ID, operator))(t)
		} else {
			must(e.SetMapping(ctx, work.AccountKey("mail", "b"), "alpha"))(t)
		}
		if got := must(e.Sweep(ctx, dead))(t).Ownerless; len(got) != 1 || got[0].ID != into.ID {
			t.Errorf("%s: nobody is told that the work has no owner: %+v", how, got)
		}
	}
}

// Owners who no longer fit on the item are counted, with when they lost it,
// also once it is joined into another one.
func TestOwnersWhoDoNotFitAreCounted(t *testing.T) {
	t.Parallel()
	e, c := worktest.New(t)
	into := newItem(t, e, "into")
	must(e.Claim(ctx, work.Claim{Item: into.ID, By: task("me")}))(t)
	const others = 30
	var at []int64
	for i := range others {
		c.Add(time.Minute)
		it := newItem(t, e, fmt.Sprint("n", i))
		must(e.Claim(ctx, work.Claim{Item: it.ID, By: task(fmt.Sprint("t", i))}))(t)
		joinIn(t, e, it, into)
		at = append(at, c.Now().Unix())
	}
	check := func(id string, total int) {
		t.Helper()
		it := follow(t, e, id)
		named := 0
		for _, m := range it.OwnerMoves {
			if m.Lost() {
				named++
			}
		}
		if x := it.Earlier; named+x.Count != total || x.Count == 0 || x.From != at[0] || x.To != at[x.Count-1] {
			t.Errorf("%d named, and %+v; want %d in all, the first at %d", named, x, total, at[0])
		}
	}
	check(into.ID, others)
	last := newItem(t, e, "last")
	joinIn(t, e, into, last)
	check(last.ID, others)
}
