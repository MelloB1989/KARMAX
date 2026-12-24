package workclaim

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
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
// reaches a chat is counted there. Two processes share one database and take
// turns; each sweeps on its own minute beat, and, where the mode says so, at
// the earliest promise it knows is due (Desk.Next).

type day2Matter struct {
	name  string
	kind  string     // healthy, slow, dead or nobody: how its people's waits are grouped
	owner work.Actor // Kind "": nobody
	dead  bool
	// begin is how long the owner takes to take a question up once given,
	// work how long it then works before it answers; each a range. With
	// lateBegin, that share of questions waits beginLate instead: the owner
	// is in a long round of something else.
	begin, work, beginLate [2]time.Duration
	lateBegin              float64
	item                   work.Item
}

type day2Event struct {
	key, matter, source, chat string
	ask, urgent               bool
	at                        time.Time
}

type day2Send struct {
	who string
	at  time.Time
}

// day2Job is what an owner does with a question it was given.
type day2Job struct {
	matter        *day2Matter
	at, begun, by time.Time // given, taken up, answered
}

// day2Mode is one way the desk is set up.
type day2Mode struct {
	name       string
	one        bool          // Options.OneActor, with the check at the wire
	uptake     bool          // Options.Uptake from the owners' state, with the begin wait
	atDue      bool          // each process also sweeps at Desk.Next, not only on its beat
	answerWait time.Duration // Options.AnswerWait; zero: 10 minutes
	noWire     bool          // no owner answers through the send: today's route has every question
}

var (
	day2Before = day2Mode{name: "claims on, one actor off"}
	day2Was    = day2Mode{name: "4de8e9c2", one: true}
	day2Now    = day2Mode{name: "now", one: true, uptake: true, atDue: true}
	// The trade: what the aim costs, without doubles.
	day2Short = day2Mode{name: "now, answer wait 2m", one: true, uptake: true, atDue: true, answerWait: 2 * time.Minute}
	day2Route = day2Mode{name: "now, every question to today's route", one: true, uptake: true, atDue: true, noWire: true}
)

type day2Wait struct{ median, p95, worst time.Duration }

func (w day2Wait) String() string {
	return fmt.Sprintf("%s/%s/%s", short(w.median), short(w.p95), short(w.worst))
}

func short(d time.Duration) string { return fmt.Sprintf("%.1fm", d.Minutes()) }

type day2Result struct {
	events, questions, lost, doubled int
	perQuestion                      map[int]int
	waits                            map[string]day2Wait // by the kind of owner
	worstEvent                       string
	turns                            map[string]int // by cause
	blocked                          int            // answers the funnel held back
	kills                            int
}

func (r day2Result) total() int {
	n := 0
	for _, v := range r.turns {
		n += v
	}
	return n
}

func (r day2Result) String() string {
	var dist, waits, turns []string
	for k, v := range r.perQuestion {
		dist = append(dist, fmt.Sprintf("%d answers: %d", k, v))
	}
	sort.Strings(dist)
	for _, k := range []string{"healthy", "slow", "dead", "nobody"} {
		waits = append(waits, k+" "+r.waits[k].String())
	}
	for _, k := range slices.Sorted(mapKeys(r.turns)) {
		turns = append(turns, fmt.Sprintf("%s %d", k, r.turns[k]))
	}
	return fmt.Sprintf("%d events, %d questions; lost %d, doubled %d; per question [%s]; waits median/p95/worst: %s (worst %s); turns %d (%s); held at the wire %d",
		r.events, r.questions, r.lost, r.doubled, strings.Join(dist, ", "), strings.Join(waits, ", "), r.worstEvent, r.total(), strings.Join(turns, ", "), r.blocked)
}

func mapKeys(m map[string]int) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

type day2 struct {
	t        *testing.T
	r        *rig
	mode     day2Mode
	desks    [2]*Desk
	beat     [2]time.Time // each process's last minute beat
	swept    [2]time.Time // and its last sweep
	rnd      *rand.Rand // arrivals; what an owner does comes from its own (owners), the same in every mode
	seed     uint64
	matters  []*day2Matter
	events   map[string]*day2Event
	sent     map[string][]day2Send
	due      []day2Action
	jobs     map[string]*day2Job // by delivery id
	seenGive int
	seenRout int
	turns    map[string]int
	blocked  int
	// kills crashes a process at a write; both start again on what is stored.
	kills  func(at string) bool
	killed bool
	nKills int
}

type day2Action struct {
	at  time.Time
	who string // WhoOwner | WhoRoute
	key string
}

func (d *day2) now() time.Time { return d.r.clock.Now() }

func newDay2(t *testing.T, seed uint64, mode day2Mode, kills func(string) bool) *day2 {
	r := rigOn(t, filepath.Join(t.TempDir(), "w.db"))
	r.one = mode.one
	r.wire = func(o work.Owner) bool { return o.Kind == work.Task && !mode.noWire } // tasks answer through KARMAX's send; the fleet does not
	d := &day2{t: t, r: r, mode: mode, seed: seed, rnd: rand.New(rand.NewPCG(seed, seed^0x5eed)), kills: kills,
		events: map[string]*day2Event{}, sent: map[string][]day2Send{}, jobs: map[string]*day2Job{}, turns: map[string]int{}}
	s := time.Second
	m := time.Minute
	d.matters = []*day2Matter{
		{name: "slow task", kind: "slow", owner: work.Actor{Kind: work.Task, Session: "t1"},
			begin: [2]time.Duration{0, 20 * s}, work: [2]time.Duration{6 * m, 14 * m}, lateBegin: 0.5, beginLate: [2]time.Duration{2 * m, 8 * m}},
		{name: "dead task", kind: "dead", owner: work.Actor{Kind: work.Task, Session: "t2"}, dead: true},
		{name: "quick task", kind: "healthy", owner: work.Actor{Kind: work.Task, Session: "t3"},
			begin: [2]time.Duration{0, 20 * s}, work: [2]time.Duration{2 * m, 4 * m}},
		{name: "fleet task", kind: "healthy", owner: work.Actor{Kind: work.Fleet, Session: "f1"},
			begin: [2]time.Duration{0, 20 * s}, work: [2]time.Duration{3 * m, 5 * m}},
		{name: "held by the operator", kind: "healthy", owner: work.Actor{Kind: work.Task, Session: "t4"},
			begin: [2]time.Duration{0, 20 * s}, work: [2]time.Duration{3 * m, 5 * m}},
		{name: "nobody's", kind: "nobody", owner: work.Actor{}},
		{name: "nobody's too", kind: "nobody", owner: work.Actor{}},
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
	d.beat = [2]time.Time{d.now(), d.now().Add(30 * time.Second)} // the two beats are not in step
	return d
}

func between(rnd *rand.Rand, r [2]time.Duration) time.Duration {
	if r[1] <= r[0] {
		return r[0]
	}
	return r[0] + time.Duration(rnd.Int64N(int64(r[1]-r[0])))
}

// owners is what an owner does with one event's message, drawn the same in
// every mode.
func (d *day2) owners(log string, kind MessageKind) *rand.Rand {
	h := fnv.New64a()
	h.Write([]byte(log + "/" + string(kind)))
	return rand.New(rand.NewPCG(d.seed, h.Sum64()))
}

// uptake is what the owners' own state says (Options.Uptake).
func (d *day2) uptake(_ context.Context, it work.Item, delivery string, _ time.Time) Uptake {
	var m *day2Matter
	for _, x := range d.matters {
		if x.item.ID == it.ID && named(work.Owner{Kind: x.owner.Kind, Sessions: []string{x.owner.Session}}) == named(it.Owner) {
			m = x
		}
	}
	switch {
	case m == nil:
		return NotKnown
	case m.dead:
		return Gone
	}
	j := d.jobs[delivery]
	switch {
	case j == nil, d.now().Before(j.begun):
		return NotBegun
	case d.now().Before(j.by):
		return Working
	}
	return NotBegun // its turn ended
}

// restart is both processes starting again on the shared database.
func (d *day2) restart() {
	o := Options{Hands: d.r, Now: d.r.clock.Now, OneActor: d.mode.one, AtTheWire: d.r.wire, AnswerWait: d.mode.answerWait, BeginWait: -1,
		kill: func(at string) bool {
			if d.kills != nil && d.kills(at) {
				d.killed = true
				return true
			}
			return false
		}}
	if d.mode.uptake {
		o.Uptake, o.BeginWait = d.uptake, 0
	}
	for i := range d.desks {
		d.desks[i] = New(d.r.rec, d.r.st, o)
	}
	d.r.Desk = d.desks[0]
	if d.mode.one {
		desk := d.desks[0]
		comms.SetAnswerCheck(func(ctx context.Context, event, who, text string) (bool, string, string, error) {
			return desk.Speak(ctx, event, who, text)
		})
	} else {
		comms.SetAnswerCheck(nil)
	}
}

// try runs a step until it gets through without a crash; a crash starts both
// processes again on what is stored.
func (d *day2) try(step func() error) error {
	for range 1000 {
		d.killed = false
		err := step()
		if !d.killed && !errors.Is(err, errKilled) {
			return err
		}
		d.nKills++
		d.restart()
	}
	d.t.Fatal("a step never got through")
	return nil
}

// send is an answer through the funnel every channel and tool goes through.
func (d *day2) send(who, key string) {
	e := d.events[key]
	err := d.try(func() error {
		role, turn, _ := strings.Cut(who, "#")
		ctx := comms.AnsweringIn(comms.AnsweringFor(context.Background(), role, key), turn)
		return comms.Guarded(ctx, comms.Outgoing{Service: "sim", Target: e.chat, Text: who + " answers " + key}, func(context.Context) error {
			d.sent[key] = append(d.sent[key], day2Send{who, d.now()})
			return nil
		})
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
	desk := i % 2 // the two processes take turns reading the log
	it, _ := d.r.rec.Get(context.Background(), m.item.ID)
	var dec Decision
	d.try(func() error {
		dec = d.desks[desk].Arrived(context.Background(), Arrival{Event: "w-" + e.key, Log: e.key, Item: it.ID, What: src + " message",
			Handler: main_, Person: e.ask, Urgent: e.urgent, Chat: e.chat})
		return nil
	})
	if e.source == "gchat" && e.ask {
		// The loop that answers Google Chat answers beside the router, as
		// today's route; the router leaves that chat to it (leftToLoops).
		d.turns["the gchat loop"]++
		d.later(time.Minute, WhoRoute+"#gchat", e.key)
	} else if dec.Role == Works || dec.Role == Answers {
		d.turns["today's route at arrival"]++
		if e.ask {
			d.later(time.Minute, WhoRoute+"#arrival", e.key)
		}
	}
	d.collect()
}

func (d *day2) owner(name string) *day2Matter {
	for _, m := range d.matters {
		if named(work.Owner{Kind: m.owner.Kind, Sessions: []string{m.owner.Session}}) == name {
			return m
		}
	}
	return nil
}

// collect starts the turns of what the desks gave owners and handed back to
// today's route.
func (d *day2) collect() {
	for ; d.seenGive < len(d.r.given); d.seenGive++ {
		g := d.r.given[d.seenGive]
		if d.jobs[g.m.ID] != nil {
			continue // the same delivery again, after a crash: an owner knows it by its id
		}
		m := d.owner(g.to)
		j := &day2Job{matter: m, at: d.now()}
		d.jobs[g.m.ID] = j
		if m == nil || m.dead {
			continue
		}
		rnd := d.owners(g.m.Log, g.m.Kind)
		begin := between(rnd, m.begin)
		if late := rnd.Float64(); m.lateBegin > 0 && late < m.lateBegin {
			begin = between(rnd, m.beginLate)
		}
		j.begun = j.at.Add(begin)
		j.by = j.begun.Add(between(rnd, m.work))
		switch {
		case g.m.Kind == Event && g.m.Ask && !g.m.Info && d.events[g.m.Log] != nil:
			d.turns["owner, a question"]++
			d.due = append(d.due, day2Action{at: j.by, who: WhoOwner, key: g.m.Log})
		case g.m.Kind == Event && !g.m.Info:
			d.turns["owner, news"]++
		case g.m.Kind == Late:
			d.turns["owner, told it was answered"]++
		default:
			d.turns["owner, for its information"]++
		}
	}
	for ; d.seenRout < len(d.r.routed); d.seenRout++ {
		key, _, _ := strings.Cut(d.r.routed[d.seenRout], ":")
		d.turns["today's route again"]++
		if e := d.events[key]; e != nil && e.ask {
			d.later(time.Minute, WhoRoute+"#again", key)
		}
	}
}

// nextSweep is when process i sweeps next: on its beat, or, where the mode
// says so, at the earliest promise it knows is due.
func (d *day2) nextSweep(i int) time.Time {
	at := d.beat[i].Add(time.Minute)
	if d.mode.atDue {
		if n := d.desks[i].Next(); !n.IsZero() && n.Before(at) {
			at = later(n, d.swept[i].Add(time.Second))
		}
	}
	return at
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// until lets time pass to t: what is due is done, the processes sweep when
// they would, and what they gave or handed back starts turns.
func (d *day2) until(t time.Time) {
	for {
		next := t
		for _, a := range d.due {
			if a.at.Before(next) {
				next = a.at
			}
		}
		for i := range d.desks {
			if s := d.nextSweep(i); s.Before(next) {
				next = s
			}
		}
		if next.After(d.now()) {
			d.r.clock.Add(next.Sub(d.now()))
		}
		now := d.now()
		var rest []day2Action
		var doing []day2Action
		for _, a := range d.due {
			if a.at.After(now) {
				rest = append(rest, a)
			} else {
				doing = append(doing, a)
			}
		}
		d.due = rest
		for _, a := range doing {
			d.send(a.who, a.key)
		}
		for i := range d.desks {
			if d.nextSweep(i).After(now) {
				continue
			}
			if !d.beat[i].Add(time.Minute).After(now) {
				d.beat[i] = now
			}
			d.swept[i] = now
			if err := d.try(func() error { return d.desks[i].Tick(context.Background()) }); err != nil && !errors.Is(err, errBusy) {
				d.t.Logf("tick: %v", err)
			}
		}
		d.collect()
		if !now.Before(t) && len(doing) == 0 {
			return
		}
	}
}

func (d *day2) operator(take bool) {
	m := d.matters[4]
	d.try(func() (err error) {
		if take {
			_, err = d.desks[0].Take(context.Background(), m.item.ID, "op", work.Taken)
		} else {
			_, err = d.desks[1].GiveBack(context.Background(), m.item.ID)
		}
		return err
	})
	// Given back, it is the orchestrator's (GiveBack), and stays so.
}

func runDay2(t *testing.T, seed uint64, mode day2Mode, n int, kills func(string) bool) day2Result {
	d := newDay2(t, seed, mode, kills)
	takes := map[int]bool{n / 10: true, n * 26 / 60: true, n * 46 / 60: true}
	gives := map[int]bool{n / 5: true, n * 32 / 60: true, n * 52 / 60: true}
	for i := 0; i < n; i++ {
		if takes[i] {
			d.operator(true)
		}
		if gives[i] {
			d.operator(false)
		}
		if i == n/2 {
			d.restart() // both processes stop and start again
		}
		d.arrive(i)
		d.until(d.now().Add(time.Minute + time.Duration(d.rnd.Int64N(int64(time.Minute)))))
	}
	d.until(d.now().Add(3 * time.Hour))
	res := day2Result{events: n, perQuestion: map[int]int{}, waits: map[string]day2Wait{}, turns: d.turns, blocked: d.blocked, kills: d.nKills}
	byKind := map[string][]time.Duration{}
	var worst time.Duration
	for _, k := range slices.Sorted(func(yield func(string) bool) {
		for k := range d.events {
			if !yield(k) {
				return
			}
		}
	}) {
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
		if len(s) == 0 {
			continue
		}
		w := s[0].at.Sub(e.at)
		kind := "healthy"
		for _, m := range d.matters {
			if m.name == e.matter {
				kind = m.kind
			}
		}
		byKind[kind] = append(byKind[kind], w)
		if w > worst {
			worst, res.worstEvent = w, fmt.Sprintf("%s, %s, %s", k, e.matter, e.source)
		}
	}
	for k, ws := range byKind {
		slices.Sort(ws)
		res.waits[k] = day2Wait{median: ws[len(ws)/2], p95: ws[(len(ws)*95+99)/100-1], worst: ws[len(ws)-1]}
	}
	all := []time.Duration{}
	for _, ws := range byKind {
		all = append(all, ws...)
	}
	slices.Sort(all)
	if len(all) > 0 {
		res.waits["all"] = day2Wait{median: all[len(all)/2], p95: all[(len(all)*95+99)/100-1], worst: all[len(all)-1]}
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
		for _, mode := range []day2Mode{day2Before, day2Was, day2Now, day2Short, day2Route} {
			res := runDay2(t, seed, mode, n, nil)
			t.Logf("seed %d, %s: %s", seed, mode.name, res)
			if !mode.one {
				continue
			}
			if res.lost != 0 || res.doubled != 0 || res.perQuestion[1] != res.questions {
				t.Errorf("seed %d, %s: lost %d, doubled %d", seed, mode.name, res.lost, res.doubled)
			}
			if mode.uptake && res.waits["dead"].worst > 3*time.Minute {
				t.Errorf("seed %d: a person of a dead owner waited %s", seed, res.waits["dead"].worst)
			}
		}
	}
}

// A crash at every write of a shorter day through the funnel, one at a
// time: each day still ends with one answer per question.
func TestADayThroughTheFunnelWithACrashAtEveryWrite(t *testing.T) {
	t.Cleanup(func() { comms.SetAnswerCheck(nil) })
	n := 40
	writes := 0
	runDay2(t, 1, day2Now, n, func(string) bool { writes++; return false })
	if writes < n {
		t.Fatalf("only %d writes", writes)
	}
	for k := 1; k <= writes; k++ {
		at := 0
		var where string
		res := runDay2(t, 1, day2Now, n, func(label string) bool {
			at++
			if at == k {
				where = label
				return true
			}
			return false
		})
		if res.kills != 1 || res.lost != 0 || res.doubled != 0 || res.perQuestion[1] != res.questions {
			t.Fatalf("crash at write %d (%s): %d kills, lost %d, doubled %d", k, where, res.kills, res.lost, res.doubled)
		}
	}
	t.Logf("%d crashes, one at each write of a day of %d events: every day ended with one answer per question", writes, n)
}
