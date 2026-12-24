package workclaim

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/work"
)

// A simulated day of one company's work: matters with owners of every kind,
// news over mail, two chat services, GitHub, the calendar and a fleet task.
// Nothing leaves the test: owners and today's route are fakes that answer
// what they are given, as they would.

type dayEvent struct {
	id, source string
	matter     int
	ask        bool // somebody waits for an answer
	urgent     bool
	at         time.Duration
}

type dayMatter struct {
	name  string
	owner work.Actor // Kind "": nobody owns it
	delay time.Duration
	noWay bool // the owner cannot be reached
	item  work.Item
}

var daySources = []string{"mail", "whatsapp", "slack", "github", "calendar", "fleet"}

func dayMatters() []dayMatter {
	return []dayMatter{
		{name: "brindlewick contract", owner: work.Actor{Kind: work.Task, Session: "t1"}, delay: 2 * time.Minute},
		{name: "kestrel release", owner: work.Actor{Kind: work.Task, Session: "t2"}, delay: 40 * time.Minute},
		{name: "harbor invoice", owner: work.Actor{Kind: work.Fleet, Session: "f1"}, delay: 5 * time.Minute},
		{name: "ostrava outage", owner: work.Actor{Kind: work.Fleet, Session: "f2"}, noWay: true},
		{name: "quarry onboarding", owner: work.Actor{Kind: work.Orchestrator, Session: "main/a"}},
		{name: "lumen audit", owner: work.Actor{Kind: work.Orchestrator, Session: "main/b"}},
		{name: "board pack", owner: work.Actor{Kind: work.Operator, Session: "op1"}},
		{name: "office move"},
		{name: "vendor survey"},
	}
}

func dayEvents(n int, seed uint64, matters int) []dayEvent {
	rnd := rand.New(rand.NewPCG(seed, 7))
	out := make([]dayEvent, n)
	for i := range out {
		out[i] = dayEvent{id: fmt.Sprintf("ev%03d", i), source: daySources[rnd.IntN(len(daySources))], matter: rnd.IntN(matters),
			ask: rnd.Float64() < 0.4, urgent: rnd.Float64() < 0.03, at: time.Duration(i) * 10 * time.Hour / time.Duration(n)}
	}
	return out
}

// dayTally is what happened to the day's events.
type dayTally struct {
	acted     map[int]map[string]bool // matter -> who acted on its events
	actors    map[string]int          // event -> how many acted on it
	answers   map[string]int          // event that asked -> answers
	routeRuns map[string]int          // event -> turns of today's route
	operator  int                     // messages to the operator
	turns     int                     // turns spent: today's route's and owners'
}

type dayRun struct {
	*rig
	m       []dayMatter
	ev      map[string]dayEvent
	tally   dayTally
	pending []ownerReply
	seen    int // r.given read up to
	routed  int // r.routed read up to
	kills   func(at string) bool
	opRead  map[string]bool
	gotIDs  map[string]bool
}

type ownerReply struct {
	at    time.Time
	event string
	who   string
	ask   bool
}

func newDay(t *testing.T, one bool, kills func(string) bool) *dayRun {
	r := newRig(t)
	r.one = one
	d := &dayRun{rig: r, m: dayMatters(), ev: map[string]dayEvent{}, kills: kills, opRead: map[string]bool{}, gotIDs: map[string]bool{}}
	d.tally = dayTally{acted: map[int]map[string]bool{}, actors: map[string]int{}, answers: map[string]int{}, routeRuns: map[string]int{}}
	d.restartDesk()
	for i := range d.m {
		p, err := r.rec.Create(t.Context(), work.Event{ID: fmt.Sprintf("seed%d", i), Title: d.m[i].name, What: "message",
			Refs: []work.Ref{work.PRRef("acme/day", i+1)}, Arrival: work.Arrival{Chats: []string{work.ChatKey("conv:gchat:x")}}, At: r.clock.Now()}, nil)
		if err != nil {
			t.Fatal(err)
		}
		d.m[i].item = p.Item
		if o := d.m[i].owner; o.Kind != "" {
			got, err := r.rec.Claim(t.Context(), work.Claim{Item: p.Item.ID, By: o})
			if err != nil || !got.Won {
				t.Fatal(got, err)
			}
			d.m[i].item = got.Item
		}
		if d.m[i].noWay {
			r.fail[named(d.m[i].item.Owner)] = ErrNoWay
		}
	}
	return d
}

func (d *dayRun) restartDesk() {
	d.Desk = New(d.rec, d.st, Options{Hands: d.rig, Now: d.clock.Now, OneActor: d.one, kill: d.kills})
}

// try runs a step until it gets through without a crash; a crash starts a
// new desk on what is stored, as a restarted daemon would.
func (d *dayRun) try(step func() error) {
	for range 1000 {
		killed := false
		kill := d.kills
		d.Desk.o.kill = func(at string) bool {
			if kill != nil && kill(at) {
				killed = true
				return true
			}
			return false
		}
		err := step()
		if !killed && !errors.Is(err, errKilled) {
			return
		}
		d.restartDesk()
	}
	d.t.Fatal("a step never got through")
}

// routeTurn is today's route acting on an event: it answers when asked.
func (d *dayRun) routeTurn(e dayEvent, why string) {
	d.tally.routeRuns[e.id]++
	if d.tally.routeRuns[e.id] > 1 {
		return // the router opens one turn per event: a second is a redelivery
	}
	d.tally.turns++
	d.tally.actors[e.id]++
	d.actedOn(e, "today's route")
	if e.ask {
		var ok bool
		d.try(func() error {
			ok, _, _, _ = d.Speak(context.Background(), e.id, WhoRoute+"#route:"+e.id, "")
			return nil
		})
		if ok {
			d.tally.answers[e.id]++
		}
	}
	if strings.Contains(why, "could not be reached") || e.urgent {
		d.tally.operator++ // it names the owner who could not be reached, or pages
	}
}

func (d *dayRun) actedOn(e dayEvent, who string) {
	if d.tally.acted[e.matter] == nil {
		d.tally.acted[e.matter] = map[string]bool{}
	}
	d.tally.acted[e.matter][who] = true
}

// arrive is what the reader and the router do with one event.
func (d *dayRun) arrive(e dayEvent) {
	m := d.m[e.matter]
	a := Arrival{Event: "w-" + e.id, Log: e.id, Item: m.item.ID, What: e.source + " message", Person: e.ask, Urgent: e.urgent,
		Handler: work.Actor{Kind: work.Orchestrator, Session: e.id}, Chat: "conv:" + e.source + ":c", From: "someone at " + e.source}
	d.try(func() error { d.Arrived(context.Background(), a); return nil })
	var v Verdict
	d.try(func() error {
		if v = d.Turn(context.Background(), e.id); v == Undecided {
			v = d.Claim(context.Background(), m.item.ID, e.id, e.id, "nobody decided")
		}
		return nil
	})
	if v == Acts {
		d.routeTurn(e, "")
	}
}

// step lets time pass: the desk's tick, the owners' replies, the route's
// late turns.
func (d *dayRun) step(by time.Duration) {
	d.clock.Add(by)
	d.try(func() error { return d.Tick(context.Background()) })
	for ; d.seen < len(d.given); d.seen++ {
		g := d.given[d.seen]
		if g.m.Kind != Event && g.m.Kind != Late {
			continue
		}
		if d.gotIDs[g.m.ID] {
			continue // the same delivery again, after a crash: an owner knows it by its id
		}
		d.gotIDs[g.m.ID] = true
		d.tally.turns++ // the owner reads it
		e, ok := d.ev[g.m.Log]
		if !ok || g.m.Kind == Late || g.m.Info {
			continue
		}
		mt := d.m[e.matter]
		if mt.delay == 0 {
			mt.delay = time.Minute
		}
		d.pending = append(d.pending, ownerReply{at: d.clock.Now().Add(mt.delay), event: e.id, who: g.to, ask: e.ask})
	}
	// The operator reads what waits for their prompt; they hold the matter,
	// so what asks nothing is theirs alone. A question still gets an answer
	// in time, from today's route.
	var ms []Message
	d.try(func() (err error) { ms, err = d.ForPrompt(context.Background(), 100); return err })
	for _, m := range ms {
		if e, ok := d.ev[m.Log]; ok && m.Kind == Event && !m.Info && !e.ask && !d.opRead[e.id] {
			d.opRead[e.id] = true
			d.tally.operator++
			d.tally.actors[e.id]++
			d.actedOn(e, "the operator")
		}
		d.try(func() error { return d.Confirm(context.Background(), m.ID) })
	}
	for ; d.routed < len(d.rig.routed); d.routed++ {
		ev, why, _ := strings.Cut(d.rig.routed[d.routed], ": ")
		d.routeTurn(d.ev[ev], why)
	}
	var later []ownerReply
	for _, p := range d.pending {
		if d.clock.Now().Before(p.at) {
			later = append(later, p)
			continue
		}
		e := d.ev[p.event]
		var acts bool
		d.try(func() error { acts = d.Turn(context.Background(), p.event) == Silent; return nil })
		if !acts && d.one {
			continue // today's route has it: the owner was told, and does nothing
		}
		d.tally.actors[p.event]++
		d.actedOn(e, p.who)
		if p.ask {
			var ok bool
			d.try(func() error {
				ok, _, _, _ = d.Speak(context.Background(), p.event, WhoOwner+"#owner:"+p.event, "")
				return nil
			})
			if ok {
				d.tally.answers[p.event]++
			}
		}
	}
	d.pending = later
}

func (d *dayRun) run(events []dayEvent) {
	start := d.clock.Now()
	for _, e := range events {
		d.ev[e.id] = e
	}
	for _, e := range events {
		for d.clock.Now().Before(start.Add(e.at)) {
			d.step(time.Minute)
		}
		d.arrive(e)
	}
	for range 180 { // the evening: everything due comes due
		d.step(time.Minute)
	}
}

// check is what must hold of every day: no event without an actor, none with
// two, and one answer to each question.
func (d *dayRun) check(t *testing.T, events []dayEvent) (lost, doubled, wrongAnswers int) {
	for _, e := range events {
		n := d.tally.actors[e.id]
		if n == 0 {
			lost++
			t.Errorf("%s (%s, %s): nobody acted", e.id, e.source, d.m[e.matter].name)
		}
		if n > 1 {
			doubled++
			t.Logf("%s (%s, ask %v, %s): %d acted: %v; row %+v", e.id, e.source, e.ask, d.m[e.matter].name, n, d.tally.acted[e.matter], d.rowOf(e.id))
		}
		if e.ask && d.tally.answers[e.id] != 1 {
			wrongAnswers++
		}
	}
	return
}

func (d *dayRun) report(t *testing.T, label string, events []dayEvent) {
	lost, doubled, wrong := d.check(t, events)
	asked := 0
	for _, e := range events {
		if e.ask {
			asked++
		}
	}
	t.Logf("%s: %d events, %d questions; lost %d, doubled %d, questions without exactly one answer %d; operator messages %d; turns %d",
		label, len(events), asked, lost, doubled, wrong, d.tally.operator, d.tally.turns)
	for i, m := range d.m {
		var who []string
		for w := range d.tally.acted[i] {
			who = append(who, w)
		}
		sort.Strings(who)
		t.Logf("  %-22s owner %-16s acted: %s", m.name, named(m.item.Owner), strings.Join(who, ", "))
	}
}

// With one actor, every event of the day has exactly one actor and every
// question one answer; as it was (claims on, one actor off), news reaches
// both the owner and today's route.
func TestASimulatedDay(t *testing.T) {
	events := dayEvents(240, 1, len(dayMatters()))
	t.Run("one actor", func(t *testing.T) {
		d := newDay(t, true, nil)
		d.run(events)
		d.report(t, "claims on, one actor", events)
		if _, doubled, wrong := d.check(t, events); doubled != 0 || wrong != 0 {
			t.Errorf("doubled %d, questions without one answer %d", doubled, wrong)
		}
		for i, m := range d.m {
			// An owner outside the send funnel (a task, a fleet session) gets
			// questions as news, and today's route answers them: two may act on
			// a matter, never on one event.
			if n := len(d.tally.acted[i]); n > 1 && m.owner.Kind == work.Orchestrator && !m.noWay && m.delay < 30*time.Minute {
				t.Errorf("%s: %d sessions acted", m.name, n)
			}
		}
	})
	t.Run("as it was", func(t *testing.T) {
		d := newDay(t, false, nil)
		d.run(events)
		d.report(t, "claims on, one actor off", events)
		if _, doubled, _ := d.check(t, events); doubled == 0 {
			t.Error("as it was, nothing was done twice: the day does not show what one actor changes")
		}
		if rows, err := d.st.KVList(actorGroup); err != nil || len(rows) != 0 {
			t.Errorf("one actor off wrote %d rows: %v", len(rows), err)
		}
	})
}

// A crash at every write of a shorter day, one at a time: each ends with one
// actor per event and one answer per question.
func TestADayWithACrashAtEveryWrite(t *testing.T) {
	events := dayEvents(40, 2, len(dayMatters()))
	count := newDay(t, true, nil)
	writes := 0
	count.kills = func(string) bool { writes++; return false }
	count.restartDesk()
	count.run(events)
	if writes < 40 {
		t.Fatalf("only %d writes", writes)
	}
	// Each crash is a day of its own, with its own store and clock: they run
	// side by side.
	t.Run("crashes", func(t *testing.T) {
		for n := 1; n <= writes; n++ {
			t.Run(fmt.Sprint(n), func(t *testing.T) {
				t.Parallel()
				at := 0
				var where string
				d := newDay(t, true, func(label string) bool {
					at++
					if at == n {
						where = label
						return true
					}
					return false
				})
				d.run(events)
				if lost, doubled, wrong := d.check(t, events); lost+doubled+wrong > 0 {
					t.Fatalf("crash at write %d (%s): lost %d, doubled %d, questions without one answer %d", n, where, lost, doubled, wrong)
				}
			})
		}
	})
	t.Logf("%d crashes, one at each write: every day ended with one actor per event and one answer per question", writes)
}

func (d *dayRun) rowOf(event string) ActorRow {
	r, _ := d.Who(event)
	return r
}
