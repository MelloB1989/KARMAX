package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
)

// Parked news.
//
// News nobody has screened yet may turn out urgent, so it is never folded into
// a count unread; and refusing it would stall the bus, which hands events over
// one at a time, behind it, people's messages too. So when more waits than may,
// such news is parked: kept on disk only, as a lane event of its own status,
// and taken back into its lane, oldest first, as room frees, the chats in
// turns. Once a chat has news parked, its later news (an edit or deletion of
// it too) parks behind it, so that what is taken back keeps its order.
//
// A screener that is down lets news through with no verdict (MetaReflexOpen).
// That is no screening: such news is never folded, says nothing of the
// screener being back, and parked news is put to it only one at a time, at a
// growing pause, until a real verdict comes.

const (
	laneScreenDown    = 10 * time.Minute // KARMAX_COALESCE_SCREEN_DOWN
	laneTakeBack      = 32               // parked events read at once
	laneUnjudgedFirst = time.Minute      // the first pause after a screening with no verdict
	laneUnjudgedMost  = 30 * time.Minute // and the longest
	laneDownState     = "screen-down"    // lane_state: since when the operator knows it is down
)

// screenDownAfter is how long nothing may be screened, while news waits for it,
// before the operator hears of it.
func screenDownAfter() time.Duration {
	if d, err := time.ParseDuration(strings.TrimSpace(os.Getenv("KARMAX_COALESCE_SCREEN_DOWN"))); err == nil && d > 0 {
		return d
	}
	return laneScreenDown
}

// mustPark reports news that goes to disk only: more waits than may, or its
// chat has news parked already, which it must not overtake. With no screener
// nothing waits for one, and news is folded as it comes. Held under mu.
func (l *lanes) mustPark(w *waiting) bool {
	return l.a.hasScreener() && w.isNews() && (l.parkedIn[w.lane] > 0 || !l.hasRoom(w))
}

// hasRoom reports whether w, unscreened, fits its lane and all lanes, with
// what is screened news counted as the one line it can be folded into, one for
// each circle (bound). Held
// under mu.
func (l *lanes) hasRoom(w *waiting) bool {
	fits := func(qs []*laneQueue, most int) bool {
		kept, news := 1, map[string]bool{}
		for _, q := range qs {
			for _, o := range q.events {
				if l.foldable(o) {
					news[o.circle] = true
				} else {
					kept++
				}
			}
		}
		return kept+len(news) <= most
	}
	if q := l.queues[w.lane]; q != nil && !fits([]*laneQueue{q}, l.mostInLane()) {
		return false
	}
	all := make([]*laneQueue, 0, len(l.queues))
	for _, q := range l.queues {
		all = append(all, q)
	}
	return fits(all, l.mostInAll())
}

// park stores w as parked. done is false when it could not be, and w is to be
// taken the usual way.
func (l *lanes) park(w *waiting) (done bool, err error) {
	row := w.row(l.a.def.ID)
	row.Status = store.LaneParkedStatus
	state, err := l.st.AddLaneEvent(row)
	switch {
	case err != nil:
		l.log.Warn("could not park news; it waits in memory", zap.String("event", w.evt.ID), zap.Error(err))
		return false, nil
	case state == store.LaneOpen:
		return false, nil // here already and open: the usual way knows what to do
	case state != store.LaneAdded:
		return true, nil // parked already, or over
	}
	l.mu.Lock()
	if l.parked == 0 {
		l.parkedSince = w.at
	}
	l.parked++
	l.parkedIn[w.lane]++
	l.mu.Unlock()
	l.at("parked")
	l.watchScreening()
	l.pump() // what was ahead of it may have gone while it was written
	return true, nil
}

// countParked reads what is parked, after a start, and whether the operator
// was told that nothing is screened.
func (l *lanes) countParked() {
	if state, err := l.st.LaneState(l.a.def.ID); err == nil && state[laneDownState] != "" {
		l.mu.Lock()
		l.downTold = true
		l.mu.Unlock()
	}
	if !l.recount() {
		return
	}
	l.mu.Lock()
	n, told := l.parked, l.downTold
	l.mu.Unlock()
	if n > 0 || told {
		l.watchScreening()
	}
}

// recount reads what is parked, by lane.
func (l *lanes) recount() bool {
	n, since, err := l.st.ParkedLanes(l.a.def.ID)
	in, err2 := l.st.ParkedByLane(l.a.def.ID)
	if err = errors.Join(err, err2); err != nil {
		l.log.Warn("could not count parked news", zap.Error(err))
		return false
	}
	l.mu.Lock()
	l.parked, l.parkedSince, l.parkedIn = n, since, in
	l.mu.Unlock()
	return true
}

// takeBack puts parked news back in its lanes, oldest first, while there is
// room. A lane that has no room keeps the rest of its news parked, so that
// none of it overtakes what is older.
//
// One asked while another runs is not lost: the one running goes round again.
func (l *lanes) takeBack() {
	l.mu.Lock()
	l.backAgain = true
	l.mu.Unlock()
	for l.takingBack.TryLock() {
		l.mu.Lock()
		again := l.backAgain
		l.backAgain = false
		l.mu.Unlock()
		if again {
			l.takeBackNow()
		}
		l.takingBack.Unlock()
		l.mu.Lock()
		again = l.backAgain
		l.mu.Unlock()
		if !again {
			return
		}
	}
}

func (l *lanes) takeBackNow() {
	for {
		l.mu.Lock()
		idle := l.parked == 0 || l.closed || l.loading || l.unread || l.ctx.Err() != nil
		down := l.unjudged > 0
		wait := down && l.clock.Now().Before(l.probeAt)
		noRoom := !idle && !l.roomForParked()
		l.mu.Unlock()
		if idle || wait || noRoom {
			return
		}
		limit := laneTakeBack
		if down {
			limit = 1 // the screener is down: one, to see whether it is back
		}
		rows, err := l.st.ParkedLaneEvents(l.a.def.ID, limit)
		if err != nil {
			l.log.Warn("could not read parked news", zap.Error(err))
			return
		}
		if len(rows) == 0 {
			l.mu.Lock()
			l.parked, l.parkedIn = 0, map[string]int{}
			l.mu.Unlock()
			return
		}
		full, took := map[string]bool{}, 0
		for _, r := range rows {
			var e bus.Event
			if err := json.Unmarshal([]byte(r.EventJSON), &e); err != nil || e.ID != r.EventID {
				l.log.Error("a parked event is unreadable", zap.String("event", r.EventID), zap.Error(err))
				_ = l.st.CloseLaneEvent(r.EventID, store.LaneDead, "its stored event is unreadable")
				l.mu.Lock()
				l.parked = max(0, l.parked-1)
				l.parkedIn[r.Lane] = max(0, l.parkedIn[r.Lane]-1)
				l.mu.Unlock()
				continue
			}
			now := l.clock.Now()
			w := l.newWaiting(e, minTime(r.CreatedAt, now))
			w.lane, w.pos, w.saved = r.Lane, r.Pos, true
			w.size = promptSize(e)
			w.old = now.Sub(w.at) > staleAfter(e)
			l.mu.Lock()
			if full[w.lane] || !l.hasRoom(w) {
				full[w.lane] = true
				l.mu.Unlock()
				continue
			}
			l.mu.Unlock()
			if ok, err := l.st.UnparkLaneEvent(e.ID); err != nil {
				l.log.Warn("could not take parked news back", zap.String("event", e.ID), zap.Error(err))
				return
			} else if !ok {
				continue // taken, or closed, meanwhile
			}
			l.mu.Lock()
			l.parked = max(0, l.parked-1)
			l.parkedIn[w.lane] = max(0, l.parkedIn[w.lane]-1)
			if l.known[e.ID] == nil {
				l.known[e.ID] = w
				l.lastPos = max(l.lastPos, w.pos)
				l.enqueue(w)
			}
			l.mu.Unlock()
			took++
			l.bound(w.lane)
		}
		if took == 0 || limit == 1 {
			return // the probe's screening says whether more follow
		}
		l.mu.Lock()
		more := l.parked > 0
		l.mu.Unlock()
		if more && !l.recount() {
			return
		}
	}
}

// roomForParked reports whether a lane with parked news has room for one
// more, so that the disk is read only when something can be taken. Held
// under mu.
func (l *lanes) roomForParked() bool {
	for lane, n := range l.parkedIn {
		if n > 0 && l.hasRoom(&waiting{lane: lane, evt: bus.Event{Kind: bus.EventCommsMessage, Payload: map[string]any{"is_group": true}}}) {
			return true
		}
	}
	return len(l.parkedIn) == 0 // not counted by lane yet: look
}

// judged notes the end of a screening of news: with a verdict, or with none
// (the screener is down). Only a verdict is screening: it tells the operator,
// if they heard that nothing is screened, that it is again. None puts off the
// next look at parked news, longer each time.
func (l *lanes) judged(verdict bool) {
	now := l.clock.Now()
	l.mu.Lock()
	if !verdict {
		pause := laneUnjudgedMost
		if l.unjudged < 10 {
			pause = time.Duration(math.Min(float64(laneUnjudgedFirst<<l.unjudged), float64(laneUnjudgedMost)))
		}
		l.unjudged++
		l.probeAt = now.Add(pause)
		if l.lookAgain != nil {
			l.lookAgain()
		}
		if !l.closed {
			l.lookAgain = l.clock.AfterFunc(pause, func() { l.pump() })
		}
		l.mu.Unlock()
		return
	}
	l.screenedAt, l.unjudged = now, 0
	back := l.downTold
	l.downTold = false
	l.mu.Unlock()
	if back {
		if err := l.st.SetLaneState(l.a.def.ID, laneDownState, ""); err != nil {
			l.log.Warn("could not forget that the screener was down", zap.Error(err))
		}
		l.log.Info("news is screened again")
		builtin.PushAppNotification(l.a.store, l.a.def.ID, "outage", "News is screened again",
			"KARMAX screens incoming news again. What waited is taken up, oldest first.")
	}
}

// watchScreening tells the operator, once, when news has waited unscreened
// for screenDownAfter with no screening ending meanwhile.
func (l *lanes) watchScreening() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.downWake != nil || l.closed {
		return
	}
	after := screenDownAfter()
	l.downWake = l.clock.AfterFunc(after, func() {
		l.mu.Lock()
		l.downWake = nil
		now := l.clock.Now()
		n, since := l.parked, l.parkedSince
		for _, q := range l.queues {
			for _, w := range q.events {
				if !w.screened {
					n++
					if since.IsZero() || w.at.Before(since) {
						since = w.at
					}
				}
			}
		}
		quiet := now.Sub(l.screenedAt)
		tell := n > 0 && !l.downTold && quiet >= after && !since.IsZero() && now.Sub(since) >= after
		if tell {
			l.downTold = true
		}
		l.mu.Unlock()
		if tell {
			if err := l.st.SetLaneState(l.a.def.ID, laneDownState, since.UTC().Format(time.RFC3339)); err != nil {
				l.log.Warn("could not write down that the screener is down", zap.Error(err))
			}
			l.at("screen-down-told")
			l.log.Warn("news waits unscreened", zap.Int("waiting", n), zap.Duration("quiet", quiet))
			builtin.PushAppNotification(l.a.store, l.a.def.ID, "outage", "News waits unscreened",
				fmt.Sprintf("Nothing has been screened for %s. %d news item(s) wait unscreened, the oldest since %s. None is dropped or counted unread; they are taken up when screening works again.",
					quiet.Round(time.Minute), n, since.Format("Mon 15:04")))
		}
		if n > 0 {
			l.watchScreening()
		}
	})
}
