package agent

import (
	"encoding/json"
	"fmt"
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
// and taken back into its lane, oldest first, as room frees. Once anything is
// parked, later news (and any edit or deletion of a message) parks behind it,
// so that what is taken back keeps its order.

const (
	laneScreenDown = 10 * time.Minute // KARMAX_COALESCE_SCREEN_DOWN
	laneTakeBack   = 32               // parked events read at once
)

// screenDownAfter is how long nothing may be screened, while news waits for it,
// before the operator hears of it.
func screenDownAfter() time.Duration {
	if d, err := time.ParseDuration(strings.TrimSpace(os.Getenv("KARMAX_COALESCE_SCREEN_DOWN"))); err == nil && d > 0 {
		return d
	}
	return laneScreenDown
}

// mustPark reports news, or an edit of a message, that goes to disk only: more
// waits than may, or something is parked already. Held under mu.
func (l *lanes) mustPark(w *waiting) bool {
	if l.parked > 0 {
		return w.isNews() || (!w.operator && revisionOf(w.evt).Of != "")
	}
	return w.isNews() && !l.hasRoom(w)
}

// hasRoom reports whether w, unscreened, fits its lane and all lanes, with
// what is screened news counted as the one line it can be folded into. Held
// under mu.
func (l *lanes) hasRoom(w *waiting) bool {
	fits := func(qs []*laneQueue, most int) bool {
		kept, news := 1, 0
		for _, q := range qs {
			for _, o := range q.events {
				if o.foldable() {
					news = 1
				} else {
					kept++
				}
			}
		}
		return kept+news <= most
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
	l.mu.Unlock()
	l.at("parked")
	l.watchScreening()
	return true, nil
}

// countParked reads what is parked, after a start.
func (l *lanes) countParked() {
	n, since, err := l.st.ParkedLanes(l.a.def.ID)
	if err != nil {
		l.log.Warn("could not count parked news", zap.Error(err))
		return
	}
	l.mu.Lock()
	l.parked, l.parkedSince = n, since
	l.mu.Unlock()
	if n > 0 {
		l.watchScreening()
	}
}

// takeBack puts parked news back in its lanes, oldest first, while there is
// room. A lane that has no room keeps the rest of its news parked, so that
// none of it overtakes what is older.
func (l *lanes) takeBack() {
	if !l.takingBack.TryLock() {
		return
	}
	defer l.takingBack.Unlock()
	for {
		l.mu.Lock()
		idle := l.parked == 0 || l.closed || l.loading || l.unread || l.ctx.Err() != nil
		l.mu.Unlock()
		if idle {
			return
		}
		rows, err := l.st.ParkedLaneEvents(l.a.def.ID, laneTakeBack)
		if err != nil {
			l.log.Warn("could not read parked news", zap.Error(err))
			return
		}
		if len(rows) == 0 {
			l.mu.Lock()
			l.parked = 0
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
			if l.known[e.ID] == nil {
				l.known[e.ID] = w
				l.lastPos = max(l.lastPos, w.pos)
				l.enqueue(w)
			}
			l.mu.Unlock()
			took++
			l.bound(w.lane)
		}
		if took == 0 {
			return
		}
		l.mu.Lock()
		if l.parked > 0 {
			l.mu.Unlock()
			if n, since, err := l.st.ParkedLanes(l.a.def.ID); err == nil {
				l.mu.Lock()
				l.parked, l.parkedSince = n, since
				l.mu.Unlock()
			}
		} else {
			l.mu.Unlock()
		}
	}
}

// screenEnded notes that the screener answered; if the operator heard that it
// did not, they hear that it does again.
func (l *lanes) screenEnded() {
	l.mu.Lock()
	l.screenedAt = l.clock.Now()
	back := l.downTold
	l.downTold = false
	l.mu.Unlock()
	if back {
		l.log.Info("news is screened again")
		builtin.PushAppNotification(l.a.store, l.a.def.ID, "alert", "News is screened again",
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
			l.log.Warn("news waits unscreened", zap.Int("waiting", n), zap.Duration("quiet", quiet))
			builtin.PushAppNotification(l.a.store, l.a.def.ID, "alert", "News waits unscreened",
				fmt.Sprintf("Nothing has been screened for %s. %d news item(s) wait unscreened, the oldest since %s. None is dropped or counted unread; they are taken up when screening works again.",
					quiet.Round(time.Minute), n, since.Format("Mon 15:04")))
		}
		if n > 0 {
			l.watchScreening()
		}
	})
}
