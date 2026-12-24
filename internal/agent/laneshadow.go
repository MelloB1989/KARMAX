package agent

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// The shadow: what lanes would do, written down and not done.
//
// With KARMAX_COALESCE_SHADOW set and KARMAX_COALESCE not, events are handled
// exactly as they are without lanes. Beside that it is noted when each arrived,
// what the screener said and how long its turn took. When things have been
// quiet for a while, the lanes' own code is run over those notes on a clock of
// its own, and what it would have started, when, and with which events in one
// turn goes to the lane_shadow table. Nothing is asked of a model, nothing is
// sent, and no event is stored, held or moved.

const (
	shadowKept     = 2000           // events noted before the finished ones are worked out, quiet or not
	shadowPatience = time.Hour      // how long finished events wait for one that is not
	shadowStep     = 24 * time.Hour // the longest one stretch is followed, and an event is waited for
)

// LaneShadowFromEnv reads KARMAX_COALESCE_SHADOW: the KARMAX_COALESCE to try
// out, or unset for none (nil).
func LaneShadowFromEnv() (*LaneConfig, error) {
	return laneConfig("KARMAX_COALESCE_SHADOW")
}

func laneConfig(name string) (*LaneConfig, error) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return nil, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if d < 0 {
		return nil, fmt.Errorf("%s: %s is negative", name, raw)
	}
	cfg := &LaneConfig{Quiet: d, MaxWait: max(laneMaxWait, d)}
	if cfg.MostInLane, err = laneBound("KARMAX_COALESCE_MAX_LANE"); err != nil {
		return nil, err
	}
	if cfg.MostInAll, err = laneBound("KARMAX_COALESCE_MAX"); err != nil {
		return nil, err
	}
	return cfg, nil
}

// shadowNote is one event as it really went.
type shadowNote struct {
	evt     bus.Event // with the screener's verdict once there is one
	arrived time.Time
	taken   time.Time // from its mailbox, to be screened
	began   time.Time // screened, and on to its turn
	ended   time.Time
	turn    bool // it was worth a turn
}

// laneShadow keeps the notes. A nil one does nothing.
type laneShadow struct {
	a     *Agent
	cfg   LaneConfig
	clock laneClock

	mu    sync.Mutex
	notes map[string]*shadowNote
	armed bool
	wg    sync.WaitGroup
}

// openShadow is the shadow the environment asks for, or nil: also when real
// lanes run. Held under a.mu.
func (a *Agent) openShadow() *laneShadow {
	cfg, err := LaneShadowFromEnv()
	if err != nil {
		a.log.Error("there is no shadow of lanes", zap.Error(err))
	}
	if cfg == nil || a.store == nil {
		return nil
	}
	if a.lanes != nil {
		a.log.Warn("KARMAX_COALESCE is set, so its shadow is not")
		return nil
	}
	clock := laneClock(wallClock{})
	if a.laneDeps.clock != nil {
		clock = a.laneDeps.clock
	}
	return &laneShadow{a: a, cfg: *cfg, clock: clock, notes: map[string]*shadowNote{}}
}

func (a *Agent) laneShadow() *laneShadow {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.shadow
}

func (s *laneShadow) arrived(e bus.Event) {
	if s == nil || e.ID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.notes[e.ID] != nil {
		return
	}
	s.notes[e.ID] = &shadowNote{evt: e, arrived: s.clock.Now()}
}

// refused forgets an event the agent did not take.
func (s *laneShadow) refused(e bus.Event) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if n := s.notes[e.ID]; n != nil && n.taken.IsZero() {
		delete(s.notes, e.ID)
	}
}

func (s *laneShadow) taken(e bus.Event) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if n := s.notes[e.ID]; n != nil && n.taken.IsZero() {
		n.taken = s.clock.Now()
	}
}

func (s *laneShadow) judged(e bus.Event, turn bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if n := s.notes[e.ID]; n != nil && n.began.IsZero() {
		n.evt, n.turn, n.began = e, turn && !s.a.leftToLoops(e), s.clock.Now()
	}
}

func (s *laneShadow) over(e bus.Event) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	n := s.notes[e.ID]
	if n == nil || !n.ended.IsZero() {
		return
	}
	if n.ended = s.clock.Now(); n.began.IsZero() {
		n.taken, n.began = n.ended, n.ended
	}
	s.arm(s.quiet())
}

// quiet is how long after an event has ended nothing more can join it.
func (s *laneShadow) quiet() time.Duration { return s.cfg.MaxWait + time.Second }

// arm has the notes looked at after a while. Held under mu.
func (s *laneShadow) arm(after time.Duration) {
	if !s.armed {
		s.armed = true
		s.clock.AfterFunc(after, s.workOut)
	}
}

// workOut runs the lanes over what is finished, once nothing more could join
// it, and writes down what they did.
func (s *laneShadow) workOut() {
	s.mu.Lock()
	s.armed = false
	now, open := s.clock.Now(), 0
	var first, last time.Time // of the ends
	for id, n := range s.notes {
		switch {
		case !n.ended.IsZero():
			if first.IsZero() || n.ended.Before(first) {
				first = n.ended
			}
			if n.ended.After(last) {
				last = n.ended
			}
		case now.Sub(n.arrived) >= shadowStep:
			delete(s.notes, id) // it went with its mailbox
		default:
			open++
		}
	}
	if len(s.notes) < shadowKept && (now.Sub(last) < s.quiet() || (open > 0 && now.Sub(first) < shadowPatience)) {
		if !last.IsZero() {
			s.arm(s.quiet())
		}
		s.mu.Unlock()
		return
	}
	var notes []*shadowNote
	for id, n := range s.notes {
		if !n.ended.IsZero() {
			notes = append(notes, n)
			delete(s.notes, id)
		}
	}
	s.wg.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.wg.Done()
		defer func() {
			if r := recover(); r != nil {
				s.a.log.Error("the shadow of lanes failed", zap.Any("panic", r))
			}
		}()
		rows := shadowLanes(s.a, s.cfg, notes)
		if len(rows) == 0 {
			return
		}
		turns, joined, held, longest := map[string]bool{}, 0, 0, time.Duration(0)
		for _, r := range rows {
			if turns[r.Turn] {
				joined++
			}
			turns[r.Turn] = true
			if d := r.WouldStart.Sub(r.RanAt); d > 0 {
				held++
				longest = max(longest, d)
			}
		}
		s.a.log.Info("lanes would have", zap.Int("events", len(rows)), zap.Int("turns", len(turns)), zap.Int("joined", joined),
			zap.Int("held_back", held), zap.Duration("longest", longest))
		if err := s.a.store.AddLaneShadow(rows, time.Now().Add(-laneKeep)); err != nil {
			s.a.log.Warn("could not write down what lanes would have done", zap.Error(err))
		}
	}()
}

// shadowClock is time as the notes have it.
type shadowClock struct {
	now   time.Time
	calls []*shadowCall
}

type shadowCall struct {
	at time.Time
	f  func()
}

func (c *shadowClock) Now() time.Time { return c.now }
func (c *shadowClock) AfterFunc(d time.Duration, f func()) func() {
	call := &shadowCall{at: c.now.Add(d), f: f}
	c.calls = append(c.calls, call)
	return func() { call.f = nil }
}

// run makes every call in order of time, as long as there are any.
func (c *shadowClock) run(until time.Time) {
	for len(c.calls) > 0 {
		sort.SliceStable(c.calls, func(i, j int) bool { return c.calls[i].at.Before(c.calls[j].at) })
		next := c.calls[0]
		c.calls = c.calls[1:]
		if next.at.After(until) {
			return
		}
		if next.at.After(c.now) {
			c.now = next.at
		}
		if next.f != nil {
			next.f()
		}
	}
}

// shadowLanes runs the lanes over events as they went, and returns what became
// of those a turn was for. A turn of the lanes takes as long as the longest of
// its events' own turns did, not counting what those waited for the session.
func shadowLanes(a *Agent, cfg LaneConfig, notes []*shadowNote) []store.LaneShadow {
	// Who had the session first is who ended first; on a tie, who began first.
	// The notes come from a map, so without the second key a turn that held the
	// session could come after the one that waited for it, and take no time.
	sort.SliceStable(notes, func(i, j int) bool {
		if !notes[i].ended.Equal(notes[j].ended) {
			return notes[i].ended.Before(notes[j].ended)
		}
		return notes[i].began.Before(notes[j].began)
	})
	began, took := map[string]time.Time{}, map[string]time.Duration{}
	var free time.Time // when the session was last let go
	for _, n := range notes {
		if !n.turn {
			continue
		}
		from := n.began
		if a.needsSession([]*waiting{{evt: n.evt}}) {
			if free.After(from) {
				from = free
			}
			free = n.ended
		}
		began[n.evt.ID], took[n.evt.ID] = from, n.ended.Sub(from)
	}
	sort.SliceStable(notes, func(i, j int) bool { return notes[i].arrived.Before(notes[j].arrived) })
	if len(notes) == 0 {
		return nil
	}

	clock := &shadowClock{now: notes[0].arrived}
	l := newLanes(a.runCtx(), a, cfg, nil, clock)
	l.shadow, l.leased = true, true
	var rows []store.LaneShadow
	real := map[string]*shadowNote{}
	l.start = func(b *turnBatch) { // under l.mu
		id, long := uuid.New().String(), time.Duration(0)
		for _, w := range b.events {
			n := real[w.evt.ID]
			long = max(long, took[w.evt.ID])
			rows = append(rows, store.LaneShadow{EventID: w.evt.ID, AgentID: a.def.ID, Lane: w.lane, Turn: id,
				Size: len(b.events), Arrived: n.arrived, RanAt: began[w.evt.ID], Ran: took[w.evt.ID], WouldStart: clock.now})
		}
		clock.AfterFunc(long, func() {
			l.mu.Lock()
			for _, q := range b.lanes {
				q.running = false
				l.drop(q)
			}
			l.mu.Unlock()
			l.letGo(b)
			l.pump()
		})
	}
	for i, n := range notes {
		real[n.evt.ID] = n
		var w *waiting
		clock.calls = append(clock.calls, &shadowCall{at: n.arrived, f: func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			w = l.newWaiting(n.evt, n.arrived)
			w.pos = int64(i)
			q := l.queues[w.lane]
			if q == nil {
				q = &laneQueue{key: w.lane}
				l.queues[w.lane] = q
			}
			q.insert(w)
		}}, &shadowCall{at: n.arrived.Add(n.began.Sub(n.taken)), f: func() { // lanes screen on arrival
			l.mu.Lock()
			w.urgent = turnIsUrgent(n.evt, a.operatingPolicy())
			w.size, w.screened = promptSize(n.evt), true
			if q := l.queues[w.lane]; !n.turn {
				q.events = without(q.events, w)
				l.drop(q)
			}
			l.mu.Unlock()
			l.pump()
		}})
	}
	clock.run(notes[0].arrived.Add(shadowStep))
	return rows
}
