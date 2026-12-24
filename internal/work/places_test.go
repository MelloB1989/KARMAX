package work_test

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/work/worktest"
)

// stored is every row of a boundary, as text.
func stored(t testing.TB, st *store.Store, boundary string) string {
	t.Helper()
	var b strings.Builder
	if err := st.WorkRead(func(tx *store.WorkTx) error {
		items, err := tx.Items(store.WorkItemFilter{Boundary: boundary})
		if err != nil {
			return err
		}
		for _, r := range items {
			b.WriteString(r.Doc + "\n")
			evs, err := tx.Events(r.ID, "", 0)
			if err != nil {
				return err
			}
			for _, e := range evs {
				fmt.Fprintf(&b, "%+v\n", e)
			}
		}
		notes, err := tx.NotesOf(boundary, "", "", 0, 0)
		if err != nil {
			return err
		}
		for _, n := range notes {
			b.WriteString(n.Doc + "\n")
		}
		rows, err := tx.StateRows("", 100000)
		for _, r := range rows {
			if r.Boundary == boundary && r.ExpiresAt == 0 {
				b.WriteString(r.Key + " " + r.Value + "\n")
			}
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// follow is the item an id leads to now.
func follow(t testing.TB, e *work.Engine, id string) work.Item {
	t.Helper()
	it := must(e.Get(ctx, id))(t)
	for range 20 {
		if it.JoinedInto == "" {
			return it
		}
		it = must(e.Get(ctx, it.JoinedInto))(t)
	}
	t.Fatalf("%s leads round in a circle", id)
	return it
}

func TestACorrectedMappingTakesEverythingAlongAndLeavesNoText(t *testing.T) {
	t.Parallel()
	st, c := worktest.Store(t, ":memory:"), worktest.NewClock()
	e := worktest.Open(t, st, c)
	mine, theirs := work.OwnerKey("github.com", "org-a"), work.OwnerKey("github.com", "org-b")
	must(e.SetMapping(ctx, mine, "alpha"))(t)
	must(e.SetMapping(ctx, theirs, "alpha"))(t) // wrong
	a := attachOrCreate(t, e, prNotice("a1", "l", "org-a/x", 1)).Item
	ev := prNotice("b1", "l", "org-b/x", 1)
	ev.Title, ev.What = "marigold", "marigold event"
	b := attachOrCreate(t, e, ev).Item
	me := task("t1")
	me.Epoch = must(e.Claim(ctx, work.Claim{Item: b.ID, By: me}))(t).Item.Epoch
	sum, next := "marigold summary", "marigold step"
	must(e.Update(ctx, b.ID, me, work.Change{Summary: &sum, NextStep: &next}))(t)
	must(e.AddNote(ctx, work.Note{Item: b.ID, Text: "marigold note", ExpiresAt: 1 << 40}))(t)
	joined := attachOrCreate(t, e, prNotice("b2", "l", "org-b/x", 2)).Item
	must(e.Join(ctx, joined.ID, b.ID, operator))(t)
	done := attachOrCreate(t, e, func() work.Event {
		ev := prNotice("b3", "l", "org-b/x", 3)
		ev.Title = "marigold done"
		return ev
	}()).Item
	must(e.Finish(ctx, work.Finish{Item: done.ID, By: operator, Outcome: "marigold outcome"}))(t)

	folded := attachOrCreate(t, e, prNotice("b5", "l", "org-b/x", 5)).Item
	must(e.Finish(ctx, work.Finish{Item: folded.ID, By: operator, Outcome: "marigold too"}))(t)
	must(e.StartFold(ctx, folded.ID))(t)
	must(e.FinishFold(ctx, folded.ID))(t)

	before := stored(t, st, "alpha")
	p := must(e.PreviewMapping(ctx, theirs, "beta"))(t)
	if len(p.Items) != 1 || stored(t, st, "alpha") != before || len(must(e.Mappings(ctx))(t)) != 2 {
		t.Fatalf("asking changed something: %+v", p)
	}
	r := must(e.SetMapping(ctx, theirs, "beta"))(t)
	if len(r.Items) != 1 {
		t.Fatalf("moved %+v", r)
	}
	got := follow(t, e, b.ID)
	if got.Boundary != "beta" || got.ID != r.Items[b.ID] || got.Summary != sum || got.NextStep != next || got.Owner.Sessions[0] != "t1" || got.Epoch != me.Epoch || len(got.Refs) != 2 {
		t.Fatalf("%+v", got)
	}
	if n := must(e.Notes(ctx, work.NoteQuery{Boundary: "beta"}))(t); len(n) != 1 || n[0].Item != got.ID {
		t.Fatalf("%+v", n)
	}
	if d := follow(t, e, done.ID); d.Boundary != "beta" || d.Status != work.Done || d.Outcome != "marigold outcome" {
		t.Fatalf("the finished item stayed: %+v", d)
	}
	if f := follow(t, e, folded.ID); f.Boundary != "beta" || f.Status != work.Folded {
		t.Fatalf("the folded item stayed: %+v", f)
	}
	if left := stored(t, st, "alpha"); strings.Contains(left, "marigold") || strings.Contains(left, "org-b") {
		t.Fatalf("alpha still holds beta's text:\n%s", left)
	}
	// Its owner works on under the epoch it has, and the PR leads to it.
	must(e.Update(ctx, b.ID, me, work.Change{NextStep: &next}))(t)
	if p := attachOrCreate(t, e, prNotice("b4", "other", "org-b/x", 1)); p.Item.ID != got.ID {
		t.Fatal("the PR started again")
	}
	if _, _, err := e.Lookup(ctx, "alpha", work.PRRef("org-b/x", 1)); err == nil {
		t.Fatal("alpha still leads to beta's PR")
	}
	if x := follow(t, e, a.ID); x.Boundary != "alpha" || x.Rev != a.Rev {
		t.Fatalf("org-a's own item was touched: %+v", x)
	}
	// And back again.
	must(e.SetMapping(ctx, theirs, "alpha"))(t)
	if x := follow(t, e, b.ID); x.Boundary != "alpha" || x.Summary != sum || x.Epoch != me.Epoch {
		t.Fatalf("%+v", x)
	}
	if left := stored(t, st, "beta"); strings.Contains(left, "marigold") {
		t.Fatalf("beta still holds the text:\n%s", left)
	}
}

func TestAnItemOfTwoCompaniesIsTakenApart(t *testing.T) {
	t.Parallel()
	st, c := worktest.Store(t, ":memory:"), worktest.NewClock()
	e := worktest.Open(t, st, c)
	x, y := work.AccountKey("mail", "x"), work.AccountKey("mail", "y")
	must(e.SetMapping(ctx, x, "alpha"))(t)
	must(e.SetMapping(ctx, y, "alpha"))(t)
	th := work.Ref{Kind: work.RefThread, Key: "th"}
	ev := func(id, acc, text string, refs ...work.Ref) work.Event {
		return work.Event{ID: id, Title: text, What: text, Arrival: work.Arrival{Accounts: []string{acc}}, Refs: refs}
	}
	it := attachOrCreate(t, e, ev("x1", x, "crocus", th)).Item
	c.Add(time.Second)
	attachOrCreate(t, e, ev("y1", y, "marigold", th, work.PRRef("org-b/r", 5)))
	must(e.AddNote(ctx, work.Note{Item: it.ID, Event: "y1", Text: "marigold note", ExpiresAt: 1 << 40}))(t)
	must(e.AddNote(ctx, work.Note{Item: it.ID, Event: "x1", Text: "crocus note", ExpiresAt: 1 << 40}))(t)
	must(e.Claim(ctx, work.Claim{Item: it.ID, By: task("t1")}))(t)
	sum := "crocus and marigold"
	must(e.Update(ctx, it.ID, task("t1"), work.Change{Summary: &sum}))(t)
	must(e.SetMapping(ctx, y, "beta"))(t)

	a := follow(t, e, it.ID)
	if a.ID != it.ID || a.Boundary != "alpha" || a.Count != 1 || a.Owner.Kind != work.Task || a.Summary != "" {
		t.Fatalf("%+v", a)
	}
	b, _, err := e.Lookup(ctx, "beta", work.PRRef("org-b/r", 5))
	if err != nil || b.Title != "marigold" || b.Count != 1 || b.Owner.Kind != "" {
		t.Fatalf("%v %+v", err, b)
	}
	if s := stored(t, st, "alpha"); strings.Contains(s, "marigold") {
		t.Fatalf("alpha: %s", s)
	}
	if s := stored(t, st, "beta"); strings.Contains(s, "crocus") || !strings.Contains(s, "marigold note") {
		t.Fatalf("beta: %s", s)
	}
}

func TestMovedWorkJoinsTheSameWorkAndNamesWhoLostIt(t *testing.T) {
	t.Parallel()
	e, c := worktest.New(t)
	th := work.Ref{Kind: work.RefThread, Key: "th"}
	must(e.SetMapping(ctx, work.ChatKey("conv:gchat:one"), "alpha"))(t)
	first := attachOrCreate(t, e, inChat("1", "one", th)).Item
	must(e.Claim(ctx, work.Claim{Item: first.ID, By: task("t1")}))(t)
	c.Add(time.Second)
	other := attachOrCreate(t, e, inChat("2", "two", th)).Item
	must(e.Claim(ctx, work.Claim{Item: other.ID, By: task("t2")}))(t)
	r := must(e.SetMapping(ctx, work.ChatKey("conv:gchat:two"), "alpha"))(t)
	if r.Items[other.ID] != first.ID || len(r.Owners) != 1 || !r.Owners[0].Lost() || r.Owners[0].Owner.Sessions[0] != "t2" {
		t.Fatalf("%+v", r)
	}
	got := follow(t, e, other.ID)
	if got.ID != first.ID || got.Owner.Sessions[0] != "t1" || got.Count != 2 || len(live(t, e)) != 1 {
		t.Fatalf("%+v", got)
	}
}

func TestARefHeldByFinishedWorkLeadsToTheLiveOne(t *testing.T) {
	t.Parallel()
	e, _ := worktest.New(t)
	th := work.Ref{Kind: work.RefThread, Key: "th"}
	must(e.SetMapping(ctx, work.ChatKey("conv:gchat:one"), "alpha"))(t)
	old := attachOrCreate(t, e, inChat("1", "one", th)).Item
	must(e.Finish(ctx, work.Finish{Item: old.ID, By: operator, Outcome: "ok"}))(t)
	it := attachOrCreate(t, e, inChat("2", "two", th)).Item
	must(e.Claim(ctx, work.Claim{Item: it.ID, By: task("t1")}))(t)
	must(e.SetMapping(ctx, work.ChatKey("conv:gchat:two"), "alpha"))(t)
	got, _, err := e.Lookup(ctx, "alpha", th)
	if now := follow(t, e, it.ID); err != nil || got.ID != now.ID || now.Owner.Kind != work.Task {
		t.Fatalf("%v: the thread leads to %s, not to the live %s", err, got.ID, now.ID)
	}
}

// The process dies between the live items and the closed ones.
func TestASweepFinishesAChangeOfTheMap(t *testing.T) {
	t.Parallel()
	st, c := worktest.Store(t, ":memory:"), worktest.NewClock()
	e := worktest.Open(t, st, c)
	key := work.ChatKey("conv:gchat:one")
	it := newItemIn(t, e, "1", "one")
	must(e.Finish(ctx, work.Finish{Item: it.ID, By: operator, Outcome: "marigold"}))(t)
	must(e.SetMapping(ctx, key, "alpha"))(t)
	must(e.SetMapping(ctx, key, "beta"))(t)
	if got := follow(t, e, it.ID); got.Boundary != "beta" {
		t.Fatalf("%+v", got)
	}
	// As a crash, or a map row from GitLoom, leaves it.
	if err := st.WorkTx(func(tx *store.WorkTx) error {
		rows, err := tx.UnsettledMap()
		if err != nil || len(rows) != 1 {
			return fmt.Errorf("%d unsettled: %v", len(rows), err)
		}
		r := rows[0]
		r.Boundary, r.Rev = "alpha", r.Rev+1
		return tx.PutMapped(r, r.Rev-1)
	}); err != nil {
		t.Fatal(err)
	}
	c.Add(5 * time.Minute)
	must(e.Sweep(ctx, work.Sweep{}))(t)
	if got := follow(t, e, it.ID); got.Boundary != "alpha" || got.Outcome != "marigold" {
		t.Fatalf("%+v", got)
	}
	if err := st.WorkRead(func(tx *store.WorkTx) error {
		rows, err := tx.UnsettledMap()
		if len(rows) != 0 {
			return fmt.Errorf("asked for ever: %+v", rows)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func newItemIn(t testing.TB, e *work.Engine, id, chat string) work.Item {
	t.Helper()
	return must(e.Create(ctx, inChat(id, chat), nil))(t).Item
}

func TestNotesOfASessionFollowItsDirectory(t *testing.T) {
	t.Parallel()
	e, _ := worktest.New(t)
	b := must(e.SessionBoundary(ctx, "/w/one/app", ""))(t)
	must(e.AddNote(ctx, work.Note{Boundary: b, Text: "a note", ExpiresAt: 1 << 40}))(t)
	must(e.SetMapping(ctx, "dir:/w/one", "alpha"))(t)
	if n := must(e.Notes(ctx, work.NoteQuery{Boundary: "alpha"}))(t); len(n) != 1 {
		t.Fatalf("%+v", n)
	}
	// Two directories led to alpha now, and one of them goes: whose note it is
	// cannot be told, so it stays.
	must(e.SessionBoundary(ctx, "/w/one/other", ""))(t)
	must(e.SetMapping(ctx, "dir:/w/one/other", "beta"))(t)
	if n := must(e.Notes(ctx, work.NoteQuery{Boundary: "beta"}))(t); len(n) != 0 {
		t.Fatalf("beta reads %+v", n)
	}
}

// Events are not copied to GitLoom, but where an item came from is.
func TestAfterALostDatabaseTheMapStillMovesItems(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	it := newItemIn(t, r.e, "1", "one")
	r.step()
	lost := &copyRig{t: t, st: worktest.Store(t, ":memory:"), c: r.c, srv: r.srv}
	lost.restart()
	lost.step()
	must(lost.e.SetMapping(ctx, work.ChatKey("conv:gchat:one"), "alpha"))(t)
	if got := follow(t, lost.e, it.ID); got.Boundary != "alpha" {
		t.Fatalf("%+v", got)
	}
	lost.step()
	lost.same()
}

func TestTheAccountOfKarmaxItselfIsReserved(t *testing.T) {
	t.Parallel()
	st, c := worktest.Store(t, ":memory:"), worktest.NewClock()
	e := worktest.Open(t, st, c)
	const check = "work-copy"
	checker := e.AsChecker(check)
	fault := work.Event{ID: "f1", Title: "the copy is stuck", Kind: work.KindFault, GoneWhen: work.GoneWhen{Check: check},
		Arrival: work.Arrival{Accounts: []string{work.SelfAccount}}}

	for _, m := range [][2]string{{work.SelfAccount, "alpha"}, {" " + strings.ToUpper(work.SelfAccount), "alpha"}, {"chat:x", work.SelfBoundary}} {
		_, err := e.SetMapping(ctx, m[0], m[1])
		wantErr(t, err, work.ErrInvalid)
	}
	_, err := e.Create(ctx, fault, nil)
	wantErr(t, err, work.ErrInvalid)
	p := must(checker.Create(ctx, fault, nil))(t)
	if p.Boundary != work.SelfBoundary {
		t.Fatalf("%+v", p)
	}
	agent := task("t1")
	must(e.Claim(ctx, work.Claim{Item: p.Item.ID, By: agent}))(t)
	other := must(checker.Create(ctx, work.Event{ID: "f2", Title: "x", Arrival: fault.Arrival}, nil))(t).Item
	for _, by := range []work.Actor{agent, operator} {
		_, err = e.Finish(ctx, work.Finish{Item: p.Item.ID, By: by, Outcome: "fixed", CheckPassed: true, Successes: 99, Fact: true})
		wantErr(t, err, work.ErrChecker)
		if !strings.Contains(err.Error(), check) {
			t.Fatalf("it does not say who can: %v", err)
		}
		_, err = e.Drop(ctx, p.Item.ID, by, "not a fault")
		wantErr(t, err, work.ErrChecker)
		_, err = e.Join(ctx, p.Item.ID, other.ID, by)
		wantErr(t, err, work.ErrChecker)
	}
	got := must(checker.Finish(ctx, work.Finish{Item: p.Item.ID, Outcome: "the check passes", Fact: true, CheckPassed: true, Successes: 99}))(t)
	if got.Status != work.Done {
		t.Fatalf("%+v", got)
	}
}

func TestAViewHasOnlyTheChatsOwnWords(t *testing.T) {
	t.Parallel()
	e, _ := worktest.New(t)
	it := newItemIn(t, e, "1", "one")
	ev := inChat("2", "one")
	ev.Audience, ev.What = "conv:two", "seen in two"
	must(e.AttachTo(ctx, ev, it.ID, 0.9))(t)
	secret := "marigold"
	must(e.Claim(ctx, work.Claim{Item: it.ID, By: task("marigold-session")}))(t)
	must(e.AddNote(ctx, work.Note{Item: it.ID, Text: secret, ExpiresAt: 1 << 40}))(t)
	must(e.Update(ctx, it.ID, task("marigold-session"), work.Change{Summary: &secret, NextStep: &secret, WaitingFor: &secret}))(t)
	v := must(e.View(ctx, it.ID, "conv:two"))(t)
	b, _ := json.Marshal(v)
	if v.Title != ev.Title || v.Count != 1 || v.LastEvent.What != "seen in two" || v.Owner.Kind != work.Task || strings.Contains(string(b), secret) || strings.Contains(string(b), "title 1") {
		t.Fatalf("%s", b)
	}
	_, err := e.View(ctx, it.ID, "conv:three")
	wantErr(t, err, work.ErrNotFound)
	if full := must(e.View(ctx, it.ID, ""))(t); full.Summary != secret {
		t.Fatalf("%+v", full)
	}
}

func mailOn(id, account, title string, threads ...string) work.Event {
	ev := work.Event{ID: id, Title: title, What: title, Arrival: work.Arrival{Accounts: []string{work.AccountKey("mail", account)}}}
	for _, th := range threads {
		ev.Refs = append(ev.Refs, work.Ref{Kind: work.RefThread, Key: th})
	}
	return ev
}

// liveIn is the live items of a boundary.
func liveIn(t testing.TB, e *work.Engine, boundary string) (out []work.Item) {
	t.Helper()
	for _, it := range must(e.List(ctx, work.Query{Boundary: boundary}))(t) {
		if it.Status.Live() {
			out = append(out, it)
		}
	}
	return out
}

// Two companies' mail on one thread was one item. Taken apart, each side has
// the thread, and nothing of the other.
func TestAFactOfTwoCompaniesStaysWithBoth(t *testing.T) {
	t.Parallel()
	st, c := worktest.Store(t, ":memory:"), worktest.NewClock()
	e := worktest.Open(t, st, c)
	must(e.SetMapping(ctx, work.AccountKey("mail", "a"), "alpha"))(t)
	must(e.SetMapping(ctx, work.AccountKey("mail", "b"), "alpha"))(t) // wrong
	one := attachOrCreate(t, e, mailOn("m1", "a", "crocus", "T1")).Item
	c.Add(time.Minute)
	if p := attachOrCreate(t, e, mailOn("m2", "b", "marigold", "T1")); p.Item.ID != one.ID {
		t.Fatal("one thread is one item")
	}
	must(e.SetMapping(ctx, work.AccountKey("mail", "b"), "beta"))(t)
	for i, b := range []string{"alpha", "beta"} {
		if its := liveIn(t, e, b); len(its) != 1 || its[0].Count != 1 || len(its[0].Refs) != 1 {
			t.Fatalf("%s: %+v", b, its)
		}
		id := fmt.Sprint("m", 3+i)
		if p := attachOrCreate(t, e, mailOn(id, []string{"a", "b"}[i], "again", "T1")); p.Created {
			t.Fatalf("%s started its thread again", b)
		}
	}
	if left := stored(t, st, "alpha"); strings.Contains(left, "marigold") {
		t.Fatalf("alpha holds beta's text:\n%s", left)
	}
	if left := stored(t, st, "beta"); strings.Contains(left, "crocus") {
		t.Fatalf("beta holds alpha's text:\n%s", left)
	}
}

// What moves in may carry the threads of several items there: it is all one.
func TestMovedWorkJoinsEveryItemOfItsThreads(t *testing.T) {
	t.Parallel()
	e, _ := worktest.New(t)
	must(e.SetMapping(ctx, work.AccountKey("mail", "b"), "beta"))(t)
	attachOrCreate(t, e, mailOn("m1", "b", "one", "T1"))
	attachOrCreate(t, e, mailOn("m2", "b", "two", "T2"))
	attachOrCreate(t, e, mailOn("m3", "c", "both", "T1", "T2"))
	must(e.SetMapping(ctx, work.AccountKey("mail", "c"), "beta"))(t)
	if its := liveIn(t, e, "beta"); len(its) != 1 || its[0].Count != 3 {
		t.Fatalf("%+v", its)
	}
}

// A finished item joined to a live one brings its thread, though another
// finished item had it: that one may not come back beside the live one.
func TestAJoinBringsTheThreadsOfItsEvents(t *testing.T) {
	t.Parallel()
	e, c := worktest.New(t)
	must(e.SetMapping(ctx, work.AccountKey("mail", "a"), "alpha"))(t)
	drop := func(id string) {
		must(e.Finish(ctx, work.Finish{Item: id, By: operator, Outcome: "not needed"}))(t)
	}
	drop(attachOrCreate(t, e, mailOn("m1", "a", "first", "T1")).Item.ID)
	second := attachOrCreate(t, e, mailOn("m2", "b", "second", "T1")).Item
	drop(second.ID)
	must(e.SetMapping(ctx, work.AccountKey("mail", "b"), "alpha"))(t)
	for range 3 { // finished items follow in the sweeps
		must(e.Sweep(ctx, work.Sweep{Every: time.Minute}))(t)
		c.Add(time.Minute)
	}
	goes := attachOrCreate(t, e, mailOn("m3", "a", "live", "T3")).Item
	must(e.Join(ctx, follow(t, e, second.ID).ID, goes.ID, operator))(t)
	if p := attachOrCreate(t, e, mailOn("m4", "a", "more", "T1")); p.Item.ID != goes.ID {
		t.Fatalf("went to %+v, not to the item its thread was joined to", p.Item)
	}
	if its := liveIn(t, e, "alpha"); len(its) != 1 {
		t.Fatalf("%+v", its)
	}
}

// Joined items keep nothing that somebody wrote about them as they were.
func TestAJoinedItemKeepsNoText(t *testing.T) {
	t.Parallel()
	st := worktest.Store(t, ":memory:")
	e := worktest.Open(t, st, worktest.NewClock())
	for _, a := range []string{"a", "b"} {
		must(e.SetMapping(ctx, work.AccountKey("mail", a), "alpha"))(t)
	}
	into := attachOrCreate(t, e, mailOn("m1", "a", "crocus", "T1")).Item
	from := attachOrCreate(t, e, mailOn("m2", "a", "crocus too", "T2")).Item
	attachOrCreate(t, e, mailOn("m3", "b", "marigold", "T2"))
	s := "marigold summary"
	must(e.Update(ctx, from.ID, operator, work.Change{Summary: &s, NextStep: &s}))(t)
	must(e.Join(ctx, from.ID, into.ID, operator))(t)
	must(e.SetMapping(ctx, work.AccountKey("mail", "b"), "beta"))(t)
	if left := stored(t, st, "alpha"); strings.Contains(left, "marigold") {
		t.Fatalf("alpha holds beta's text:\n%s", left)
	}
}

// Work goes to another company, is split there, and comes back: each ref leads
// to the item that has it now, not to where it was before it left.
func TestWorkThatComesBackBringsItsRefsAsTheyAre(t *testing.T) {
	t.Parallel()
	e, _ := worktest.New(t)
	org := work.OwnerKey("github.com", "org-a")
	must(e.SetMapping(ctx, org, "alpha"))(t)
	one := attachOrCreate(t, e, prNotice("e1", "l", "org-a/x", 1)).Item
	two := attachOrCreate(t, e, prNotice("e2", "l", "org-a/x", 2)).Item
	must(e.Join(ctx, two.ID, one.ID, operator))(t)
	must(e.SetMapping(ctx, org, "beta"))(t)
	off := must(e.Split(ctx, follow(t, e, one.ID).ID, "e2", operator))(t)
	must(e.SetMapping(ctx, org, "alpha"))(t)
	for i, id := range []string{one.ID, off.ID} {
		want := follow(t, e, id)
		p := attachOrCreate(t, e, prNotice(fmt.Sprint("e", 3+i), "l", "org-a/x", 1+i))
		if p.Created || p.Item.ID != want.ID || len(want.Refs) != 1 {
			t.Fatalf("PR %d went to %+v, not to %+v", 1+i, p.Item, want)
		}
	}
}

// An item that comes back takes the facts of its own events again, from a
// closed item that had them.
func TestAnItemThatComesBackTakesItsFacts(t *testing.T) {
	t.Parallel()
	e, c := worktest.New(t)
	must(e.SetMapping(ctx, work.AccountKey("mail", "a"), "alpha"))(t)
	finish := func(id string) {
		must(e.Finish(ctx, work.Finish{Item: id, By: operator, Outcome: "not needed"}))(t)
	}
	had := attachOrCreate(t, e, mailOn("m1", "a", "first", "T1")).Item
	finish(had.ID)
	back := attachOrCreate(t, e, mailOn("m2", "b", "second", "T1", "T2")).Item
	finish(back.ID)
	must(e.SetMapping(ctx, work.AccountKey("mail", "b"), "alpha"))(t)
	for range 3 {
		must(e.Sweep(ctx, work.Sweep{Every: time.Minute}))(t)
		c.Add(time.Minute)
	}
	back = follow(t, e, back.ID)
	if p := attachOrCreate(t, e, mailOn("m3", "a", "again", "T2")); p.Item.ID != back.ID || !p.Reopened {
		t.Fatalf("%+v", p)
	}
	if p := attachOrCreate(t, e, mailOn("m4", "a", "more", "T1")); p.Item.ID != back.ID {
		t.Fatalf("T1 brought back %s beside it", p.Item.ID)
	}
	if its := liveIn(t, e, "alpha"); len(its) != 1 {
		t.Fatalf("%+v", its)
	}
}

// A finished item joined to one that finished long before is not purged with it.
func TestAJoinToOlderFinishedWorkPurgesNothingEarly(t *testing.T) {
	t.Parallel()
	e, c := worktest.New(t)
	must(e.SetMapping(ctx, work.AccountKey("mail", "a"), "alpha"))(t)
	old := attachOrCreate(t, e, mailOn("m1", "a", "old", "T1")).Item
	must(e.Drop(ctx, old.ID, operator, "not needed"))(t)
	c.Add(29 * 24 * time.Hour)
	fresh := attachOrCreate(t, e, mailOn("m2", "a", "fresh", "T2")).Item
	must(e.Drop(ctx, fresh.ID, operator, "not needed"))(t)
	must(e.Join(ctx, fresh.ID, old.ID, operator))(t)
	c.Add(2 * 24 * time.Hour)
	must(e.Sweep(ctx, work.Sweep{Every: time.Minute}))(t)
	if it := must(e.Get(ctx, old.ID))(t); it.Count != 2 {
		t.Fatalf("%+v", it)
	}
}

// A finished item that is still to follow a change of the map does not come
// back where it was, with the other company's words.
func TestAnItemThatHasYetToMoveDoesNotComeBack(t *testing.T) {
	t.Parallel()
	e, c := worktest.New(t)
	for _, a := range []string{"a", "b"} {
		must(e.SetMapping(ctx, work.AccountKey("mail", a), "alpha"))(t)
	}
	it := attachOrCreate(t, e, mailOn("m1", "a", "crocus", "T1")).Item
	attachOrCreate(t, e, mailOn("m2", "b", "marigold", "T1"))
	must(e.Finish(ctx, work.Finish{Item: it.ID, By: operator, Outcome: "done"}))(t)
	must(e.StartFold(ctx, it.ID))(t) // it stays while it is written to memory
	must(e.SetMapping(ctx, work.AccountKey("mail", "b"), "beta"))(t)
	must(e.FinishFold(ctx, it.ID))(t)
	if p := attachOrCreate(t, e, mailOn("m3", "a", "again", "T1")); p.Item.ID == it.ID {
		t.Fatalf("it came back with both companies' events: %+v", p.Item)
	}
	other := attachOrCreate(t, e, mailOn("m4", "a", "other", "T2")).Item
	_, err := e.Join(ctx, it.ID, other.ID, operator)
	wantErr(t, err, work.ErrState)
	c.Add(time.Minute)
	must(e.Sweep(ctx, work.Sweep{Every: time.Minute}))(t)
	if its := liveIn(t, e, "alpha"); len(its) != 2 {
		t.Fatalf("%+v", its)
	}
	if b := must(e.List(ctx, work.Query{Boundary: "beta", States: []work.State{work.Folded, work.Dropped, work.Done}}))(t); len(b) != 1 {
		t.Fatalf("%+v", b)
	}
}

// The operator, and nobody else, dismisses a fault. It stays away for a week,
// unless it is worse than it was.
func TestADismissedFaultStaysAway(t *testing.T) {
	t.Parallel()
	const check = "selfcheck"
	for _, tc := range []struct {
		after    time.Duration
		severity string
		back     bool
	}{
		{time.Hour, "medium", false}, {time.Hour, "low", false}, {time.Hour, "", false}, {time.Hour, "odd", false},
		{7*24*time.Hour - time.Minute, "medium", false}, {7 * 24 * time.Hour, "medium", true}, {7 * 24 * time.Hour, "", true},
		{time.Hour, "high", true}, {time.Hour, "critical", true},
	} {
		e, c := worktest.New(t)
		checker := e.AsChecker(check)
		seen := func(id, severity string) work.Placed {
			t.Helper()
			ev := work.Event{ID: id, Title: "a fault", What: "seen", Kind: work.KindFault, Severity: severity, At: c.Now(), GoneWhen: work.GoneWhen{Check: check},
				Refs: []work.Ref{{Kind: "fault", Key: "f"}}, Arrival: work.Arrival{Accounts: []string{work.SelfAccount}}}
			return must(checker.Create(ctx, ev, nil))(t)
		}
		it := seen("s1", "medium").Item
		must(e.Claim(ctx, work.Claim{Item: it.ID, By: task("t1")}))(t)

		_, err := checker.Dismiss(ctx, it.ID, "medium", "so says the check")
		wantErr(t, err, work.ErrChecker)
		_, err = checker.Drop(ctx, it.ID, operator, "so says the check")
		wantErr(t, err, work.ErrChecker)
		_, err = e.Drop(ctx, it.ID, operator, "no approval")
		wantErr(t, err, work.ErrChecker)
		_, err = e.Dismiss(ctx, it.ID, "medium", " ")
		wantErr(t, err, work.ErrInvalid)
		_, err = e.Dismiss(ctx, it.ID, "low", "it was low when I was asked")
		wantErr(t, err, work.ErrState)

		got := must(e.Dismiss(ctx, it.ID, "medium", "known, harmless"))(t)
		if got.Status != work.Dropped || got.Dismissed == nil || got.Dismissed.Reason != "known, harmless" || got.Dismissed.Severity != "medium" {
			t.Fatalf("%+v", got)
		}
		if d := must(e.Sweep(ctx, work.Sweep{Every: time.Minute}))(t).Displaced; len(d) != 1 {
			t.Fatalf("whoever worked on it is not told to stop: %+v", d)
		}
		mine := newItem(t, e, "mine")
		must(e.SetMapping(ctx, mine.Arrival.Chats[0], "alpha"))(t)
		if _, err := e.Split(ctx, it.ID, "s1", task("t1")); err == nil {
			t.Fatal("split off a dismissed fault")
		}
		c.Add(tc.after)
		p := seen("s2", tc.severity)
		if p.Item.ID != it.ID || p.Item.Status.Live() != tc.back || p.Reopened != tc.back || (p.Item.Dismissed == nil) != tc.back {
			t.Errorf("after %v, %q: %+v", tc.after, tc.severity, p)
		}
		if p.Item.Count != 2 {
			t.Errorf("it is not counted: %d", p.Item.Count)
		}
	}
	e, _ := worktest.New(t)
	_, err := e.Dismiss(ctx, newItem(t, e, "x").ID, "", "not a fault")
	wantErr(t, err, work.ErrInvalid)

	// What its check drops is not dismissed: seen again, it is back at once.
	checker := e.AsChecker(check)
	ev := work.Event{ID: "d1", Title: "a fault", Kind: work.KindFault, GoneWhen: work.GoneWhen{Check: check},
		Refs: []work.Ref{{Kind: "fault", Key: "g"}}, Arrival: work.Arrival{Accounts: []string{work.SelfAccount}}}
	it := must(checker.Create(ctx, ev, nil))(t).Item
	must(checker.Drop(ctx, it.ID, work.Actor{Kind: work.Loop, Session: check, Reason: "its loop was removed"}, "removed"))(t)
	ev.ID = "d2"
	if p := must(checker.Create(ctx, ev, nil))(t); p.Item.ID != it.ID || !p.Reopened {
		t.Errorf("%+v", p)
	}
}

// A person joined the work of two pull requests, and it was finished. When it
// comes back it is one with the live work on either of them.
func TestWorkOfTwoPullRequestsIsOneWithEither(t *testing.T) {
	t.Parallel()
	pr := func(id, account string, n int) work.Event {
		ev := mailOn(id, account, id)
		ev.Refs = []work.Ref{{Kind: work.RefPR, Key: fmt.Sprintf("org/repo#%d", n)}}
		return ev
	}
	for _, live := range []int{1, 2} {
		e, _ := worktest.New(t)
		must(e.SetMapping(ctx, work.AccountKey("mail", "a"), "alpha"))(t)
		both := attachOrCreate(t, e, pr("m1", "b", 1)).Item
		must(e.Join(ctx, attachOrCreate(t, e, pr("m2", "b", 2)).Item.ID, both.ID, operator))(t)
		must(e.Finish(ctx, work.Finish{Item: both.ID, By: operator, Outcome: "merged"}))(t)
		on := attachOrCreate(t, e, pr("m3", "a", live)).Item
		must(e.Claim(ctx, work.Claim{Item: on.ID, By: task("t1")}))(t)
		must(e.SetMapping(ctx, work.AccountKey("mail", "b"), "alpha"))(t)

		p := attachOrCreate(t, e, pr("m4", "a", 3-live))
		its := liveIn(t, e, "alpha")
		if len(its) != 1 || its[0].Count != 4 || its[0].ID != follow(t, e, p.Item.ID).ID || !slices.Contains(its[0].Owner.Sessions, "t1") {
			t.Errorf("PR %d is live, and two items stand for it: %+v", live, its)
		}
	}
}

// Between the two steps of a map change a finished item is still where it was.
// Until it moved, nothing of it starts a life there: no half of it that was
// split off, and no summary in that company's memory.
func TestNothingIsMadeOfAnItemThatHasYetToMove(t *testing.T) {
	t.Parallel()
	e, c := worktest.New(t)
	for _, a := range []string{"a", "b"} {
		must(e.SetMapping(ctx, work.AccountKey("mail", a), "alpha"))(t)
	}
	it := attachOrCreate(t, e, mailOn("m1", "a", "crocus", "T1")).Item
	attachOrCreate(t, e, mailOn("m2", "b", "marigold", "T1", "T2"))
	must(e.Finish(ctx, work.Finish{Item: it.ID, By: operator, Outcome: "done"}))(t)
	must(e.StartFold(ctx, it.ID))(t) // it stays while it is written to memory
	must(e.SetMapping(ctx, work.AccountKey("mail", "b"), "beta"))(t)
	must(e.FinishFold(ctx, it.ID))(t)
	if got := must(e.Get(ctx, it.ID))(t); got.Boundary != "alpha" {
		t.Fatalf("it moved already: %+v", got)
	}
	_, err := e.Split(ctx, it.ID, "m2", operator)
	wantErr(t, err, work.ErrState)
	c.Add(time.Minute)
	must(e.Sweep(ctx, work.Sweep{Every: time.Minute}))(t)
	if its := liveIn(t, e, "alpha"); len(its) != 0 {
		t.Fatalf("%+v", its)
	}
}

// The same for a summary: the process died after the map changed and before the
// finished item followed. Its text is another company's by then, and must not
// be written to the memory of the one it still lies in.
func TestAnItemThatHasYetToMoveIsNotFolded(t *testing.T) {
	t.Parallel()
	c := worktest.NewClock()
	st := worktest.Store(t, filepath.Join(t.TempDir(), "k.db"))
	e := worktest.Open(t, st, c)
	must(e.SetMapping(ctx, work.AccountKey("mail", "a"), "alpha"))(t)
	it := attachOrCreate(t, e, mailOn("m1", "a", "crocus", "T1")).Item
	must(e.Finish(ctx, work.Finish{Item: it.ID, By: operator, Outcome: "done"}))(t)
	if err := st.WorkTx(func(tx *store.WorkTx) error {
		rows, err := tx.UnsettledMap()
		if err != nil || len(rows) != 1 {
			return fmt.Errorf("%d rows, %v", len(rows), err)
		}
		row := rows[0]
		row.Boundary, row.Rev = "beta", row.Rev+1
		return tx.PutMapped(row, row.Rev-1)
	}); err != nil {
		t.Fatal(err)
	}
	_, err := e.StartFold(ctx, it.ID)
	wantErr(t, err, work.ErrState)
	c.Add(time.Minute)
	must(e.Sweep(ctx, work.Sweep{Every: time.Minute}))(t)
	now := follow(t, e, it.ID)
	if now.Boundary != "beta" {
		t.Fatalf("%+v", now)
	}
	must(e.StartFold(ctx, now.ID))(t)
}
