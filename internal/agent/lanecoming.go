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
	w := l.newWaiting(e, l.clock.Now())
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
func (l *lanes) moreComing(q *laneQueue, ready []*waiting) (until time.Time) {
	head := ready[0]
	if l.cfg.Quiet < time.Millisecond || chatOf(head.evt) == "" || head.solo() || head.part != nil {
		return until
	}
	next := l.coming
	if len(ready) < len(q.events) {
		w := q.events[len(ready)]
		if w.screened {
			return until // a turn of its own, and what comes is behind it
		}
		next = []*waiting{w}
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
