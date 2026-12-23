package work_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/work/worktest"
)

var (
	ctx      = context.Background()
	operator = work.Actor{Kind: work.Operator, Session: "desk"}
)

func must[T any](v T, err error) func(testing.TB) T {
	return func(t testing.TB) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func wantErr(t testing.TB, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("got error %v, want %v", err, want)
	}
}

func task(id string) work.Actor { return work.Actor{Kind: work.Task, Session: id} }
func turn(id string) work.Actor { return work.Actor{Kind: work.Orchestrator, Session: id} }

func inChat(id, chat string, refs ...work.Ref) work.Event {
	return work.Event{ID: id, Title: "title " + id, What: "message",
		Arrival: work.Arrival{Chats: []string{work.ChatKey("conv:gchat:" + chat)}, Accounts: []string{work.AccountKey("gchat", "bot")}}, Refs: refs}
}

func prNotice(id, login, repo string, n int) work.Event {
	owner, _, _ := strings.Cut(repo, "/")
	return work.Event{ID: id, Title: "a pull request", What: "review requested",
		Arrival: work.Arrival{Accounts: []string{work.AccountKey("github", login)}, Owners: []string{work.OwnerKey("github.com", owner)}, ObjectIsEvent: true},
		Refs:    []work.Ref{work.PRRef(repo, n)}}
}

// attachOrCreate is what a router does when it has no judgement to add.
func attachOrCreate(t testing.TB, e *work.Engine, ev work.Event) work.Placed {
	t.Helper()
	p := must(e.Attach(ctx, ev))(t)
	if p.How == work.Unmatched {
		p = must(e.Create(ctx, ev, nil))(t)
	}
	return p
}

func newItem(t testing.TB, e *work.Engine, id string) work.Item {
	t.Helper()
	return must(e.Create(ctx, inChat(id, "c-"+id), nil))(t).Item
}

func TestFiftyClaimsOneWinner(t *testing.T) {
	t.Parallel()
	st := worktest.Store(t, filepath.Join(t.TempDir(), "k.db"))
	e := worktest.Open(t, st, worktest.NewClock())
	it := newItem(t, e, "e1")
	var wg sync.WaitGroup
	got := make([]work.Claimed, 50)
	start := make(chan struct{})
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			c, err := e.Claim(ctx, work.Claim{Item: it.ID, By: task(fmt.Sprint("t", i))})
			if err != nil {
				t.Error(err)
			}
			got[i] = c
		}()
	}
	close(start)
	wg.Wait()
	won := ""
	for i, c := range got {
		if c.Won {
			if won != "" {
				t.Fatalf("t%d and %s both won", i, won)
			}
			won = fmt.Sprint("t", i)
		}
	}
	now := must(e.Get(ctx, it.ID))(t)
	if won == "" || now.Owner.Sessions[0] != won || now.Epoch != it.Epoch+1 || now.Status != work.Active {
		t.Fatalf("winner %q, item %+v", won, now)
	}
	for _, c := range got {
		if !c.Won && (len(c.Item.Owner.Sessions) != 1 || c.Item.Owner.Sessions[0] != won) {
			t.Fatalf("a loser was not told who won: %+v", c)
		}
	}
}

func TestAnEventThatMentionsAnotherCompanysObjectLeavesNoTrace(t *testing.T) {
	t.Parallel()
	e, _ := worktest.New(t)
	must(e.SetMapping(ctx, work.ChatKey("conv:gchat:room-a"), "alpha"))(t)
	must(e.SetMapping(ctx, work.OwnerKey("github.com", "beta-org"), "beta"))(t)
	b := attachOrCreate(t, e, prNotice("b1", "bot", "beta-org/app", 7)).Item
	if b.Boundary != "beta" {
		t.Fatalf("B's item is in %q", b.Boundary)
	}
	pr := work.PRRef("beta-org/app", 7)
	for i, owners := range [][]string{{work.OwnerKey("github.com", "beta-org")}, {work.OwnerKey("github.com", "nobody-knows")}, nil} {
		ev := inChat(fmt.Sprint("a", i), "room-a")
		ev.Mentions = []work.Mention{{Ref: pr, Owners: owners}}
		p := must(e.Attach(ctx, ev))(t)
		if p.How != work.Unmatched || p.Boundary != "alpha" || len(p.Suggested) != 0 {
			t.Fatalf("mention %d placed the event: %+v", i, p)
		}
		_, err := e.AttachTo(ctx, ev, b.ID, 0.99)
		wantErr(t, err, work.ErrBoundary)
		p = must(e.Create(ctx, ev, []work.Related{{Item: b.ID, P: 0.9}}))(t)
		if p.Item.Boundary != "alpha" || len(p.Item.Related) != 0 || len(p.Item.Refs) != 0 {
			t.Fatalf("mention %d left a link: %+v", i, p.Item)
		}
		_, err = e.Join(ctx, p.Item.ID, b.ID, operator)
		wantErr(t, err, work.ErrBoundary)
	}
	after := must(e.Get(ctx, b.ID))(t)
	if after.Rev != b.Rev || after.Count != 1 {
		t.Fatalf("B's item changed: %+v", after)
	}
	if evs := must(e.Events(ctx, b.ID, "", 0))(t); len(evs) != 1 {
		t.Fatalf("B's item has A's events: %+v", evs)
	}
	// The same object as the event's own, in A's chat, is A's ref and not B's.
	own := attachOrCreate(t, e, inChat("a9", "room-a", pr))
	if own.Item.ID == b.ID || own.Item.Boundary != "alpha" || len(own.Item.Related) != 0 {
		t.Fatalf("a ref crossed the boundary: %+v", own.Item)
	}
}

func TestAMentionInOnesOwnCompanyJoins(t *testing.T) {
	t.Parallel()
	e, _ := worktest.New(t)
	must(e.SetMapping(ctx, work.ChatKey("conv:gchat:room-a"), "alpha"))(t)
	must(e.SetMapping(ctx, work.OwnerKey("github.com", "alpha-org"), "alpha"))(t)
	pr := attachOrCreate(t, e, prNotice("p1", "bot", "alpha-org/app", 7)).Item
	ev := inChat("m1", "room-a")
	ev.Mentions = []work.Mention{{Ref: work.PRRef("alpha-org/app", 7), Owners: []string{work.OwnerKey("github.com", "alpha-org")}}}
	if p := must(e.Attach(ctx, ev))(t); p.Item.ID != pr.ID || p.How != work.Fact {
		t.Fatalf("the mention did not join: %+v", p)
	}
}

func TestOnePRThroughThreeLoginsIsOneItem(t *testing.T) {
	t.Parallel()
	for _, mapping := range []string{"empty", "one login", "the owner"} {
		t.Run(mapping, func(t *testing.T) {
			e, _ := worktest.New(t)
			switch mapping {
			case "one login":
				must(e.SetMapping(ctx, work.AccountKey("github", "login-2"), "alpha"))(t)
			case "the owner":
				must(e.SetMapping(ctx, work.OwnerKey("github.com", "some-org"), "alpha"))(t)
			}
			ids := map[string]bool{}
			for i := 1; i <= 3; i++ {
				p := attachOrCreate(t, e, prNotice(fmt.Sprint("n", i), fmt.Sprint("login-", i), "Some-Org/App", 42))
				ids[p.Item.ID] = true
				if p.Item.Count != i {
					t.Fatalf("notice %d: count %d", i, p.Item.Count)
				}
			}
			if len(ids) != 1 {
				t.Fatalf("one PR became %d items", len(ids))
			}
			if all := must(e.List(ctx, work.Query{}))(t); len(all) != 1 {
				t.Fatalf("%d items", len(all))
			}
		})
	}
}

func TestThreeLoginsAtOnce(t *testing.T) {
	t.Parallel()
	e := worktest.Open(t, worktest.Store(t, filepath.Join(t.TempDir(), "k.db")), worktest.NewClock())
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := e.Create(ctx, prNotice(fmt.Sprint("n", i), fmt.Sprint("login-", i%3), "some-org/app", 42), nil); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	all := must(e.List(ctx, work.Query{}))(t)
	if len(all) != 1 || all[0].Count != 12 {
		t.Fatalf("got %+v", all)
	}
}

func TestIslandsNeverMeet(t *testing.T) {
	t.Parallel()
	e, _ := worktest.New(t)
	thread := work.Ref{Kind: work.RefThread, Key: "gchat/t1"}
	one := inChat("i1", "x", thread)
	two := inChat("i2", "y", thread)
	one.Arrival.Accounts, two.Arrival.Accounts = nil, nil
	a, b := attachOrCreate(t, e, one).Item, attachOrCreate(t, e, two).Item
	if a.ID == b.ID || a.Boundary == b.Boundary || !work.IsIsland(a.Boundary) {
		t.Fatalf("two unknown chats met: %s %s", a.Boundary, b.Boundary)
	}
	_, err := e.AttachTo(ctx, inChat("i3", "y"), a.ID, 0.99)
	wantErr(t, err, work.ErrBoundary)
	_, err = e.Join(ctx, a.ID, b.ID, operator)
	wantErr(t, err, work.ErrBoundary)
	if un := must(e.Unmapped(ctx))(t); len(un) != 2 {
		t.Fatalf("unmapped refs: %+v", un)
	}
}

func TestAJudgementInAnIslandStaysInOneChat(t *testing.T) {
	t.Parallel()
	e, _ := worktest.New(t)
	// Both chats are unmapped and share an account, so they share nothing:
	// a chat is its own island.
	first := attachOrCreate(t, e, inChat("j1", "x")).Item
	if p := must(e.AttachTo(ctx, inChat("j2", "x"), first.ID, 0.95))(t); p.Item.ID != first.ID || p.How != work.Judged {
		t.Fatalf("%+v", p)
	}
	// An account's island can hold several chats' mail; a judgement may not
	// join across them.
	mail := work.Event{ID: "j3", Arrival: work.Arrival{Accounts: []string{work.AccountKey("mail", "me")}}}
	m := attachOrCreate(t, e, mail).Item
	mail.ID = "j4"
	_, err := e.AttachTo(ctx, mail, m.ID, 0.95)
	wantErr(t, err, work.ErrBoundary)
}

func TestMappingAnIslandRecreatesItsItems(t *testing.T) {
	t.Parallel()
	e, c := worktest.New(t)
	known := work.PRRef("some-org/app", 1)
	old := attachOrCreate(t, e, prNotice("n1", "login-1", "some-org/app", 42)).Item
	dup := attachOrCreate(t, e, prNotice("n2", "login-1", "some-org/app", 1)).Item
	must(e.AddNote(ctx, work.Note{Item: old.ID, Text: "half done", ExpiresAt: c.Now().Add(time.Hour).Unix()}))(t)
	must(e.Claim(ctx, work.Claim{Item: old.ID, By: task("t1")}))(t)
	must(e.SetMapping(ctx, work.ChatKey("conv:gchat:room-a"), "alpha"))(t)
	there := attachOrCreate(t, e, inChat("n3", "room-a", known)).Item

	r := must(e.SetMapping(ctx, work.OwnerKey("github.com", "some-org"), "alpha"))(t)
	if len(r.Items) != 2 || r.Items[dup.ID] != there.ID {
		t.Fatalf("remapped %+v; %s should have met %s", r, dup.ID, there.ID)
	}
	it := must(e.Get(ctx, r.Items[old.ID]))(t)
	if it.Boundary != "alpha" || it.Owner.Sessions[0] != "t1" || it.Status != work.Active || len(it.Refs) != 1 {
		t.Fatalf("recreated as %+v", it)
	}
	if notes := must(e.Notes(ctx, work.NoteQuery{Item: old.ID}))(t); len(notes) != 1 || notes[0].Boundary != "alpha" {
		t.Fatalf("notes %+v", notes)
	}
	was := must(e.Get(ctx, old.ID))(t)
	if was.Status != work.Dropped || was.JoinedInto != it.ID {
		t.Fatalf("the island's item is %+v", was)
	}
	next := attachOrCreate(t, e, prNotice("n4", "login-2", "some-org/app", 42))
	if next.Item.ID != it.ID {
		t.Fatalf("the PR started again as %+v", next.Item)
	}
}

func TestSplitTakesBackEverythingThatCameThroughTheWrongEvent(t *testing.T) {
	t.Parallel()
	e, c := worktest.New(t)
	thread := func(k string) work.Ref { return work.Ref{Kind: work.RefThread, Key: k} }
	step := func(ev work.Event) work.Event { c.Add(time.Minute); ev.At = c.Now(); return ev }
	it := attachOrCreate(t, e, step(inChat("right", "x", thread("t-right")))).Item
	// The wrong event is judged in, then its thread is confirmed, so more
	// arrives through it, bringing a PR, which brings one more.
	wrong := step(inChat("wrong", "x", thread("t-wrong")))
	must(e.AttachTo(ctx, wrong, it.ID, 0.93))(t)
	must(e.Confirm(ctx, it.ID, thread("t-wrong"), operator))(t)
	must(e.Attach(ctx, step(inChat("wrong-2", "x", thread("t-wrong"), thread("t-deeper")))))(t)
	must(e.Attach(ctx, step(inChat("wrong-3", "x", thread("t-deeper")))))(t)
	must(e.Attach(ctx, step(inChat("right-2", "x", thread("t-right")))))(t)
	until := c.Now().Add(time.Hour).Unix()
	must(e.AddNote(ctx, work.Note{Item: it.ID, Event: "wrong-3", Text: "from the wrong one", ExpiresAt: until}))(t)
	must(e.AddNote(ctx, work.Note{Item: it.ID, Event: "right", Text: "from the right one", ExpiresAt: until}))(t)

	apart := must(e.Split(ctx, it.ID, "wrong", operator))(t)
	if apart.ID == it.ID || apart.Count != 3 || len(apart.Refs) != 2 || apart.Title != "title wrong" {
		t.Fatalf("split off %+v", apart)
	}
	left := must(e.Get(ctx, it.ID))(t)
	if left.Count != 2 || len(left.Refs) != 1 || left.Refs[0].Key != "t-right" {
		t.Fatalf("left behind %+v", left)
	}
	if left.NotSame[0] != apart.ID || apart.NotSame[0] != it.ID {
		t.Fatalf("not_same: %v %v", left.NotSame, apart.NotSame)
	}
	for id, want := range map[string]string{it.ID: "from the right one", apart.ID: "from the wrong one"} {
		if n := must(e.Notes(ctx, work.NoteQuery{Item: id}))(t); len(n) != 1 || n[0].Text != want {
			t.Fatalf("notes of %s: %+v", id, n)
		}
	}
	for _, key := range []string{"t-wrong", "t-deeper"} {
		if p := must(e.Attach(ctx, step(inChat("later-"+key, "x", thread(key)))))(t); p.Item.ID != apart.ID {
			t.Fatalf("%s still leads to %s", key, p.Item.ID)
		}
	}
	// Routing obeys: a judgement may not put them back together.
	both := step(inChat("again", "x", thread("t-wrong")))
	if p := must(e.AttachTo(ctx, both, it.ID, 0.99))(t); p.Item.ID != apart.ID {
		t.Fatalf("a judgement beat a fact: %+v", p)
	}
	_, err := e.Join(ctx, apart.ID, it.ID, turn("s"))
	wantErr(t, err, work.ErrNotSame)
	must(e.Join(ctx, apart.ID, it.ID, operator))(t)
}

func TestSplittingTheFirstEventLeavesTheRestTitled(t *testing.T) {
	t.Parallel()
	e, _ := worktest.New(t)
	it := attachOrCreate(t, e, inChat("one", "x")).Item
	must(e.AttachTo(ctx, inChat("two", "x"), it.ID, 0.95))(t)
	must(e.Split(ctx, it.ID, "one", operator))(t)
	if left := must(e.Get(ctx, it.ID))(t); left.Title != "title two" {
		t.Fatalf("kept the title of the event that left: %q", left.Title)
	}
	_, err := e.Split(ctx, it.ID, "two", operator)
	wantErr(t, err, work.ErrInvalid)
}

func TestAJudgedRefWaitsForASecondFact(t *testing.T) {
	t.Parallel()
	e, _ := worktest.New(t)
	pr := work.Ref{Kind: work.RefThread, Key: "t9"}
	it := attachOrCreate(t, e, inChat("one", "x", work.Ref{Kind: work.RefThread, Key: "t1"})).Item
	must(e.AttachTo(ctx, inChat("two", "x", pr), it.ID, 0.95))(t)
	p := must(e.Attach(ctx, inChat("three", "x", pr)))(t)
	if p.How != work.Unmatched || len(p.Suggested) != 1 || p.Suggested[0] != it.ID {
		t.Fatalf("a judged ref joined by itself: %+v", p)
	}
	// An event that also carries a known fact confirms it.
	p = must(e.Attach(ctx, inChat("four", "x", pr, work.Ref{Kind: work.RefThread, Key: "t1"})))(t)
	if p.Item.ID != it.ID {
		t.Fatalf("%+v", p)
	}
	if p := must(e.Attach(ctx, inChat("five", "x", pr)))(t); p.Item.ID != it.ID || p.How != work.Fact {
		t.Fatalf("not confirmed: %+v", p)
	}
}

func TestSeveralMatchesJoinTheMostRecentAndLinkTheRest(t *testing.T) {
	t.Parallel()
	e, c := worktest.New(t)
	r1, r2 := work.Ref{Kind: work.RefThread, Key: "1"}, work.Ref{Kind: work.RefThread, Key: "2"}
	a := attachOrCreate(t, e, inChat("a", "x", r1)).Item
	c.Add(time.Minute)
	b := attachOrCreate(t, e, inChat("b", "x", r2)).Item
	c.Add(time.Minute)
	p := must(e.Attach(ctx, inChat("c", "x", r1, r2)))(t)
	if p.Item.ID != b.ID || len(p.Item.Related) != 1 || p.Item.Related[0].Item != a.ID {
		t.Fatalf("%+v", p.Item)
	}
	if left := must(e.Get(ctx, a.ID))(t); !left.Status.Live() || len(left.Refs) != 1 {
		t.Fatalf("fused: %+v", left)
	}
}

func TestTwoPRsAreTwoItemsWhateverTheyShare(t *testing.T) {
	t.Parallel()
	e, _ := worktest.New(t)
	thread := work.Ref{Kind: work.RefThread, Key: "t1"}
	one, two := work.PRRef("some-org/app", 1), work.PRRef("some-org/app", 2)
	a := attachOrCreate(t, e, inChat("a", "x", thread, one)).Item
	_, err := e.AttachTo(ctx, inChat("b", "x", two), a.ID, 0.99)
	wantErr(t, err, work.ErrNotSame)
	p := must(e.Attach(ctx, inChat("c", "x", thread, two)))(t)
	if !p.Created || p.Item.ID == a.ID || len(p.Item.Related) != 1 || p.Item.Related[0].Item != a.ID {
		t.Fatalf("%+v", p)
	}
	for id, ref := range map[string]work.Ref{a.ID: one, p.Item.ID: two} {
		if it, _, err := e.Lookup(ctx, a.Boundary, ref); err != nil || it.ID != id {
			t.Fatalf("%s leads to %s (%v)", ref.Key, it.ID, err)
		}
	}
	if it, _, err := e.Lookup(ctx, a.Boundary, thread); err != nil || it.ID != a.ID {
		t.Fatalf("the thread moved to %s (%v)", it.ID, err)
	}
	// A branch that becomes a PR is still one piece of work.
	branch, _ := work.BranchRef("some-org/app", "topic", "main", false)
	b := attachOrCreate(t, e, inChat("d", "x", branch)).Item
	if p := must(e.Attach(ctx, inChat("e", "x", branch, work.PRRef("some-org/app", 3))))(t); p.Item.ID != b.ID {
		t.Fatalf("%+v", p)
	}
}

func TestARedeliveredEventChangesNothing(t *testing.T) {
	t.Parallel()
	e, _ := worktest.New(t)
	ev := prNotice("n1", "l", "some-org/app", 1)
	it := attachOrCreate(t, e, ev).Item
	for _, f := range []func() (work.Placed, error){
		func() (work.Placed, error) { return e.Attach(ctx, ev) },
		func() (work.Placed, error) { return e.Create(ctx, ev, nil) },
	} {
		if p := must(f())(t); !p.Repeat || p.Item.Rev != it.Rev || p.Item.Count != 1 {
			t.Fatalf("%+v", p)
		}
	}
}

func TestAMergedPRClosesOnceAndReopensWithin14Days(t *testing.T) {
	t.Parallel()
	e, c := worktest.New(t)
	it := attachOrCreate(t, e, prNotice("n1", "l1", "some-org/app", 1)).Item
	for i, login := range []string{"l1", "l2", "l3"} {
		ev := prNotice(fmt.Sprint("m", i), login, "some-org/app", 1)
		ev.Outcome = "merged"
		if p := must(e.Attach(ctx, ev))(t); p.Item.ID != it.ID || p.Item.Status != work.Done || p.Reopened {
			t.Fatalf("notice %d: %+v", i, p)
		}
	}
	c.Add(13 * 24 * time.Hour)
	p := must(e.Attach(ctx, prNotice("n2", "l1", "some-org/app", 1)))(t)
	if !p.Reopened || p.Item.ID != it.ID || p.Item.Status != work.Open || p.Item.Outcome != "" {
		t.Fatalf("%+v", p)
	}
	must(e.Finish(ctx, work.Finish{Item: it.ID, Outcome: "merged", Fact: true}))(t)
	c.Add(15 * 24 * time.Hour)
	p = attachOrCreate(t, e, prNotice("n3", "l1", "some-org/app", 1))
	if !p.Created || p.Item.ID == it.ID {
		t.Fatalf("an old item came back: %+v", p)
	}
	if p := must(e.Attach(ctx, prNotice("n4", "l2", "some-org/app", 1)))(t); p.Item.ID == it.ID {
		t.Fatal("the ref still names the old item")
	}
}

func TestAnAlarmMustBeGone(t *testing.T) {
	t.Parallel()
	e, c := worktest.New(t)
	alarm := func(id, outcome string) work.Event {
		return work.Event{ID: id, Kind: work.KindAlarm, Outcome: outcome, At: c.Now(), Severity: "critical",
			Arrival: work.Arrival{Accounts: []string{work.AccountKey("aws", "1")}, Owners: []string{work.OwnerKey("aws", "1")}, ObjectIsEvent: true},
			Refs:    []work.Ref{{Kind: work.RefAlarm, Key: "cpu"}}, GoneWhen: work.GoneWhen{QuietS: 3600}}
	}
	it := attachOrCreate(t, e, alarm("a1", "")).Item
	c.Add(time.Minute)
	if p := must(e.Attach(ctx, alarm("a2", "back to normal")))(t); p.Item.Status != work.Open {
		t.Fatalf("an OK closed it at once: %+v", p.Item)
	}
	_, err := e.Finish(ctx, work.Finish{Item: it.ID, By: turn("s"), Outcome: "fixed"})
	wantErr(t, err, work.ErrNotGone)
	c.Add(time.Hour)
	if it := must(e.Finish(ctx, work.Finish{Item: it.ID, By: turn("s"), Outcome: "fixed"}))(t); it.Status != work.Done {
		t.Fatal(it.Status)
	}
}

func TestStateTable(t *testing.T) {
	t.Parallel()
	allowed := map[string]bool{}
	for _, m := range work.Moves {
		allowed[string(m.From)+">"+string(m.To)] = true
	}
	for _, from := range work.AllStates {
		for _, to := range work.AllStates {
			if want := from == to || allowed[string(from)+">"+string(to)]; work.CanMove(from, to) != want {
				t.Errorf("%s to %s: want %v", from, to, want)
			}
		}
	}
	for _, no := range [][2]work.State{{work.Done, work.Active}, {work.Dropped, work.Done}, {work.Open, work.Folded},
		{work.Folded, work.Folding}, {work.Active, work.Folding}} {
		if work.CanMove(no[0], no[1]) {
			t.Errorf("%s to %s must not be possible", no[0], no[1])
		}
	}
	e, _ := worktest.New(t)
	it := newItem(t, e, "e1")
	blocked := work.Blocked
	_, err := e.Update(ctx, it.ID, turn("s"), work.Change{Status: &blocked})
	wantErr(t, err, work.ErrInvalid)
	must(e.Claim(ctx, work.Claim{Item: it.ID, By: turn("s")}))(t)
	why := "a reply"
	if it := must(e.Update(ctx, it.ID, turn("s"), work.Change{Status: &blocked, WaitingFor: &why}))(t); it.Status != work.Blocked {
		t.Fatal(it.Status)
	}
	must(e.Finish(ctx, work.Finish{Item: it.ID, By: turn("s"), Outcome: "shipped"}))(t)
	_, err = e.Claim(ctx, work.Claim{Item: it.ID, By: turn("s")})
	wantErr(t, err, work.ErrState)
	_, err = e.FinishFold(ctx, it.ID)
	wantErr(t, err, work.ErrState)
	must(e.StartFold(ctx, it.ID))(t)
	_, err = e.StartFold(ctx, it.ID)
	wantErr(t, err, work.ErrState)
	if it := must(e.FinishFold(ctx, it.ID))(t); it.Status != work.Folded || it.PurgeAfter == 0 {
		t.Fatalf("%+v", it)
	}
}

func TestOnlyTheOwnerActsUnlessAReasonIsGiven(t *testing.T) {
	t.Parallel()
	e, _ := worktest.New(t)
	it := newItem(t, e, "e1")
	c := must(e.Claim(ctx, work.Claim{Item: it.ID, By: task("t1")}))(t)
	step := "ship it"
	_, err := e.Update(ctx, it.ID, task("t2"), work.Change{NextStep: &step})
	wantErr(t, err, work.ErrOwned)
	stale := task("t1")
	stale.Epoch = c.Item.Epoch + 1
	_, err = e.Update(ctx, it.ID, stale, work.Change{NextStep: &step})
	wantErr(t, err, work.ErrStale)
	why := task("t2")
	why.Reason = "the owner asked me to"
	must(e.Update(ctx, it.ID, why, work.Change{NextStep: &step}))(t)
	if evs := must(e.Events(ctx, it.ID, "", 0))(t); evs[0].How != work.Noted || !strings.Contains(evs[0].What, "asked me to") {
		t.Fatalf("the reason was not kept: %+v", evs[0])
	}
	if got := must(e.Get(ctx, it.ID))(t); got.Count != 1 || got.Epoch != c.Item.Epoch {
		t.Fatalf("a reason counted as an event or changed the owner: %+v", got)
	}
	must(e.Update(ctx, it.ID, task("t3"), work.Change{Watch: "t3"}))(t)
}

func TestTheOperatorTakesOverAndGivesBack(t *testing.T) {
	t.Parallel()
	e, _ := worktest.New(t)
	it := newItem(t, e, "e1")
	first := must(e.Claim(ctx, work.Claim{Item: it.ID, By: task("t1")}))(t)
	took := must(e.Claim(ctx, work.Claim{Item: it.ID, By: operator}))(t)
	if !took.Won || took.Previous == nil || took.Previous.Sessions[0] != "t1" || took.Item.Epoch != first.Item.Epoch+1 {
		t.Fatalf("%+v", took)
	}
	if again := must(e.Claim(ctx, work.Claim{Item: it.ID, By: work.Actor{Kind: work.Operator, Session: "laptop"}}))(t); !again.Won || again.Item.Epoch != took.Item.Epoch {
		t.Fatalf("a second terminal changed the owner: %+v", again)
	}
	if c := must(e.Claim(ctx, work.Claim{Item: it.ID, By: task("t1")}))(t); c.Won || c.Item.Owner.Kind != work.Operator {
		t.Fatalf("a task took it from the operator: %+v", c)
	}
	back := must(e.Release(ctx, it.ID, operator, work.Actor{Kind: work.Orchestrator}))(t)
	if back.Owner.Kind != work.Orchestrator || back.Epoch != took.Item.Epoch+1 || back.Status != work.Active {
		t.Fatalf("%+v", back)
	}
	if c := must(e.Claim(ctx, work.Claim{Item: it.ID, By: turn("s1")}))(t); !c.Won || c.Item.Epoch != back.Epoch {
		t.Fatalf("the orchestrator's own turn lost its item: %+v", c)
	}
}

func TestLeases(t *testing.T) {
	t.Parallel()
	alive := func(l work.Liveness) work.Sweep {
		return work.Sweep{Alive: func(context.Context, work.Item) work.Liveness { return l }}
	}
	pushed := func(u, known bool) work.Sweep {
		return work.Sweep{Unpushed: func(context.Context, work.Item) (bool, bool) { return u, known }}
	}
	for _, tc := range []struct {
		name  string
		by    work.Actor
		taken work.Taking
		after time.Duration
		sweep work.Sweep
		list  func(work.Swept) []work.Item
		owner work.OwnerKind
		held  bool
	}{
		{"a turn still within its lease", turn("s"), "", 9 * time.Minute, work.Sweep{}, nil, work.Orchestrator, false},
		{"a dead turn", turn("s"), "", 11 * time.Minute, work.Sweep{}, func(s work.Swept) []work.Item { return s.Redeliver }, "", false},
		{"a dead task", task("t"), "", 31 * time.Minute, alive(work.Dead), func(s work.Swept) []work.Item { return s.TakenOver }, work.Orchestrator, false},
		{"a live task", task("t"), "", 31 * time.Minute, alive(work.Alive), nil, work.Task, false},
		{"an unreachable fleet", work.Actor{Kind: work.Fleet, Session: "f"}, "", 80 * time.Minute, work.Sweep{}, nil, work.Fleet, false},
		{"unreachable for over an hour", work.Actor{Kind: work.Fleet, Session: "f"}, "", 95 * time.Minute, work.Sweep{}, func(s work.Swept) []work.Item { return s.TakenOver }, work.Orchestrator, false},
		{"the operator away", operator, "", 3 * time.Hour, pushed(false, true), func(s work.Swept) []work.Item { return s.Held }, work.Operator, true},
		{"inferred, all pushed", operator, work.Inferred, 3 * time.Hour, pushed(false, true), func(s work.Swept) []work.Item { return s.TakenOver }, work.Orchestrator, false},
		{"inferred, unpushed", operator, work.Inferred, 3 * time.Hour, pushed(true, true), func(s work.Swept) []work.Item { return s.Held }, work.Operator, true},
		{"inferred, nobody knows", operator, work.Inferred, 3 * time.Hour, work.Sweep{}, func(s work.Swept) []work.Item { return s.Held }, work.Operator, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, c := worktest.New(t)
			it := newItem(t, e, "e1")
			must(e.Claim(ctx, work.Claim{Item: it.ID, By: tc.by, Taken: tc.taken}))(t)
			c.Add(tc.after)
			s := must(e.Sweep(ctx, tc.sweep))(t)
			got := must(e.Get(ctx, it.ID))(t)
			if got.Owner.Kind != tc.owner || got.Owner.Held != tc.held {
				t.Fatalf("owner %+v", got.Owner)
			}
			total := len(s.Redeliver) + len(s.TakenOver) + len(s.Held) + len(s.Stuck)
			if tc.list == nil && total != 0 || tc.list != nil && (total != 1 || len(tc.list(s)) != 1) {
				t.Fatalf("swept %+v", s)
			}
			if again := must(e.Sweep(ctx, tc.sweep))(t); len(again.Held)+len(again.Redeliver)+len(again.TakenOver) != 0 {
				t.Fatalf("swept twice: %+v", again)
			}
		})
	}
}

func TestThreeDeadOwnersBlockTheItem(t *testing.T) {
	t.Parallel()
	e, c := worktest.New(t)
	it := newItem(t, e, "e1")
	for i := 1; i <= 3; i++ {
		must(e.Claim(ctx, work.Claim{Item: it.ID, By: turn(fmt.Sprint("s", i))}))(t)
		c.Add(11 * time.Minute)
		s := must(e.Sweep(ctx, work.Sweep{}))(t)
		if want := i == 1; (len(s.Redeliver) == 1) != want {
			t.Fatalf("death %d: redeliver %d", i, len(s.Redeliver))
		}
		if want := i == 3; (len(s.Stuck) == 1) != want {
			t.Fatalf("death %d: stuck %d", i, len(s.Stuck))
		}
	}
	got := must(e.Get(ctx, it.ID))(t)
	if got.Status != work.Blocked || got.Owner.Kind != "" || got.WaitingFor == "" {
		t.Fatalf("%+v", got)
	}
	if c := must(e.Claim(ctx, work.Claim{Item: it.ID, By: operator}))(t); c.Item.Status != work.Active || c.Item.DeadOwners != 0 {
		t.Fatalf("the operator cannot restart it: %+v", c.Item)
	}
}

func TestHeartbeatRenewsAndRemembers(t *testing.T) {
	t.Parallel()
	e, c := worktest.New(t)
	must(e.SetMapping(ctx, work.DirKey("/home/op/code/"), "alpha"))(t)
	it := newItem(t, e, "e1")
	must(e.Claim(ctx, work.Claim{Item: it.ID, By: operator}))(t)
	c.Add(time.Hour)
	b := work.Beat{Session: "laptop", Kind: work.Operator, Directory: "/home/op/code/app", Branch: "main"}
	s := must(e.Heartbeat(ctx, b))(t)
	if s.Boundary != "alpha" || len(s.Items) != 1 {
		t.Fatalf("%+v", s)
	}
	c.Add(90 * time.Minute)
	if s := must(e.Sweep(ctx, work.Sweep{}))(t); len(s.Held) != 0 {
		t.Fatal("another of the operator's terminals did not renew the lease")
	}
	if got := must(e.Session(ctx, "laptop"))(t); got.Directory != b.Directory || got.Boundary != "alpha" {
		t.Fatalf("%+v", got)
	}
}

func TestSessionBoundary(t *testing.T) {
	t.Parallel()
	e, _ := worktest.New(t)
	must(e.SetMapping(ctx, work.DirKey("/home/op/code"), "alpha"))(t)
	must(e.SetMapping(ctx, work.DirKey("/home/op/code/beta"), "beta"))(t)
	must(e.SetMapping(ctx, work.OwnerKey("github.com", "gamma-org"), "gamma"))(t)
	for _, tc := range []struct{ dir, remote, want string }{
		{"/home/op/code/app", "", "alpha"},
		{"/home/op/code/beta/app", "", "beta"},
		{"/home/op/codex", "", ""},
		{"/tmp/x", "git@github.com:gamma-org/app.git", "gamma"},
		{"/tmp/x", "ssh://git@github.com:22/gamma-org/app", "gamma"},
		{"/home/op/code/app", "https://github.com/gamma-org/app", ""},
	} {
		got := must(e.SessionBoundary(ctx, tc.dir, tc.remote))(t)
		if tc.want == "" && !work.IsIsland(got) || tc.want != "" && got != tc.want {
			t.Errorf("%s %s: got %s, want %q", tc.dir, tc.remote, got, tc.want)
		}
	}
}

func TestSweepFindsQuietItemsAndCrashedFolds(t *testing.T) {
	t.Parallel()
	e, c := worktest.New(t)
	quiet, fold := newItem(t, e, "e1"), newItem(t, e, "e2")
	must(e.Finish(ctx, work.Finish{Item: fold.ID, Fact: true, Outcome: "merged"}))(t)
	must(e.StartFold(ctx, fold.ID))(t)
	c.Add(11 * time.Minute)
	if s := must(e.Sweep(ctx, work.Sweep{}))(t); len(s.Unfolded) != 1 || s.Unfolded[0].Status != work.Done {
		t.Fatalf("%+v", s)
	}
	c.Add(15 * 24 * time.Hour)
	if s := must(e.Sweep(ctx, work.Sweep{}))(t); len(s.Quiet) != 1 || s.Quiet[0].ID != quiet.ID {
		t.Fatalf("%+v", s.Quiet)
	}
	next := "look again on Monday"
	must(e.Update(ctx, quiet.ID, operator, work.Change{NextStep: &next}))(t)
	if s := must(e.Sweep(ctx, work.Sweep{}))(t); len(s.Quiet) != 0 {
		t.Fatal("asked again the same day")
	}
}

func TestOnlyFoldedAndDroppedItemsArePurged(t *testing.T) {
	t.Parallel()
	e, c := worktest.New(t)
	open, done, folded, dropped := newItem(t, e, "e1"), newItem(t, e, "e2"), newItem(t, e, "e3"), newItem(t, e, "e4")
	for _, it := range []work.Item{done, folded} {
		must(e.Finish(ctx, work.Finish{Item: it.ID, Fact: true, Outcome: "merged"}))(t)
	}
	must(e.StartFold(ctx, folded.ID))(t)
	must(e.FinishFold(ctx, folded.ID))(t)
	must(e.Drop(ctx, dropped.ID, operator, "nothing owed"))(t)
	c.Add(29 * 24 * time.Hour)
	must(e.Sweep(ctx, work.Sweep{}))(t)
	must(e.Get(ctx, folded.ID))(t)
	c.Add(2 * 24 * time.Hour)
	must(e.Sweep(ctx, work.Sweep{}))(t)
	for id, kept := range map[string]bool{open.ID: true, done.ID: true, folded.ID: false, dropped.ID: false} {
		if _, err := e.Get(ctx, id); (err == nil) != kept {
			t.Errorf("%s: kept %v, want %v (%v)", id, err == nil, kept, err)
		}
	}
}

func TestNotesAreForTheirAudience(t *testing.T) {
	t.Parallel()
	e, c := worktest.New(t)
	it := newItem(t, e, "e1")
	until := c.Now().Add(time.Hour).Unix()
	must(e.AddNote(ctx, work.Note{Item: it.ID, Text: "private", ExpiresAt: until}))(t)
	n := must(e.AddNote(ctx, work.Note{Item: it.ID, Text: "for the room", Audience: "conv:gchat:x", ExpiresAt: until}))(t)
	for audience, want := range map[string]int{"": 2, work.AudienceOperator: 2, "conv:gchat:x": 1, "conv:gchat:y": 0} {
		if got := must(e.Notes(ctx, work.NoteQuery{Item: it.ID, Audience: audience}))(t); len(got) != want {
			t.Errorf("%q sees %d notes, want %d", audience, len(got), want)
		}
	}
	_, err := e.AddNote(ctx, work.Note{Item: it.ID, Text: "no expiry"})
	wantErr(t, err, work.ErrInvalid)
	if err := e.ForgetNote(ctx, n.ID); err != nil {
		t.Fatal(err)
	}
	c.Add(2 * time.Hour)
	if got := must(e.Notes(ctx, work.NoteQuery{Item: it.ID}))(t); len(got) != 0 {
		t.Fatalf("expired notes: %+v", got)
	}
}

func TestSecretsAreMaskedBeforeTheyAreStored(t *testing.T) {
	t.Parallel()
	st := worktest.Store(t, ":memory:")
	e := work.New(st, work.Options{Mode: work.On, Filter: func(s string) string { return strings.ReplaceAll(s, "hunter2", "[masked]") }})
	ev := inChat("e1", "x")
	ev.Title, ev.What = "the key is hunter2", "hunter2"
	it := must(e.Create(ctx, ev, nil))(t).Item
	s := "use hunter2"
	must(e.Update(ctx, it.ID, operator, work.Change{NextStep: &s, Summary: &s, WaitingFor: &s}))(t)
	must(e.AddNote(ctx, work.Note{Item: it.ID, Text: s, ExpiresAt: time.Now().Add(time.Hour).Unix()}))(t)
	must(e.Finish(ctx, work.Finish{Item: it.ID, By: operator, Outcome: s}))(t)
	var all []any
	if err := st.WorkRead(func(t *store.WorkTx) error {
		rows, err := t.StateRows("", 100)
		evs, _ := t.Events(it.ID, "", 0)
		all = append(all, rows, evs)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(all); strings.Contains(string(b), "hunter2") {
		t.Fatalf("a secret was stored: %s", b)
	}
}

func TestTheLongestItemStillFitsAStateRow(t *testing.T) {
	t.Parallel()
	e, _ := worktest.New(t)
	long := strings.Repeat("é", 5000)
	it := newItem(t, e, "e0")
	for i := range 60 {
		ev := inChat(fmt.Sprint("x", i), "c-e0", work.Ref{Kind: work.RefThread, Key: fmt.Sprint(i, strings.Repeat("k", 300))})
		ev.Title, ev.What = long, long
		must(e.AttachTo(ctx, ev, it.ID, 0.9))(t)
	}
	got := must(e.Update(ctx, it.ID, operator, work.Change{NextStep: &long, Summary: &long, WaitingFor: &long}))(t)
	if b, _ := json.Marshal(got); len(b) > 32<<10 {
		t.Fatalf("%d bytes", len(b))
	}
}

func TestReceiptsAndRoutes(t *testing.T) {
	t.Parallel()
	e, _ := worktest.New(t)
	if err := e.AddReceipt(ctx, work.Receipt{Session: "s", Hash: "h", State: "full"}); err != nil {
		t.Fatal(err)
	}
	if r := must(e.Receipts(ctx, "s", 0))(t); len(r) != 1 || r[0].Hash != "h" {
		t.Fatalf("%+v", r)
	}
	r := must(e.AddRoute(ctx, work.Route{EventID: "e", P: 0.4, How: work.Judged}))(t)
	if err := e.MarkRoute(ctx, r.ID, "right"); err != nil {
		t.Fatal(err)
	}
	if left := must(e.Routes(ctx, true, 0))(t); len(left) != 0 {
		t.Fatalf("%+v", left)
	}
	wantErr(t, e.MarkRoute(ctx, "nope", "right"), work.ErrNotFound)
}

// Writes fail as they do on a full disk; everything that reads still answers.
func TestAFullDiskStillServesReads(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "k.db")
	st := worktest.Store(t, path)
	c := worktest.NewClock()
	e := worktest.Open(t, st, c)
	ev := prNotice("n1", "l", "some-org/app", 1)
	it := attachOrCreate(t, e, ev).Item
	must(e.AddNote(ctx, work.Note{Item: it.ID, Text: "still here", ExpiresAt: c.Now().Add(time.Hour).Unix()}))(t)
	// The note itself is a change to its item; nothing after this may be.
	if noted := must(e.Get(ctx, it.ID))(t); noted.Rev != it.Rev+1 {
		t.Fatalf("a note took the item from rev %d to %d", it.Rev, noted.Rev)
	} else {
		it = noted
	}
	full := fillDisk(t, st)

	// Pages already in the file still have room, so the first few may fit.
	stored := 1
	var err error
	for ; err == nil && stored < 500; stored++ {
		_, err = e.Create(ctx, inChat(fmt.Sprint("x", stored), "x"), nil)
	}
	stored--
	if err == nil || !strings.Contains(err.Error(), "full") {
		t.Fatalf("the writes did not hit a full disk: %v", err)
	}
	if s := e.Status(); !s.Degraded || s.Mode != work.On {
		t.Fatalf("%+v", s)
	}
	if got := must(e.Get(ctx, it.ID))(t); got.Rev != it.Rev {
		t.Fatalf("%+v", got)
	}
	if got := must(e.List(ctx, work.Query{Limit: 1000}))(t); len(got) != stored {
		t.Fatalf("%d items, %d were stored", len(got), stored)
	}
	if got := must(e.Notes(ctx, work.NoteQuery{Item: it.ID}))(t); len(got) != 1 {
		t.Fatalf("%+v", got)
	}
	must(e.Events(ctx, it.ID, "", 0))(t)
	must(e.Boundary(ctx, ev.Arrival))(t)
	if _, _, err := e.Lookup(ctx, it.Boundary, ev.Refs[0]); err != nil {
		t.Fatal(err)
	}
	full()
	must(e.Create(ctx, inChat("e2", "x"), nil))(t)
	if e.Status().Degraded {
		t.Fatal("still degraded after a good write")
	}
}

// fillDisk caps the database at its present size, which SQLite reports as a
// full disk. The answer frees it again.
func fillDisk(t testing.TB, st *store.Store) func() {
	t.Helper()
	limit := func(pages int) {
		var now int
		if err := st.DB().QueryRow(fmt.Sprintf("PRAGMA max_page_count = %d", pages)).Scan(&now); err != nil {
			t.Fatal(err)
		}
	}
	// Use up the free space inside the last pages too.
	if _, err := st.DB().Exec(`CREATE TABLE filler (x BLOB)`); err != nil {
		t.Fatal(err)
	}
	limit(1)
	for size := 3000; size > 0; size /= 2 {
		for {
			if _, err := st.DB().Exec(`INSERT INTO filler VALUES (randomblob(?))`, size); err != nil {
				break
			}
		}
	}
	return func() { limit(1 << 30) }
}
