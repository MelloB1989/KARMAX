package workclaim

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/work"
)

// A day through the real send funnel. Nobody in the simulation decides who
// answers: the desk's decisions start turns (Arrived's role, RouteActs, what
// it gives owners), every answer is sent through comms.Guarded, and what
// counts is what reached the fake channel. Owners: a slow one, a dead one, a
// fleet session (answers by its own ways, so it gets questions as news), an
// operator who takes a matter over and gives it back three times; two
// processes share the database; a loop answers Google Chat beside the router.

type day2Matter struct {
	name    string
	owner   work.Actor // Kind "": nobody
	latency time.Duration
	dead    bool
	item    work.Item
}

type day2Event struct {
	key, matter, source, chat string
	ask, urgent                bool
	at                         time.Time
}

type day2Send struct {
	who string
	at  time.Time
}

type day2Result struct {
	events, questions, lost, doubled, turns, blocked int
	perQuestion                                      map[int]int
	worstWait                                        time.Duration
	worstEvent                                       string
}

func (r day2Result) String() string {
	var dist []string
	for _, n := range slices.Sorted(func(yield func(int) bool) {
		for k := range r.perQuestion {
			if !yield(k) {
				return
			}
		}
	}) {
		dist = append(dist, fmt.Sprintf("%d answers: %d", n, r.perQuestion[n]))
	}
	return fmt.Sprintf("%d events, %d questions; lost %d, doubled %d; per question [%s]; worst wait of a person %s (%s); turns %d; held at the wire %d",
		r.events, r.questions, r.lost, r.doubled, strings.Join(dist, ", "), r.worstWait, r.worstEvent, r.turns, r.blocked)
}

type day2 struct {
	t        *testing.T
	r        *rig
	desks    [2]*Desk
	one      bool
	noWire   bool // one actor without the check at the wire, as d8217265 was
	rnd      *rand.Rand
	matters  []*day2Matter
	events   map[string]*day2Event
	sent     map[string][]day2Send
	due      []day2Action
	seenGive int
	seenRout int
	gotIDs   map[string]bool
	turns    int
	blocked  int
}

type day2Action struct {
	at   time.Time
	who  string // "owner" | "route"
	key  string
	note string
}

func (d *day2) now() time.Time { return d.r.clock.Now() }

func newDay2(t *testing.T, seed uint64, one, noWire bool) *day2 {
	r := rigOn(t, filepath.Join(t.TempDir(), "w.db"))
	r.one = one
	r.wire = func(o work.Owner) bool { return o.Kind == work.Task } // tasks answer through KARMAX's send; the fleet does not
	d := &day2{t: t, r: r, one: one, noWire: noWire, rnd: rand.New(rand.NewPCG(seed, seed^0x5eed)),
		events: map[string]*day2Event{}, sent: map[string][]day2Send{}, gotIDs: map[string]bool{}}
	d.matters = []*day2Matter{
		{name: "slow task", owner: work.Actor{Kind: work.Task, Session: "t1"}, latency: 15 * time.Minute},
		{name: "dead task", owner: work.Actor{Kind: work.Task, Session: "t2"}, dead: true},
		{name: "quick task", owner: work.Actor{Kind: work.Task, Session: "t3"}, latency: 3 * time.Minute},
		{name: "fleet task", owner: work.Actor{Kind: work.Fleet, Session: "f1"}, latency: 4 * time.Minute},
		{name: "held by the operator", owner: work.Actor{Kind: work.Task, Session: "t4"}, latency: 4 * time.Minute},
		{name: "nobody's", owner: work.Actor{}},
		{name: "nobody's too", owner: work.Actor{}},
	}
	for i, m := range d.matters {
		id := strings.Repeat("m", i+1) // the rig's items differ by the length of their id
		if m.owner.Kind == "" {
			m.item = r.item(id)
		} else {
			m.item = r.owned(id, m.owner)
		}
	}
	d.restart()
	return d
}

// restart is both processes starting again on the shared database.
func (d *day2) restart() {
	for i := range d.desks {
		d.desks[i] = New(d.r.rec, d.r.st, Options{Hands: d.r, Now: d.r.clock.Now, OneActor: d.one, AtTheWire: d.r.wire})
	}
	d.r.Desk = d.desks[0]
	if d.one && !d.noWire {
		desk := d.desks[0]
		comms.SetAnswerCheck(func(ctx context.Context, event, who, text string) (bool, string, string, error) {
			return desk.Speak(ctx, event, who, text)
		})
	} else {
		comms.SetAnswerCheck(nil)
	}
}

// send is an answer through the funnel every channel and tool goes through.
func (d *day2) send(who, key string) {
	e := d.events[key]
	ctx := comms.AnsweringFor(context.Background(), who, key)
	err := comms.Guarded(ctx, comms.Outgoing{Service: "sim", Target: e.chat, Text: who + " answers " + key}, func(context.Context) error {
		d.sent[key] = append(d.sent[key], day2Send{who, d.now()})
		return nil
	})
	if errors.Is(err, comms.ErrAnswered) {
		d.blocked++
	} else if err != nil {
		d.t.Fatalf("send %s: %v", key, err)
	}
}

func (d *day2) later(after time.Duration, who, key string) {
	d.due = append(d.due, day2Action{at: d.now().Add(after), who: who, key: key})
}

func (d *day2) arrive(i int) {
	m := d.matters[d.rnd.IntN(len(d.matters))]
	sources := []string{"mail", "whatsapp", "gchat", "github", "calendar", "fleet"}
	src := sources[d.rnd.IntN(len(sources))]
	e := &day2Event{key: fmt.Sprintf("ev%03d", i), matter: m.name, source: src, chat: "conv:" + src + ":" + m.name,
		ask: (src == "mail" || src == "whatsapp" || src == "gchat") && d.rnd.Float64() < 0.6, urgent: d.rnd.Float64() < 0.05, at: d.now()}
	d.events[e.key] = e
	desk := d.desks[i%2] // the two processes take turns reading the log
	it, _ := d.r.rec.Get(context.Background(), m.item.ID)
	dec := desk.Arrived(context.Background(), Arrival{Event: "w-" + e.key, Log: e.key, Item: it.ID, What: src + " message",
		Handler: main_, Person: e.ask, Urgent: e.urgent, Chat: e.chat})
	if e.source == "gchat" && e.ask {
		// The loop that answers Google Chat answers beside the router, as
		// today's route; the router leaves that chat to it (leftToLoops).
		d.turns++
		d.later(time.Minute, "route", e.key)
		return
	}
	if dec.Role == Works || dec.Role == Answers {
		d.turns++
		if e.ask {
			d.later(time.Minute, "route", e.key)
		}
	}
}

func (d *day2) owner(name string) *day2Matter {
	for _, m := range d.matters {
		if named(work.Owner{Kind: m.owner.Kind, Sessions: []string{m.owner.Session}}) == name {
			return m
		}
	}
	return nil
}

// step is one minute: what is due is done, both desks tick, and what they
// gave or handed back starts turns.
func (d *day2) step() {
	d.r.clock.Add(time.Minute)
	now := d.now()
	var rest []day2Action
	for _, a := range d.due {
		if a.at.After(now) {
			rest = append(rest, a)
			continue
		}
		d.send(a.who, a.key)
	}
	d.due = rest
	for _, desk := range d.desks {
		if err := desk.Tick(context.Background()); err != nil && !errors.Is(err, errBusy) {
			d.t.Logf("tick: %v", err)
		}
	}
	for ; d.seenGive < len(d.r.given); d.seenGive++ {
		g := d.r.given[d.seenGive]
		if d.gotIDs[g.m.ID] {
			continue
		}
		d.gotIDs[g.m.ID] = true
		m := d.owner(g.to)
		if m == nil || m.dead {
			continue
		}
		d.turns++
		if g.m.Kind == Event && g.m.Ask && !g.m.Info && d.events[g.m.Log] != nil {
			d.later(m.latency, "owner", g.m.Log)
		}
	}
	for ; d.seenRout < len(d.r.routed); d.seenRout++ {
		key, _, _ := strings.Cut(d.r.routed[d.seenRout], ":")
		d.turns++
		if e := d.events[key]; e != nil && e.ask {
			d.later(time.Minute, "route", key)
		}
	}
}

func (d *day2) operator(take bool) {
	m := d.matters[4]
	if take {
		if _, err := d.desks[0].Take(context.Background(), m.item.ID, "op", work.Taken); err != nil {
			d.t.Fatal(err)
		}
		return
	}
	if _, err := d.desks[1].GiveBack(context.Background(), m.item.ID); err != nil {
		d.t.Fatal(err)
	}
	// Given back, it is the orchestrator's (GiveBack), and stays so.
}

func runDay2(t *testing.T, seed uint64, one, noWire bool, n int) day2Result {
	d := newDay2(t, seed, one, noWire)
	takes := map[int]bool{60: true, 260: true, 460: true}
	gives := map[int]bool{120: false, 320: false, 520: false}
	for i := 0; i < n; i++ {
		if takes[i] {
			d.operator(true)
		}
		if _, ok := gives[i]; ok {
			d.operator(false)
		}
		if i == n/2 {
			d.restart() // both processes stop and start again
		}
		d.arrive(i)
		for range 1 + d.rnd.IntN(2) {
			d.step()
		}
	}
	for range 180 {
		d.step()
	}
	res := day2Result{events: n, perQuestion: map[int]int{}, turns: d.turns, blocked: d.blocked}
	keys := make([]string, 0, len(d.events))
	for k := range d.events {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		e := d.events[k]
		if !e.ask {
			continue
		}
		res.questions++
		s := d.sent[k]
		res.perQuestion[len(s)]++
		switch {
		case len(s) == 0:
			res.lost++
		case len(s) > 1:
			res.doubled++
		}
		if len(s) > 0 {
			if w := s[0].at.Sub(e.at); w > res.worstWait {
				res.worstWait, res.worstEvent = w, fmt.Sprintf("%s, %s, %s", k, e.matter, e.source)
			}
		}
	}
	return res
}

func TestADayThroughTheFunnel(t *testing.T) {
	t.Cleanup(func() { comms.SetAnswerCheck(nil) })
	n := 600
	if testing.Short() {
		n = 200
	}
	for _, seed := range []uint64{1, 2, 3} {
		before := runDay2(t, seed, false, false, n)
		turnsOnly := runDay2(t, seed, true, true, n)
		after := runDay2(t, seed, true, false, n)
		t.Logf("seed %d, claims on, one actor off:      %s", seed, before)
		t.Logf("seed %d, one actor, no check at the wire: %s", seed, turnsOnly)
		t.Logf("seed %d, one actor:                      %s", seed, after)
		if after.lost != 0 || after.doubled != 0 || after.perQuestion[1] != after.questions {
			t.Errorf("seed %d: one actor lost %d, doubled %d", seed, after.lost, after.doubled)
		}
		if after.worstWait > 12*time.Minute {
			t.Errorf("seed %d: a person waited %s", seed, after.worstWait)
		}
	}
}
