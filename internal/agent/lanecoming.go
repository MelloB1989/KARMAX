package agent

import (
	"slices"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
)

// A message that is here, and still being put on its item. Its chat's turn
// waits for it, or the same person gets one answer more than they need. Never
// longer than the quiet time from when it came, nor than the placing takes.

// Coming announces an event the agent may be sent once it is known who acts on
// it. The returned func says that this is decided; call it after Send.
//
// One announced before the agent has started, as the messages the router left
// unread are, is kept until it starts, and its lanes take it over then.
func (a *Agent) Coming(e bus.Event) (decided func()) {
	l := a.laneSet()
	if l == nil {
		if chatOf(e) == "" || runsAlone(e) {
			return func() {}
		}
		if c, ok := a.comeEarly(e); ok {
			return c.decided
		}
		l = a.laneSet() // it started meanwhile
	}
	if l == nil || l.cfg.Quiet < time.Millisecond || chatOf(e) == "" || runsAlone(e) {
		return func() {}
	}
	return l.come(l.newWaiting(e, l.clock.Now()))
}

// come puts an announced event among those coming, until decided.
func (l *lanes) come(w *waiting) (decided func()) {
	l.mu.Lock()
	l.coming = append(l.coming, w)
	l.mu.Unlock()
	return func() {
		l.mu.Lock()
		l.coming = slices.DeleteFunc(l.coming, func(c *waiting) bool { return c == w })
		l.mu.Unlock()
		l.pump()
	}
}

// comingEarly are the events announced before the agent's lanes were open.
type comingEarly struct {
	mu   sync.Mutex
	list []*earlyOne
}

// earlyOne is an event announced early: decided before the lanes open, or
// decided there once they took it over.
type earlyOne struct {
	evt     bus.Event
	over    bool   // decided before the lanes took it over
	decide  func() // the lanes' own, once they took it over
	decided func()
}

// comeEarly keeps an event announced while the agent has no lanes, unless
// they are open by now.
func (a *Agent) comeEarly(e bus.Event) (*earlyOne, bool) {
	c := &earlyOne{evt: e}
	c.decided = func() {
		a.early.mu.Lock()
		decide := c.decide
		if decide == nil {
			c.over = true
			a.early.list = slices.DeleteFunc(a.early.list, func(o *earlyOne) bool { return o == c })
		}
		a.early.mu.Unlock()
		if decide != nil {
			decide()
		}
	}
	a.early.mu.Lock()
	defer a.early.mu.Unlock()
	if a.laneSet() != nil {
		return nil, false // takeEarly has run, or is waiting for this lock
	}
	a.early.list = append(a.early.list, c)
	return c, true
}

// takeEarly gives the lanes just opened the events announced before. Called
// by Start once they are in place, not under mu.
func (a *Agent) takeEarly() {
	l := a.laneSet()
	a.early.mu.Lock()
	defer a.early.mu.Unlock()
	list := a.early.list
	a.early.list = nil
	for _, c := range list {
		if c.over {
			continue
		}
		if l == nil || l.cfg.Quiet < time.Millisecond {
			c.decide = func() {} // nothing waits for it here
			continue
		}
		// Dated now: the agent could not see it before, and the others it
		// is handed at its start are dated by then.
		c.decide = l.come(l.newWaiting(c.evt, l.clock.Now()))
	}
}

// moreComing is until when a lane's turn waits for the next message of the
// same chat and party, or zero when none is on its way. Held under mu.
//
// While events are put on their items (KARMAX_WORK=on), placing one may take
// longer than the quiet time, and the next is placed only after it. Then the
// turn waits for each message still being screened or placed that came within
// the quiet time of the one before it, by when it came, and starts once the
// last of them is placed; due bounds the wait by MaxWait from the first. Not
// for what is urgent, which waits as it always did.
func (l *lanes) moreComing(q *laneQueue, ready []*waiting) (until time.Time) {
	head := ready[0]
	if l.cfg.Quiet < time.Millisecond || chatOf(head.evt) == "" || head.solo() || head.part != nil {
		return until
	}
	placing := l.placing(q)
	next := l.coming
	if len(ready) < len(q.events) {
		w := q.events[len(ready)]
		if w.screened {
			return until // a turn of its own, and what comes is behind it
		}
		next = []*waiting{w}
		if placing {
			next = append(slices.Clone(q.events[len(ready):]), l.coming...)
		}
	}
	if placing && head.operator {
		// The operator's own messages are not placed before their turn
		// (workActs): one still announced is behind other people's in the
		// router, which the operator does not wait for longer than the
		// quiet time. Those here and being placed it waits for as before.
		queued := next[:0:0]
		for _, w := range next {
			if !slices.Contains(l.coming, w) {
				queued = append(queued, w)
			}
		}
		if l.burst(q, ready, queued) {
			return head.at.Add(l.cfg.MaxWait)
		}
		placing = false
	}
	if placing {
		if l.burst(q, ready, next) {
			until = head.at.Add(l.cfg.MaxWait)
		}
		return until
	}
	for _, w := range next {
		if w.lane != q.key || w.party != head.party {
			continue
		}
		if at := w.at.Add(l.cfg.Quiet); at.After(until) {
			until = at
		}
	}
	return until
}

// placing reports a lane whose turn waits for messages being placed: events
// are put on items, and nothing in the lane is urgent. Held under mu.
func (l *lanes) placing(q *laneQueue) bool {
	if !l.a.places.Load() {
		return false
	}
	for _, w := range q.events {
		if w.urgent {
			return false
		}
	}
	return true
}

// burst reports whether a message of the turn's party is still being screened
// or placed that came within the quiet time of the last before it. Held under mu.
func (l *lanes) burst(q *laneQueue, ready, next []*waiting) bool {
	head := ready[0]
	last := head.at
	for _, w := range ready {
		last = later(last, w.at)
	}
	var on []*waiting
	for _, w := range next {
		// One that came long before the head is no part of its burst: its
		// router or a hold keeps it, and the turn does not wait on that.
		if w.lane == q.key && w.party == head.party && !w.screened && !slices.Contains(ready, w) &&
			(l.known[w.id] == nil || l.known[w.id] == w) && !w.at.Before(head.at.Add(-l.cfg.Quiet)) {
			on = append(on, w)
		}
	}
	if len(on) == 0 {
		return false
	}
	first := slices.MinFunc(on, func(a, b *waiting) int { return a.at.Compare(b.at) })
	return !first.urgent && !first.at.After(last.Add(l.cfg.Quiet))
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// cameAt dates an event that was announced by when it came, not when it was
// sent, while events are put on items: placing those before it took that long.
// Held under mu.
func (l *lanes) cameAt(w *waiting) {
	if !l.a.places.Load() {
		return
	}
	for _, c := range l.coming {
		if c.id == w.id && c.at.Before(w.at) {
			w.at = c.at
		}
	}
}
