package agent

import (
	"fmt"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
)

// The shape of a stretch of events: who spoke when, and how long a turn takes.
// It is made up, not recorded: what matters is the spacing. People write in bursts a few
// seconds apart, alarms come in clusters, and most of the rest is alone.
type shapeEvent struct {
	at   time.Duration
	lane string
	kind string // "post", "op" or "alarm"
}

const replayTurn = 40 * time.Second

func replayShape() []shapeEvent {
	var out []shapeEvent
	add := func(at time.Duration, lane, kind string, gaps ...int) {
		out = append(out, shapeEvent{at, lane, kind})
		for _, g := range gaps {
			at += time.Duration(g) * time.Second
			out = append(out, shapeEvent{at, lane, kind})
		}
	}
	m := time.Minute
	add(1*m, "r1", "post", 3, 4)     // three quick lines
	add(4*m, "op", "op", 6)          // the operator, twice
	add(8*m, "r2", "post")           // alone
	add(11*m, "r3", "post", 2)       // a line and its second half
	add(14*m, "r1", "post", 30)      // slow enough to miss 5 s, not a busy session
	add(18*m, "c", "alarm", 1, 1, 2) // four alarms from one cause
	add(22*m, "r4", "post")          // alone
	add(25*m, "r5", "post")          // two rooms at once
	add(25*m+time.Second, "r6", "post")
	add(29*m, "op", "op")
	add(32*m, "r2", "post", 90)               // two separate turns whatever the setting
	add(37*m, "r3", "post", 4, 4, 4, 4, 4, 4) // never quiet for 5 s
	add(42*m, "r7", "post")
	add(45*m, "r8", "post")
	add(48*m, "op", "op", 3, 5)
	add(52*m, "r9", "post")
	return out
}

func TestReplayingAShapeOfEventsTakesFewerTurns(t *testing.T) {
	shape := replayShape()
	turns := map[string]int{}
	for _, setting := range []string{"", "1ns", "5s"} {
		r := laneAgent(t, setting, nil)
		if setting == "" {
			for i, e := range shape {
				r.send(shaped(e, i))
			}
			r.waitTurns(len(shape))
			time.Sleep(50 * time.Millisecond)
			turns[setting] = len(r.session.turns())
			continue
		}
		// A turn takes replayTurn on the test's clock.
		clock := r.clock
		busy := make(chan struct{}, 1)
		r.session.during = func(string) {
			over := make(chan struct{})
			// Emptied as the clock moves, so settle waits for the turn's end.
			clock.AfterFunc(replayTurn, func() { <-busy; close(over) })
			busy <- struct{}{}
			<-over
		}
		settle := func() {
			l := r.a.laneSet()
			eventually(t, "it settles", func() bool {
				l.mu.Lock()
				defer l.mu.Unlock()
				for _, q := range l.queues {
					if q.screening {
						return false
					}
				}
				if !l.busy {
					// A turn has just ended, and the next has yet to be started.
					for _, q := range l.queues {
						if ready := q.ready(); len(ready) > 0 && !clock.Now().Before(l.due(q, ready)) {
							return false
						}
					}
				}
				return l.busy == (len(busy) == 1)
			})
		}
		at := time.Duration(0)
		tick := func(to time.Duration) {
			for at < to {
				step := time.Second
				if to-at < step {
					step = to - at
				}
				clock.advance(step)
				at += step
				settle()
			}
		}
		for i, e := range shape {
			tick(e.at)
			r.send(shaped(e, i))
			settle()
		}
		tick(at + 10*time.Minute)
		r.waitIdle()
		got := r.session.turns()
		turns[setting] = len(got)
		for i := range shape {
			seen := 0
			for _, p := range got {
				if containsWord(p, word(i)) {
					seen++
				}
			}
			if seen != 1 {
				t.Errorf("at %s event %d is in %d turns", setting, i, seen)
			}
		}
	}
	saved := func(s string) float64 { return 100 * float64(turns[""]-turns[s]) / float64(turns[""]) }
	t.Logf("%d events: off %d turns, 0s %d (%.0f%% fewer), 5s %d (%.0f%% fewer)",
		len(shape), turns[""], turns["1ns"], saved("1ns"), turns["5s"], saved("5s"))
	if turns[""] != len(shape) || turns["1ns"] != 24 || turns["5s"] != 22 {
		t.Errorf("turns %v", turns)
	}
}

func word(i int) string { return fmt.Sprintf("line%03d", i) }

func containsWord(s, w string) bool { return inOrder(s, w) }

func shaped(e shapeEvent, i int) bus.Event {
	switch e.kind {
	case "op":
		return says(operatorChat, word(i))
	case "alarm":
		return alarm(word(i), false)
	}
	return posted(e.lane, word(i))
}
