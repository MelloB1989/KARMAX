package agent

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
)

// slowPlacer is a decision model behind one router: it places one event at a
// time, each taking as long as took says on the rig's clock.
type slowPlacer struct {
	clock *fakeClock
	took  func(n int) time.Duration
	item  func(e bus.Event) string // nil: "item-q"; "" is a failed placing

	one   sync.Mutex // the router: one event after the other
	mu    sync.Mutex
	n     int
	ends  map[string]time.Time
	calls map[string]int
	waits atomic.Bool // a placing waits for the clock
}

func (p *slowPlacer) place(ctx context.Context, e bus.Event) string {
	p.one.Lock()
	defer p.one.Unlock()
	p.mu.Lock()
	d := p.took(p.n)
	p.n++
	p.mu.Unlock()
	if d > 0 {
		done := make(chan struct{})
		stop := p.clock.AfterFunc(d, func() {
			p.waits.Store(false)
			close(done)
		})
		p.waits.Store(true)
		select {
		case <-done:
		case <-ctx.Done():
			stop()
			return ""
		}
	}
	p.mu.Lock()
	if p.ends == nil {
		p.ends, p.calls = map[string]time.Time{}, map[string]int{}
	}
	p.ends[e.ID] = p.clock.Now()
	p.calls[e.ID]++
	p.mu.Unlock()
	if p.item == nil {
		return "item-q"
	}
	return p.item(e)
}

// placed is when the last of these was placed, and whether all were.
func (p *slowPlacer) placed(evs []bus.Event) (last time.Time, all bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, e := range evs {
		at, ok := p.ends[e.ID]
		if !ok {
			return last, false
		}
		if at.After(last) {
			last = at
		}
	}
	return last, true
}

// startClock records when, on the rig's clock, each turn began.
func (r *laneRig) startClock() func() []time.Time {
	var mu sync.Mutex
	var at []time.Time
	r.session.mu.Lock()
	r.session.during = func(string) {
		mu.Lock()
		at = append(at, r.clock.Now())
		mu.Unlock()
	}
	r.session.mu.Unlock()
	return func() []time.Time {
		mu.Lock()
		defer mu.Unlock()
		return append([]time.Time(nil), at...)
	}
}

// drive sends each event at its offset from now and moves the clock in small
// steps until done says so, or a minute passed on the clock.
func (r *laneRig) drive(evs []bus.Event, gap time.Duration, done func() bool) {
	r.t.Helper()
	r.driveBut(evs, gap, done, func(time.Time) bool { return false })
}

// driveBut is drive, except that the clock stands still while still says so of
// the time it would have next: what is due by now then gets all the time a slow
// machine needs for it.
func (r *laneRig) driveBut(evs []bus.Event, gap time.Duration, done func() bool, still func(next time.Time) bool) {
	r.t.Helper()
	const step = 50 * time.Millisecond
	start, end := r.clock.Now(), time.Now().Add(time.Minute)
	sent := 0
	for r.clock.Now().Before(start.Add(time.Minute)) && time.Now().Before(end) {
		for sent < len(evs) && !r.clock.Now().Before(start.Add(time.Duration(sent)*gap)) {
			r.send(evs[sent])
			sent++
		}
		if sent == len(evs) && done() {
			return
		}
		time.Sleep(3 * time.Millisecond)
		if !still(r.clock.Now().Add(step)) {
			r.clock.advance(step)
		}
	}
	r.t.Fatalf("not done a minute on, %d turns", len(r.session.turns()))
}

// settle moves the clock until nothing waits or runs, then waits for idle.
func (r *laneRig) settle() {
	r.t.Helper()
	l := r.a.laneSet()
	for i := 0; i < 1200; i++ {
		l.mu.Lock()
		quiet := len(l.known) == 0 && len(l.queues) == 0 && !l.busy
		l.mu.Unlock()
		if quiet {
			break
		}
		time.Sleep(3 * time.Millisecond)
		r.clock.advance(50 * time.Millisecond)
	}
	r.waitIdle()
}

// answeredOnce fails unless each text is in exactly one turn.
func answeredOnce(t *testing.T, turns []string, texts ...string) {
	t.Helper()
	for _, x := range texts {
		n := 0
		for _, p := range turns {
			if strings.Contains(own(p), x) {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("%q is in %d turns:\n%s", x, n, strings.Join(turns, "\n----\n"))
		}
	}
}

func placerRig(t *testing.T, p *slowPlacer) *laneRig {
	r := laneAgent(t, "2s", func(a *Agent) { a.SetItemResolver(p.place) })
	p.clock = r.clock
	return r
}

// Messages of the operator that came close together make one turn however
// long placing them takes, and it starts as the last is placed.
func TestQuickMessagesBeingPlacedMakeOneTurn(t *testing.T) {
	for _, first := range []time.Duration{0, time.Second, 3 * time.Second, 11 * time.Second} {
		for _, failed := range []bool{false, true} {
			for n := 1; n <= 3; n++ {
				t.Run(fmt.Sprintf("%v/failed=%v/%d", first, failed, n), func(t *testing.T) {
					p := &slowPlacer{took: func(i int) time.Duration {
						if i == 0 {
							return first
						}
						return 400 * time.Millisecond
					}}
					if failed {
						p.item = func(bus.Event) string { return "" }
					}
					r := placerRig(t, p)
					starts := r.startClock()
					var evs []bus.Event
					var texts []string
					for i := range n {
						texts = append(texts, fmt.Sprintf("quick part %d", i+1))
						evs = append(evs, says(operatorChat, texts[i]))
					}
					// As they reach the lane when the operator sends them within a
					// second: one after the other, before the first is placed.
					const soon = 250 * time.Millisecond
					r.driveBut(evs, 0, func() bool { return len(starts()) > 0 }, func(next time.Time) bool {
						if last, all := p.placed(evs); all {
							return next.After(last.Add(soon))
						}
						return !p.waits.Load() // it is the machine that takes the time, not the placing
					})
					r.settle()
					turns := r.session.turns()
					answeredOnce(t, turns, texts...)
					if first == 0 && n > 1 {
						// Placed as they come, the first may start before the
						// next reaches the lane, as in shadow: nothing waits.
						return
					}
					if len(turns) != 1 {
						t.Fatalf("%d turns:\n%s", len(turns), strings.Join(turns, "\n----\n"))
					}
					if !inOrder(turns[0], texts...) {
						t.Fatalf("not in order:\n%s", turns[0])
					}
					last, all := p.placed(evs)
					if !all {
						t.Fatal("a turn before all were placed")
					}
					if began := starts()[0]; began.Before(last) || began.Sub(last) > soon {
						t.Fatalf("began %v after the last was placed", began.Sub(last))
					}
					if got := r.chats.all(); len(got) != 1 {
						t.Fatalf("answers: %q", got)
					}
				})
			}
		}
	}
}

// Placing each of three takes 11 s: the turn waits MaxWait from the first,
// no longer, and what was placed later has a turn of its own.
func TestATurnWaitsForPlacingNoLongerThanMaxWait(t *testing.T) {
	p := &slowPlacer{took: func(int) time.Duration { return 11 * time.Second }}
	r := placerRig(t, p)
	starts := r.startClock()
	from := r.clock.Now()
	evs := []bus.Event{says(operatorChat, "slow one"), says(operatorChat, "slow two"), says(operatorChat, "slow three")}
	r.drive(evs, 300*time.Millisecond, func() bool { _, all := p.placed(evs); return all && len(r.session.turns()) > 0 })
	r.settle()
	turns := r.session.turns()
	answeredOnce(t, turns, "slow one", "slow two", "slow three")
	maxWait := r.a.laneSet().cfg.MaxWait
	if began := starts()[0].Sub(from); began < maxWait || began > maxWait+250*time.Millisecond {
		t.Fatalf("the first turn began %v on, want %v", began, maxWait)
	}
	if strings.Contains(own(turns[0]), "slow two") {
		t.Fatalf("the first turn has one not placed yet:\n%s", turns[0])
	}
}

// Placed on different items, each item has a turn of its own, and nothing is
// answered twice.
func TestQuickMessagesOnDifferentItemsAreEachAnsweredOnce(t *testing.T) {
	p := &slowPlacer{took: func(i int) time.Duration { return time.Duration(1+i) * time.Second },
		item: func(e bus.Event) string {
			if strings.Contains(e.Payload["content"].(string), "invoice") {
				return "item-1"
			}
			return "item-2"
		}}
	r := placerRig(t, p)
	evs := []bus.Event{says(operatorChat, "invoice first"), says(operatorChat, "the trip"), says(operatorChat, "invoice again")}
	r.drive(evs, 300*time.Millisecond, func() bool { _, all := p.placed(evs); return all && len(r.session.turns()) >= 2 })
	r.settle()
	turns := r.session.turns()
	answeredOnce(t, turns, "invoice first", "the trip", "invoice again")
	if len(turns) > 3 {
		t.Fatalf("%d turns", len(turns))
	}
}

// Two people at once, each in their own chat: one turn each, with only their
// own messages, and one waits for nothing of the other's.
func TestTwoPeopleAtOnceEachGetOneTurn(t *testing.T) {
	p := &slowPlacer{took: func(int) time.Duration { return time.Second }}
	r := placerRig(t, p)
	evs := []bus.Event{says(operatorChat, "mine one"), posted("friend", "theirs one"), says(operatorChat, "mine two"), posted("friend", "theirs two")}
	r.drive(evs, 200*time.Millisecond, func() bool { return len(r.session.turns()) >= 2 })
	r.settle()
	turns := r.session.turns()
	if len(turns) != 2 {
		t.Fatalf("%d turns:\n%s", len(turns), strings.Join(turns, "\n----\n"))
	}
	answeredOnce(t, turns, "mine one", "mine two", "theirs one", "theirs two")
	for _, x := range turns {
		if strings.Contains(own(x), "mine") == strings.Contains(own(x), "theirs") {
			t.Fatalf("one turn for one chat:\n%s", x)
		}
	}
}

// A message that comes while the turn runs goes to the next one, as before.
func TestAMessageDuringTheTurnIsTheNextTurns(t *testing.T) {
	p := &slowPlacer{took: func(int) time.Duration { return time.Second }}
	r := placerRig(t, p)
	release := r.session.hold()
	r.drive([]bus.Event{says(operatorChat, "before one"), says(operatorChat, "before two")}, 300*time.Millisecond,
		func() bool { return len(r.session.turns()) > 0 })
	late := says(operatorChat, "while it runs")
	r.drive([]bus.Event{late}, 0, func() bool { _, all := p.placed([]bus.Event{late}); return all })
	release()
	r.waitTurns(2)
	r.settle()
	turns := r.session.turns()
	if len(turns) != 2 || strings.Contains(own(turns[0]), "while it runs") || !strings.Contains(own(turns[1]), "while it runs") {
		t.Fatalf("turns:\n%s", strings.Join(turns, "\n----\n"))
	}
	answeredOnce(t, turns, "before one", "before two", "while it runs")
}

// An urgent message waits for no placing.
func TestAnUrgentMessageWaitsForNoPlacing(t *testing.T) {
	p := &slowPlacer{took: func(i int) time.Duration {
		if i == 0 {
			return 0
		}
		return 11 * time.Second
	}}
	r := placerRig(t, p)
	starts := r.startClock()
	urgent := posted("boss", "the real one")
	urgent.Meta = map[string]string{bus.MetaReflexAction: "handle", bus.MetaReflexUrgency: "0.99"}
	from := r.clock.Now()
	r.drive([]bus.Event{urgent, posted("boss", "and more")}, 300*time.Millisecond, func() bool { return len(r.session.turns()) > 0 })
	if began := starts()[0].Sub(from); began > 3*time.Second {
		t.Fatalf("the urgent turn began %v on", began)
	}
}

// A stop of the operator between two messages is in the same turn, in order.
func TestAStopBetweenQuickMessagesIsInTheirTurnInOrder(t *testing.T) {
	p := &slowPlacer{took: func(i int) time.Duration {
		if i == 0 {
			return 11 * time.Second
		}
		return 400 * time.Millisecond
	}}
	r := placerRig(t, p)
	evs := []bus.Event{says(operatorChat, "send it to them"), says(operatorChat, "stop"), says(operatorChat, "no, wait")}
	r.drive(evs, 300*time.Millisecond, func() bool { return len(r.session.turns()) > 0 })
	r.settle()
	turns := r.session.turns()
	if len(turns) != 1 || !inOrder(turns[0], "send it to them", "stop", "no, wait") {
		t.Fatalf("turns:\n%s", strings.Join(turns, "\n----\n"))
	}
}

// A restart while they are placed loses none and answers none twice.
func TestARestartWhileQuickMessagesArePlacedLosesNoneAndAnswersOnce(t *testing.T) {
	slow := &slowPlacer{took: func(int) time.Duration { return 11 * time.Second }}
	r := placerRig(t, slow)
	evs := []bus.Event{says(operatorChat, "kept one"), says(operatorChat, "kept two"), says(operatorChat, "kept three")}
	r.drive(evs, 300*time.Millisecond, func() bool { return true })
	r.clock.advance(2 * time.Second)
	if n := len(r.session.turns()); n != 0 {
		t.Fatalf("%d turns before any was placed", n)
	}
	r.stop()
	fast := &slowPlacer{took: func(int) time.Duration { return 400 * time.Millisecond }}
	r.prepare = func(a *Agent) { a.SetItemResolver(fast.place) }
	fast.clock = r.clock
	r.reboot()
	r.drive(nil, 0, func() bool { return len(r.session.turns()) > 0 })
	r.settle()
	turns := r.session.turns()
	answeredOnce(t, turns, "kept one", "kept two", "kept three")
	if len(turns) != 1 {
		t.Fatalf("%d turns:\n%s", len(turns), strings.Join(turns, "\n----\n"))
	}
}
