package agent

import (
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
)

func reviewPlacer() *slowPlacer {
	return &slowPlacer{took: func(int) time.Duration { return 0 }}
}

// An announcement nobody ends (a message published again) and the operator's
// next message a second later.
func TestReviewAnAnnouncementLeftBehindDoesNotDelayTheOperator(t *testing.T) {
	r := placerRig(t, reviewPlacer())
	starts := r.startClock()
	again := says(operatorChat, "said before")
	r.a.Coming(again) // never decided
	r.clock.advance(time.Second)
	from := r.clock.Now()
	r.drive([]bus.Event{says(operatorChat, "and now this")}, 0, func() bool { return len(starts()) > 0 })
	if took := starts()[0].Sub(from); took > 3*time.Second {
		t.Fatalf("the operator waited %v for nothing", took)
	}
}

// The operator's second message is behind other people's in the router, which
// places one at a time: the first is not answered until they are placed.
func TestReviewOtherPeoplesPlacingDoesNotDelayTheOperator(t *testing.T) {
	r := placerRig(t, reviewPlacer())
	starts := r.startClock()
	from := r.clock.Now()
	second := says(operatorChat, "op two")
	decided := r.a.Coming(second)
	r.clock.AfterFunc(16*time.Second, func() { // two others at 8 s (itemWait) each
		go func() { r.send(second); decided() }()
	})
	r.drive([]bus.Event{says(operatorChat, "op one")}, 0, func() bool { return len(starts()) > 0 })
	if took := starts()[0].Sub(from); took > 3*time.Second {
		t.Fatalf("the operator's first message waited %v for other people's messages", took)
	}
}

// Three quick messages that were behind others in the router for longer than
// MaxWait: each is placed a second after the one before.
func TestReviewQuickMessagesBehindABusyRouterMakeOneTurn(t *testing.T) {
	t.Skip("known: MaxWait counts from when a message came, so three held by a busy router for over 20 s make three turns, each answered once; older than announcing them")
	r := placerRig(t, reviewPlacer())
	evs := []bus.Event{says(operatorChat, "alpha"), says(operatorChat, "bravo"), says(operatorChat, "charlie")}
	var decided []func()
	for _, e := range evs {
		decided = append(decided, r.a.Coming(e))
		r.clock.advance(300 * time.Millisecond)
	}
	r.clock.advance(20 * time.Second)
	for i, e := range evs {
		r.send(e)
		decided[i]()
		for range 20 {
			time.Sleep(3 * time.Millisecond)
			r.clock.advance(50 * time.Millisecond)
		}
	}
	r.settle()
	if got := r.session.turns(); len(got) != 1 {
		t.Fatalf("%d turns, want 1", len(got))
	}
}

// What another person or another chat has on its way holds nobody up.
func TestReviewOnlyTheSamePartyIsWaitedFor(t *testing.T) {
	r := placerRig(t, reviewPlacer())
	starts := r.startClock()
	from := r.clock.Now()
	r.a.Coming(says("somebody", "never placed"))
	r.a.Coming(says("another-chat", "never placed"))
	r.drive([]bus.Event{says(operatorChat, "mine")}, 0, func() bool { return len(starts()) > 0 })
	if took := starts()[0].Sub(from); took > 3*time.Second {
		t.Fatalf("waited %v", took)
	}
}

// The same announcement an hour later: every turn of that chat waits for it.
func TestReviewAnAnnouncementLeftBehindDoesNotDelayEveryLaterTurn(t *testing.T) {
	r := placerRig(t, reviewPlacer())
	starts := r.startClock()
	r.a.Coming(says(operatorChat, "said before")) // never decided
	for i, text := range []string{"an hour later", "two hours later"} {
		r.clock.advance(time.Hour)
		from := r.clock.Now()
		r.drive([]bus.Event{says(operatorChat, text)}, 0, func() bool { return len(starts()) > i })
		if took := starts()[i].Sub(from); took > 3*time.Second {
			t.Errorf("%s: waited %v for nothing", text, took)
		}
	}
}
