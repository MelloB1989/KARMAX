package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/sources"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"go.uber.org/zap"
)

// A bound on what waits.
//
// Past it the oldest news becomes one line with a count, and the operator is
// told once. What the operator or anybody writes to them directly is never
// news, and neither is anything urgent: those wait however many they are.

const (
	laneMostInLane = 500       // KARMAX_COALESCE_MAX_LANE
	laneMostInAll  = 2000      // KARMAX_COALESCE_MAX
	laneFoldState  = "folded:" // and the id of the event that stands for them
	laneFullState  = "full"
)

// folded is what an event stands for beside itself.
type folded struct {
	N     int       `json:"n"`
	Since time.Time `json:"since"`
	Until time.Time `json:"until"`
}

func (l *lanes) mostInLane() int { return boundOr(l.cfg.MostInLane, laneMostInLane) }
func (l *lanes) mostInAll() int  { return boundOr(l.cfg.MostInAll, laneMostInAll) }

func boundOr(n, def int) int {
	if n > 0 {
		return n
	}
	return def
}

func laneBound(name string) (int, error) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 2 {
		return 0, fmt.Errorf("%s: %q is not a number of 2 or more", name, raw)
	}
	return n, nil
}

// isNews reports an event that may be counted instead of read: not the
// operator's, not urgent, not somebody's direct message, and not begun.
func (w *waiting) isNews() bool {
	return !w.operator && !w.urgent && !w.alone && !w.over && w.starts == 0 && w.part == nil && !mayBeDirect(w.evt)
}

// mayBeDirect reports a message written to the operator directly, or one that
// does not show it was not.
func mayBeDirect(e bus.Event) bool {
	if e.Kind == bus.EventCommsMessage {
		group, _ := e.Payload["is_group"].(bool)
		return !group
	}
	c, talk := bus.ConversationOf(e)
	if !talk || c.Person == "" {
		return false
	}
	src, _ := sources.FromBusEvent(e)
	kind, _ := src.Data["space_type"].(string)
	return kind != "SPACE" && kind != "GROUP_CHAT"
}

// bound folds the oldest news while more waits than may.
func (l *lanes) bound(lane string) {
	type fold struct{ from, into *waiting }
	var folds []fold
	oldestTwo := func(qs map[string]*laneQueue) (into, from *waiting) {
		for _, q := range qs {
			for _, w := range q.events {
				switch {
				case !w.isNews():
				case into == nil || w.pos < into.pos:
					into, from = w, into
				case from == nil || w.pos < from.pos:
					from = w
				}
			}
		}
		return into, from
	}
	l.mu.Lock()
	all := 0
	for _, q := range l.queues {
		all += len(q.events)
	}
	shrink := func(qs map[string]*laneQueue, n, most int) {
		for ; n > most; n-- {
			into, from := oldestTwo(qs)
			if from == nil {
				return // people's messages: they wait
			}
			f := folded{N: 1, Since: from.at, Until: from.at}
			if from.folded != nil {
				f.N, f.Since, f.Until = f.N+from.folded.N, from.folded.Since, maxTime(f.Until, from.folded.Until)
			}
			if o := into.folded; o != nil {
				f.N, f.Since, f.Until = f.N+o.N, minTime(f.Since, o.Since), maxTime(f.Until, o.Until)
			}
			into.folded, from.over = &f, true
			q := l.queues[from.lane]
			q.events = without(q.events, from)
			l.drop(q)
			all--
			folds = append(folds, fold{from, into})
		}
	}
	if q := l.queues[lane]; q != nil {
		shrink(map[string]*laneQueue{lane: q}, len(q.events), l.mostInLane())
	}
	shrink(l.queues, all, l.mostInAll())
	tell := len(folds) > 0 && !l.full
	was := l.full
	if tell {
		l.full = true
	} else if l.full && all < l.mostInAll()/2 && len(folds) == 0 && l.longest() < l.mostInLane()/2 {
		l.full = false
	}
	changed := was != l.full
	l.mu.Unlock()
	for _, f := range folds {
		l.saveFold(f.into)
		l.settle(f.from, store.LaneDone, "too much waited; counted in "+f.into.evt.ID)
	}
	if changed {
		value := ""
		if tell {
			value = "told"
		}
		l.saveState(laneFullState, value)
	}
	if tell {
		l.log.Warn("too much waits; the oldest news is counted, not read", zap.Int("waiting", all))
		builtin.PushAppNotification(l.a.store, l.a.def.ID, "alert", "More came in than KARMAX can read",
			fmt.Sprintf("%d things wait for a turn. From now on the oldest news is folded into one line with a count, until this is over. Your messages, and what people write to you directly, all wait their turn.", all))
	}
}

// longest is how many events the fullest lane has. Held under mu.
func (l *lanes) longest() (n int) {
	for _, q := range l.queues {
		n = max(n, len(q.events))
	}
	return n
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func (l *lanes) saveFold(w *waiting) {
	l.mu.Lock()
	raw, _ := json.Marshal(w.folded)
	l.mu.Unlock()
	l.saveState(laneFoldState+w.evt.ID, string(raw))
}

// dropFolds forgets the counts of events that are over.
func (l *lanes) dropFolds(ws ...*waiting) {
	for _, w := range ws {
		if w.folded != nil {
			l.saveState(laneFoldState+w.evt.ID, "")
		}
	}
}

// foldedNote is the line for what is counted and not shown.
func foldedNote(b *turnBatch) string {
	var s strings.Builder
	for _, w := range b.events {
		if f := w.folded; f != nil {
			fmt.Fprintf(&s, "%d older item(s), from %s to %s, came in faster than they could be read and are not shown. Look where they came from if what is below depends on them.\n\n",
				f.N, f.Since.Local().Format("Mon 15:04"), f.Until.Local().Format("Mon 15:04"))
		}
	}
	return s.String()
}
