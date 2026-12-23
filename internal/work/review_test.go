package work_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/work/worktest"
)

func TestAKnownPRStaysOnItsItemWhateverElseTheEventTouches(t *testing.T) {
	t.Parallel()
	e, c := worktest.New(t)
	thread := work.Ref{Kind: work.RefThread, Key: "t2"}
	one, two := work.PRRef("some-org/app", 1), work.PRRef("some-org/app", 2)
	a := attachOrCreate(t, e, inChat("a", "x", one)).Item
	c.Add(time.Minute)
	b := attachOrCreate(t, e, inChat("b", "x", two, thread)).Item // the more recent one
	merged := inChat("m", "x", one, thread)
	merged.Outcome = "merged"
	p := must(e.Attach(ctx, merged))(t)
	if p.Item.ID != a.ID || p.Item.Status != work.Done || len(p.Item.Related) != 1 || p.Item.Related[0].Item != b.ID {
		t.Fatalf("%+v", p)
	}
	if all := must(e.List(ctx, work.Query{States: work.AllStates}))(t); len(all) != 2 {
		t.Fatalf("%d items", len(all))
	}
}

func TestAJudgementNeverFinishesWork(t *testing.T) {
	t.Parallel()
	e, _ := worktest.New(t)
	it := attachOrCreate(t, e, inChat("a", "x")).Item
	merged := inChat("b", "x", work.PRRef("some-org/app", 5))
	merged.Outcome = "merged"
	if p := must(e.AttachTo(ctx, merged, it.ID, 0.87))(t); p.Item.Status != work.Open || p.Item.Outcome != "" {
		t.Fatalf("a guess closed it: %+v", p.Item)
	}
	// Split off again, the event is about its own work, which is finished.
	apart := must(e.Split(ctx, it.ID, "b", operator))(t)
	if apart.Status != work.Done || apart.Outcome != "merged" {
		t.Fatalf("%+v", apart)
	}
	if left := must(e.Get(ctx, it.ID))(t); left.Status != work.Open {
		t.Fatalf("%+v", left)
	}
}

func TestSplittingTheEventThatClosedAnItemReopensIt(t *testing.T) {
	t.Parallel()
	e, c := worktest.New(t)
	thread := work.Ref{Kind: work.RefThread, Key: "t1"}
	it := attachOrCreate(t, e, inChat("a", "x", thread)).Item
	c.Add(time.Minute)
	closing := inChat("b", "x", thread)
	closing.Outcome, closing.At = "shipped", c.Now()
	if p := must(e.Attach(ctx, closing))(t); p.Item.Status != work.Done {
		t.Fatalf("%+v", p.Item)
	}
	if apart := must(e.Split(ctx, it.ID, "b", operator))(t); apart.Status != work.Done {
		t.Fatalf("%+v", apart)
	}
	if left := must(e.Get(ctx, it.ID))(t); left.Status != work.Open || left.Outcome != "" {
		t.Fatalf("%+v", left)
	}
}

func TestAReasonDoesNotTakeAnItem(t *testing.T) {
	t.Parallel()
	e, _ := worktest.New(t)
	it := newItem(t, e, "e1")
	must(e.Claim(ctx, work.Claim{Item: it.ID, By: operator}))(t)
	loop := work.Actor{Kind: work.Loop, Session: "l", Reason: "I want it"}
	for _, to := range []work.Actor{loop, {}} {
		_, err := e.Release(ctx, it.ID, loop, to)
		wantErr(t, err, work.ErrOwned)
	}
}

func TestOwnersAreOnlyRecordedWhileClaimsAreOff(t *testing.T) {
	t.Parallel()
	e := work.New(worktest.Store(t, ":memory:"), work.Options{Mode: work.On})
	it := newItem(t, e, "e1")
	must(e.Claim(ctx, work.Claim{Item: it.ID, By: task("t1")}))(t)
	next := "x"
	must(e.Update(ctx, it.ID, task("t2"), work.Change{NextStep: &next}))(t)
}

func TestTwoCompaniesAtOnceBelongToNeither(t *testing.T) {
	t.Parallel()
	e, _ := worktest.New(t)
	x, y := work.AccountKey("mail", "a"), work.AccountKey("mail", "b")
	must(e.SetMapping(ctx, x, "alpha"))(t)
	must(e.SetMapping(ctx, y, "beta"))(t)
	it := attachOrCreate(t, e, work.Event{ID: "e", Arrival: work.Arrival{Accounts: []string{x, y}}}).Item
	if !work.IsIsland(it.Boundary) {
		t.Fatal(it.Boundary)
	}
	for ref, b := range map[string]string{x: "alpha", y: "beta"} {
		if r := must(e.SetMapping(ctx, ref, b))(t); len(r.Items) != 0 {
			t.Fatalf("mapping %s again moved %v into %s", ref, r.Items, b)
		}
	}
}

func TestATurnThatTookOverFromADeadTaskIsRedelivered(t *testing.T) {
	t.Parallel()
	e, c := worktest.New(t)
	it := newItem(t, e, "e1")
	must(e.Claim(ctx, work.Claim{Item: it.ID, By: task("t1")}))(t)
	c.Add(2 * time.Hour)
	if s := must(e.Sweep(ctx, work.Sweep{}))(t); len(s.TakenOver) != 1 {
		t.Fatalf("%+v", s)
	}
	c.Add(11 * time.Minute)
	if s := must(e.Sweep(ctx, work.Sweep{}))(t); len(s.Redeliver) != 1 {
		t.Fatalf("nobody was told: %+v", s)
	}
}

func TestABlockedItemKeepsItsReasonAndAJoinItsEpoch(t *testing.T) {
	t.Parallel()
	e, _ := worktest.New(t)
	a, b := attachOrCreate(t, e, inChat("a", "x")).Item, attachOrCreate(t, e, inChat("b", "x")).Item
	me := turn("s")
	me.Epoch = must(e.Claim(ctx, work.Claim{Item: a.ID, By: me}))(t).Item.Epoch
	blocked, why, none := work.Blocked, "a reply", ""
	must(e.Update(ctx, a.ID, me, work.Change{Status: &blocked, WaitingFor: &why}))(t)
	_, err := e.Update(ctx, a.ID, me, work.Change{WaitingFor: &none})
	wantErr(t, err, work.ErrInvalid)
	must(e.Join(ctx, a.ID, b.ID, me))(t)
}

func TestAnOutageFromTheStartIsSeen(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.srv.Down(true)
	newItem(t, r.e, "e1")
	started := r.c.Now().Unix()
	for range 3 {
		if _, err := r.cp.Step(ctx); err == nil {
			t.Fatal("no error")
		}
		r.c.Add(10 * time.Minute)
	}
	if s := r.e.Status(); s.StuckSince != started {
		t.Fatalf("stuck since %d, want %d", s.StuckSince, started)
	}
	r.srv.Down(false)
	r.step()
	if s := r.e.Status(); s.StuckSince != 0 {
		t.Fatalf("%+v", s)
	}
}

func TestFlushSaysWhenThereIsNowhereToSend(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.srv.Old(true)
	newItem(t, r.e, "e1")
	if err := r.cp.Flush(ctx); !errors.Is(err, work.ErrStateOld) {
		t.Fatal(err)
	}
}

func TestALaterCopyNobodyHereCanReadIsSetAside(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	it := newItem(t, r.e, "e1")
	r.step()
	key := it.Boundary + "/item/" + it.ID
	rows := r.srv.Rows()
	row := rows[key]
	row.Version++
	row.Value = json.RawMessage(fmt.Sprintf(`{"rev":99,"write_id":"Z","id":[],"boundary":%q}`, it.Boundary))
	rows[key] = row
	r.srv.SetRows(rows)
	next := "x"
	must(r.e.Update(ctx, it.ID, operator, work.Change{NextStep: &next}))(t)
	r.step()
	if s := r.e.Status(); s.Quarantined != 1 || s.Pending != 0 || !strings.Contains(s.Quarantine[0], "cannot read") {
		t.Fatalf("%+v", s)
	}
}

// On a server database another writer can queue a newer revision between the
// copier's read and its write.
func TestSettlingAnOldWriteKeepsTheNewerOne(t *testing.T) {
	t.Parallel()
	st := worktest.Store(t, ":memory:")
	newer := store.StateRow{Key: "a/item/1", Boundary: "a", Rev: 2, Value: "{}", WriteID: "W2", Status: store.StatePending, NextAt: 9}
	old := newer
	old.Rev, old.WriteID, old.Status, old.Version = 1, "W1", store.StateSent, 7
	if err := st.WorkTx(func(tx *store.WorkTx) error {
		if err := tx.PutState(newer); err != nil {
			return err
		}
		settled, err := tx.SettleState(old, "W1")
		if settled {
			t.Error("settled over a newer write")
		}
		got, _, _ := tx.State(newer.Key)
		if got.WriteID != "W2" || got.Status != store.StatePending || got.Version != 7 || got.NextAt != 0 {
			t.Errorf("%+v", got)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAListingThatAlwaysFailsDoesNotStopCopying(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.srv.NoList(true)
	it := r.busy()
	started := r.c.Now()
	var compared []time.Duration
	for r.c.Now().Sub(started) < 10*time.Minute {
		if _, err := r.cp.Step(ctx); err != nil {
			compared = append(compared, r.c.Now().Sub(started))
		}
		if r.c.Now() == started {
			r.same() // everything held was sent on the first step
			next := "sent while the comparison waits"
			must(r.e.Update(ctx, it.ID, operator, work.Change{NextStep: &next}))(t)
		}
		r.c.Add(time.Second)
	}
	r.same()
	for i, want := range []time.Duration{0, 2, 6, 14, 30, 62, 126, 254, 510} {
		if i >= len(compared) || compared[i] != want*time.Second {
			t.Fatalf("compared at %v", compared)
		}
	}
	if s := r.e.Status(); !s.ComparePending || s.StuckSince != started.Unix() || s.Pending != 0 {
		t.Fatalf("%+v", s)
	}
	r.srv.NoList(false)
	r.c.Add(6 * time.Minute)
	r.step()
	r.same()
	if s := r.e.Status(); s.ComparePending || s.StuckSince != 0 {
		t.Fatalf("%+v", s)
	}
}

func TestAMessageAboutTwoThingsIsLinkedToBoth(t *testing.T) {
	t.Parallel()
	e, _ := worktest.New(t)
	a, b := attachOrCreate(t, e, inChat("a", "x")).Item, attachOrCreate(t, e, inChat("b", "x")).Item
	elsewhere := attachOrCreate(t, e, inChat("c", "y")).Item
	ev := inChat("d", "x")
	ev.Related = []work.Related{{Item: b.ID, P: 0.9}, {Item: elsewhere.ID, P: 0.9}, {Item: a.ID, P: 0.9}}
	p := must(e.AttachTo(ctx, ev, a.ID, 0.95))(t)
	if len(p.Item.Related) != 1 || p.Item.Related[0].Item != b.ID {
		t.Fatalf("%+v", p.Item.Related)
	}
}
