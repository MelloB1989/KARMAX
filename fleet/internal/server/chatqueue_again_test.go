package server

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/desk"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// The address of a writer's device while a message waits: known again in time it goes, else it is refused, and soon.
func TestQueueDeviceGone(t *testing.T) {
	t.Parallel()
	for name, k := range map[string]struct {
		now  tailnet.Who // at the address; nobody without a login
		back bool
	}{
		"gone":                {tailnet.Who{}, false},
		"gone, and back":      {tailnet.Who{}, true},
		"another device":      {tailnet.Who{Login: "w1@example.com", StableID: "nOther"}, false},
		"another's, the same": {tailnet.Who{Login: "w2@example.com", StableID: "nW1"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newQueueRig(t)
			at := &whoNow{fakeWho: c.who, ip: writerIP(1)}
			c.stop()
			c.at = at
			c.start()
			c.desk.blocks(fleetapi.WhyBox)
			_, one := c.send(writerIP(1), "message-one", "one", true)
			c.send(writerIP(2), "message-two", "two", true)
			at.set(&k.now)
			c.desk.blocks("")
			c.until("it waits for its writer", func() bool {
				x, _ := c.db.QueuedByID(one.Message)
				return x.State != ledger.QueueWaiting || x.Why == fleetapi.WhyRights
			})
			if k.back {
				at.set(nil)
			}
			c.until("the other's is in", func() bool { return strings.Contains(fmt.Sprint(words(c.desk.got())), "two") })
			x, _ := c.db.QueuedByID(one.Message)
			if k.back {
				if x.State != ledger.QueueSent {
					t.Errorf("%s, %s", x.State, x.Why)
				}
			} else if x.State != ledger.QueueRefused || x.Why != fleetapi.WhyDevice || len(c.desk.got()) != 1 {
				t.Errorf("%s, %s; in: %q", x.State, x.Why, c.desk.got())
			}
		})
	}
}

// A client that knows of no queue is held; the same id asked again with "queue" is told that it waits, and it goes.
func TestQueueAskedAgainStays(t *testing.T) {
	t.Parallel()
	c := newQueueRig(t)
	c.desk.blocks(fleetapi.WhyBox)
	first := make(chan int, 1)
	go func() {
		rec, _ := c.send(writerIP(1), "message-one", "one", false)
		first <- rec.Code
	}()
	c.until("it waits", func() bool { all, _ := c.db.QueueOpen("chat-mate"); return len(all) == 1 })
	if rec, out := c.send(writerIP(1), "message-one", "one", true); rec.Code != 200 || !out.Queued {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if code := <-first; code != 200 {
		t.Errorf("the first is told %d, and it goes", code)
	}
	c.desk.blocks("")
	c.until("it is in", func() bool { return len(c.desk.got()) == 1 })
}

// What did not go is kept until its writer saw it, and is told once.
func TestQueueUndoneIsTold(t *testing.T) {
	m := newNotifyRig(t)
	x := &Notices{N: m.notes, Of: m.fleet, Queue: m.db, Log: t.Logf}
	look := func() {
		t.Helper()
		if err := x.Look(context.Background(), time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	const login = "ada@example.com"
	long := time.Now().Add(-60 * 24 * time.Hour)
	add := func(id string, stays bool, state, why string, ended time.Time) {
		t.Helper()
		if _, err := m.db.Enqueue(ledger.Queued{ID: id, Session: "lead-secret", Of: "1", Login: login, Text: "the words", Stays: stays, At: long}, 5, 20); err != nil {
			t.Fatal(err)
		}
		if is, err := m.db.QueueMove(id, state, why, ended, ledger.QueueWaiting); !is || err != nil {
			t.Fatal(is, err)
		}
	}
	add("w-old", true, ledger.QueueExpired, "", long.Add(queueKeeps))
	add("w-held", false, ledger.QueueRefused, fleetapi.WhyRights, long.Add(time.Second)) // its request was told
	add("w-back", true, ledger.QueueBack, "", long)
	look()
	look()
	x.told = nil // fleetd starts anew
	look()
	in := m.inbox(adaIP).Items
	if len(in) != 1 || in[0].Title != "A message of yours was not sent" || strings.Contains(in[0].Title+in[0].Body, "secret") || strings.Contains(in[0].Body, "the words") {
		t.Fatalf("%+v", in)
	}
	if b := m.kinds(bobIP); b != "" {
		t.Errorf("Bob is told %q", b)
	}

	// Two months old, and its words are still there: nobody saw it.
	if err := m.db.DropQueued(time.Now().Add(-queueTells), 1); err != nil {
		t.Fatal(err)
	}
	q := &ChatQueue{DB: m.db, files: &chatFiles{}, Log: t.Logf}
	for range 2 {
		if u, err := q.undone(login); err != nil || len(u) != 2 || u[0].Text != "the words" {
			t.Fatalf("%+v %v", u, err)
		}
	}
	// A day after they saw it, it is over.
	if u, err := m.db.QueueUndone(login, time.Now().Add(time.Minute)); err != nil || len(u) != 0 {
		t.Errorf("%+v %v", u, err)
	}
	if is, err := m.db.QueueAway("w-old", login); !is || err != nil {
		t.Fatal(is, err)
	}
	look()
	if k := m.kinds(adaIP); !strings.HasSuffix(k, "(read)") {
		t.Errorf("put away, and still told: %q", k)
	}
}

// A message left standing in the box: the operators who may write there hear of it once, until the next one is in; and
// the writer whose client hung up hears that theirs went in.
func TestQueueStuckIsTold(t *testing.T) {
	m := newNotifyRig(t)
	s := fleetapi.DeskSession{Name: "lead-x", Label: "the shop", Claude: "c1", Running: true}
	d := &fakeSessions{l: fleetapi.DeskList{Sessions: []fleetapi.DeskSession{s}}}
	x := &Notices{N: m.notes, Of: m.fleet, Desk: d, Queue: m.db, Log: t.Logf}
	look := func() {
		t.Helper()
		if err := x.Look(context.Background(), time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Now().Add(-time.Minute)
	put := func(id, state, why string, stays, hung bool) {
		t.Helper()
		if _, err := m.db.Enqueue(ledger.Queued{ID: id, Session: s.Name, Of: deskAt(s).Of, Login: "bob@example.org", Text: "the words", Stays: stays, At: at}, 5, 20); err != nil {
			t.Fatal(err)
		}
		at = at.Add(time.Second)
		if is, err := m.db.QueueGo(id, id, at); !is || err != nil {
			t.Fatal(is, err)
		}
		if is, err := m.db.QueueHung(id); is != hung || err != nil {
			t.Fatal(is, err)
		}
		at = at.Add(time.Second)
		if is, err := m.db.QueueMove(id, state, why, at, ledger.QueueGoing); !is || err != nil {
			t.Fatal(is, err)
		}
	}
	titles := func(ip string) (out string) {
		for _, n := range m.inbox(ip).Items {
			out += n.Title + "; "
		}
		return out
	}
	const needs, bobs = "The input box of a session needs a look", "A message of yours may not have arrived"
	put("w-1", ledger.QueueUnsure, fleetapi.WhyStands, true, false)
	look()
	look()
	if a, b := titles(opIP), titles(bobIP); strings.Count(a, needs) != 1 || strings.Contains(b, needs) || strings.Count(b, bobs) != 1 {
		t.Fatalf("the operator: %q; Bob: %q", a, b)
	}
	if strings.Contains(fmt.Sprint(m.inbox(opIP).Items), "the words") {
		t.Error("the words are in it")
	}
	put("w-2", ledger.QueueSent, "", false, true)
	look()
	look()
	if k := m.kinds(opIP); !strings.HasSuffix(k, "(read)") {
		t.Errorf("the box is free, and still told: %q", k)
	}
	if b := titles(bobIP); strings.Count(b, "went in after all") != 1 {
		t.Errorf("Bob: %q", b)
	}
}

// Somebody's words in the box keep the others' messages out for long: the operators are told once, until they are gone.
func TestQueueBoxedIsTold(t *testing.T) {
	m := newNotifyRig(t)
	s := fleetapi.DeskSession{Name: "lead-x", Label: "the shop", Claude: "c1", Running: true}
	x := &Notices{N: m.notes, Of: m.fleet, Desk: &fakeSessions{l: fleetapi.DeskList{Sessions: []fleetapi.DeskSession{s}}}, Queue: m.db, Log: t.Logf}
	told := func() string {
		t.Helper()
		for range 2 {
			if err := x.Look(context.Background(), time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		return m.kinds(opIP)
	}
	if _, err := m.db.Enqueue(ledger.Queued{ID: "w-1", Session: s.Name, Of: deskAt(s).Of, Login: "bob@example.org", Text: "the words", Stays: true, At: time.Now().Add(-time.Hour)}, 5, 20); err != nil {
		t.Fatal(err)
	}
	why := func(why string, ago time.Duration) {
		t.Helper()
		if is, err := m.db.QueueWhy("w-1", why, time.Now().Add(-ago)); !is || err != nil {
			t.Fatal(is, err)
		}
	}
	why(fleetapi.WhyBox, queueBoxed-time.Minute)
	if got := told(); got != "" {
		t.Errorf("told too early: %q", got)
	}
	why(fleetapi.WhyAsks, 0)
	why(fleetapi.WhyBox, queueBoxed+time.Minute)
	if got := told(); strings.Count(got, fleetapi.NotifyQuestion) != 1 || strings.HasSuffix(got, "(read)") {
		t.Errorf("told %q, want it once", got)
	}
	if all := fmt.Sprint(m.inbox(opIP).Items); strings.Contains(all, "the words") || !strings.Contains(all, "words stand in it that nobody sent") {
		t.Errorf("it says %s", all)
	}
	if all := fmt.Sprint(m.inbox(bobIP).Items); strings.Contains(all, "needs a look") {
		t.Errorf("Bob is told of the box: %s", all)
	}
	why(fleetapi.WhyAsks, 0)
	if got := told(); !strings.HasSuffix(got, "(read)") {
		t.Errorf("the box is free, and still told: %q", got)
	}
}

type lossyDesk struct {
	fakeSessions
	lost []desk.LostWords
}

func (d *lossyDesk) LostWords() []desk.LostWords { return slices.Clone(d.lost) }
func (d *lossyDesk) ToldLost(l desk.LostWords) {
	d.lost = slices.DeleteFunc(d.lost, func(o desk.LostWords) bool { return o.At.Equal(l.At) })
}

// Words that went with a Claude Code are told to the operators once, by the session's name, also when that is gone.
func TestLostWordsAreTold(t *testing.T) {
	for _, there := range []bool{true, false} {
		m := newNotifyRig(t)
		s := fleetapi.DeskSession{Name: "lead-x", Label: "the shop", Claude: "c1"}
		d := &lossyDesk{lost: []desk.LostWords{{Session: s, At: time.Now()}}}
		if there {
			d.l.Sessions = []fleetapi.DeskSession{s}
		}
		x := &Notices{N: m.notes, Of: m.fleet, Desk: d, Log: t.Logf}
		for range 2 {
			if err := x.Look(context.Background(), time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		if got := m.kinds(opIP); strings.Count(got, fleetapi.NotifyQuestion) != 1 || len(d.lost) != 0 {
			t.Errorf("there %v: told %q, left %+v", there, got, d.lost)
		}
		if all := fmt.Sprint(m.inbox(opIP).Items); !strings.Contains(all, "in the session the shop, and had not sent, were lost") {
			t.Errorf("it says %s", all)
		}
		if all := fmt.Sprint(m.inbox(bobIP).Items); strings.Contains(all, "were lost") {
			t.Errorf("Bob is told: %s", all)
		}
	}
}
