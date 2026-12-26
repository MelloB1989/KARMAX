package agent

import (
	"slices"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
)

// A message that is here, and still being put on its item. Its chat's turn
// waits for it, or the same person gets one answer more than they need. Never
// longer than the quiet time from when it came, nor than the placing takes.

// Coming announces an event the agent may be sent once it is known who acts on
// it. The returned func says that this is decided; call it after Send.
func (a *Agent) Coming(e bus.Event) (decided func()) {
	l := a.laneSet()
	if l == nil || l.cfg.Quiet < time.Millisecond || chatOf(e) == "" || runsAlone(e) {
		return func() {}
	}
	// Dated by when it was sent: one the process before left unread belongs
	// to the burst it came in.
	at := l.clock.Now()
	if !e.Timestamp.IsZero() && e.Timestamp.Before(at) {
		at = e.Timestamp
	}
	w := l.newWaiting(e, at)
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
	// What is being accepted is on its way as what is announced is.
	next := slices.Concat(l.coming, l.taking)
	if len(ready) < len(q.events) {
		w := q.events[len(ready)]
		if w.screened {
			return until // a turn of its own, and what comes is behind it
		}
		next = []*waiting{w}
		if placing {
			next = slices.Concat(q.events[len(ready):], l.coming, l.taking)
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
			return l.waitsFrom(head.at).Add(l.cfg.MaxWait)
		}
		placing = false
	}
	if placing {
		if l.burst(q, ready, next) {
			until = l.waitsFrom(head.at).Add(l.cfg.MaxWait)
		}
		return until
	}
	for _, w := range next {
		if w.lane != q.key || w.party != head.party {
			continue
		}
		// One left unread at a restart came before the lanes let go: the
		// quiet time runs from then.
		if at := l.waitsFrom(w.at).Add(l.cfg.Quiet); at.After(until) {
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

// waitsFrom is when a turn's wait began: when its first event came, or when
// the lanes let go of what they held at a start, if later. Held under mu.
func (l *lanes) waitsFrom(first time.Time) time.Time {
	return later(first, l.heldTill)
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
