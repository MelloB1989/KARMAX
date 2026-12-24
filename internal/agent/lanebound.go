package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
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
	// From is where they came from, a few of them.
	From []string `json:"from,omitempty"`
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
	// What is not screened yet may turn out urgent, so it is never folded:
	// more of it is parked on disk instead (lanepark.go). One circle's news is
	// never counted in a message of another's.
	oldest := func(qs map[string]*laneQueue) (into, from *waiting) {
		first := map[string][2]*waiting{}
		for _, q := range qs {
			for _, w := range q.events {
				if !l.foldable(w) {
					continue
				}
				switch two := first[w.circle]; {
				case two[0] == nil || w.pos < two[0].pos:
					first[w.circle] = [2]*waiting{w, two[0]}
				case two[1] == nil || w.pos < two[1].pos:
					first[w.circle] = [2]*waiting{two[0], w}
				}
			}
		}
		for _, two := range first {
			if two[1] != nil && (into == nil || two[0].pos < into.pos) {
				into, from = two[0], two[1]
			}
		}
		return into, from
	}
	merge := func(into, from *waiting) {
		f := folded{N: 1, Since: from.at, Until: from.at}
		if from.folded != nil {
			f.N, f.Since, f.Until = f.N+from.folded.N, from.folded.Since, maxTime(f.Until, from.folded.Until)
		}
		if o := into.folded; o != nil {
			f.N, f.Since, f.Until = f.N+o.N, minTime(f.Since, o.Since), maxTime(f.Until, o.Until)
		}
		for _, o := range []*folded{from.folded, into.folded, {From: []string{l.a.fromWhere(from.evt)}}} {
			if o == nil {
				continue
			}
			for _, where := range o.From {
				if len(f.From) < 6 && !slices.Contains(f.From, where) {
					f.From = append(f.From, where)
				}
			}
		}
		into.folded, from.over = &f, true
		q := l.queues[from.lane]
		q.events = without(q.events, from)
		l.drop(q)
		folds = append(folds, fold{from, into})
	}
	l.mu.Lock()
	all := 0
	for _, q := range l.queues {
		all += len(q.events)
	}
	shrink := func(qs map[string]*laneQueue, n, most int) {
		for ; n > most; n-- {
			into, from := oldest(qs)
			if from == nil {
				return // people's messages and jobs: they wait
			}
			merge(into, from)
			all--
		}
	}
	// What was screened only after it got too old is counted, not read, when
	// there is other news in its lane to count it in.
	for _, q := range l.queues {
		for _, from := range slices.Clone(q.events) {
			if !from.old || !l.foldable(from) {
				continue
			}
			for _, into := range q.events {
				if into != from && into.circle == from.circle && l.foldable(into) {
					merge(into, from)
					all--
					break
				}
			}
		}
	}
	over := all > l.mostInAll()
	if q := l.queues[lane]; q != nil {
		over = over || len(q.events) > l.mostInLane()
		shrink(map[string]*laneQueue{lane: q}, len(q.events), l.mostInLane())
	}
	shrink(l.queues, all, l.mostInAll())
	tell := over && !l.full
	was := l.full
	if tell {
		l.full = true
	} else if l.full && !over && all < l.mostInAll()/2 && l.longest() < l.mostInLane()/2 {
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
			fmt.Sprintf("%d things wait for a turn. From now on the oldest news is folded into one line with a count, until this is over. Your messages, what people write to you directly, and scheduled jobs all wait their turn.", all))
	}
}

// foldable is news that screening found not urgent.
func (l *lanes) foldable(w *waiting) bool {
	return w.isNews() && !w.unjudged && (w.screened || !l.a.hasScreener())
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
			fmt.Fprintf(&s, "%d older item(s) from %s, %s to %s, came in faster than they could be read and are not shown. Look there if what is below depends on them.\n\n",
				f.N, strings.Join(f.From, ", "), f.Since.Local().Format("Mon 15:04"), f.Until.Local().Format("Mon 15:04"))
		}
	}
	return s.String()
}
