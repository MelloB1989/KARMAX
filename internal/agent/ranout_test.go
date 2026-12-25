package agent

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

// timedOut is a session whose turns run out of time, and are ended with it,
// for as long as down or slow says. down: it does not answer a probe either.
type timedOut struct {
	mu         sync.Mutex
	down, slow bool
	unsure     bool
	asked      int
	late       *HarnessTurn // what the turn ends with while its session closes
	handler    func(HarnessTurn)
}

func (s *timedOut) Send(ctx context.Context, _, _, p string) (HarnessTurn, error) {
	s.mu.Lock()
	down, slow, unsure, late := s.down, s.slow, s.unsure, s.late
	if p != laneProbePrompt {
		s.asked++
		if s.handler == nil {
			s.handler = LateReplyFrom(ctx)
		}
	}
	s.mu.Unlock()
	switch {
	case p == laneProbePrompt && !down:
		return HarnessTurn{Available: true, Text: "OK"}, nil
	case !down && !slow:
		return HarnessTurn{Available: true, Text: "the answer"}, nil
	}
	if late != nil && p != laneProbePrompt {
		LateReplyFrom(ctx)(*late)
	}
	return HarnessTurn{TimedOut: true, Unsure: unsure}, errors.New("harness turn timed out after 10m")
}

func (s *timedOut) times() int { s.mu.Lock(); defer s.mu.Unlock(); return s.asked }

func (s *timedOut) works() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.down, s.slow, s.late = false, false, nil
}

func timedOutRig(t *testing.T, s *timedOut) (*laneRig, *heard) {
	h := &heard{}
	r := laneAgent(t, "0s", h.listen)
	t.Cleanup(func() {
		_ = r.a.Stop()
		r.a.laneSet().wait(5 * time.Second)
	})
	r.a.SetHarnessBrain(NewHarnessBrain(s, "k", "agent", nil))
	return r, h
}

func ranOutEvents() map[string]func() bus.Event {
	return map[string]func() bus.Event{
		"the operator":  func() bus.Event { return says(operatorChat, "alpha") },
		"somebody else": func() bus.Event { return posted("ana", "alpha") },
		"a webhook":     func() bus.Event { return hook("one", "alpha") },
		"a loop": func() bus.Event {
			return bus.NewEvent(bus.EventScheduledJob, "a", map[string]any{"job_id": "j", "prompt": "alpha"})
		},
	}
}

// The model is down, and the session hangs until its time is up. There is no
// fallback. Nobody goes on with the event: it waits, and is handled once.
func TestAnEventWhoseTurnRanOutOfTimeInAnOutageWaits(t *testing.T) {
	for name, evt := range ranOutEvents() {
		t.Run(name, func(t *testing.T) {
			s := &timedOut{down: true}
			r, _ := timedOutRig(t, s)
			e := evt()
			r.send(e)
			r.waitOut(true)
			if n := r.statuses([]bus.Event{e})[store.TurnFailed]; n != 0 {
				t.Fatal("closed as failed, though nobody goes on with it")
			}
			s.works()
			r.clock.advance(time.Hour)
			r.waitIdle()
			if n := s.times(); n != 2 {
				t.Errorf("its turn ran %d times, want the one that failed and one more", n)
			}
			if st := r.statuses([]bus.Event{e}); st[store.TurnOK] != 1 {
				t.Errorf("after the outage it is %v", st)
			}
		})
	}
}

// The model works: the turn is longer than its time. Run again it would run
// out again, so it is closed, and the operator is told, once, whoever sent it.
func TestAnEventWhoseTurnIsLongerThanItsTimeIsToldOf(t *testing.T) {
	for name, evt := range ranOutEvents() {
		for _, unsure := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				s := &timedOut{slow: true, unsure: unsure}
				r, h := timedOutRig(t, s)
				r.send(evt())
				r.waitIdle()
				if n := s.times(); n != 1 {
					t.Errorf("its turn ran %d times", n)
				}
				said := h.all()
				if len(said) != 1 {
					t.Fatalf("unsure %v: the operator was told %q, want one notice", unsure, said)
				}
				if can := strings.Contains(said[0], "can't tell") || strings.Contains(said[0], "can't be sure"); can != unsure {
					t.Errorf("unsure %v: told %q", unsure, said[0])
				}
			})
		}
	}
}

// Nobody can say what the turn did: also in an outage it is not run again.
func TestATurnThatRanOutOfTimeAndMayHaveActedIsNotRunAgain(t *testing.T) {
	s := &timedOut{down: true, unsure: true}
	r, h := timedOutRig(t, s)
	r.send(posted("ana", "alpha"))
	r.waitIdle()
	if n := s.times(); n != 1 {
		t.Errorf("its turn ran %d times", n)
	}
	if said := h.all(); len(said) != 1 {
		t.Errorf("told %q, want one notice", said)
	}
}

// The turn finishes while its session is closed: that is its answer. It is
// not said to have failed, and not run again.
func TestATurnThatFinishesWhileItsSessionClosesIsDone(t *testing.T) {
	for name, evt := range ranOutEvents() {
		t.Run(name, func(t *testing.T) {
			s := &timedOut{down: true, unsure: true, late: &HarnessTurn{Available: true, Text: "the late answer"}}
			r, h := timedOutRig(t, s)
			e := evt()
			r.send(e)
			r.waitIdle()
			if st := r.statuses([]bus.Event{e}); st[store.TurnOK] != 1 {
				t.Errorf("it is %v", st)
			}
			if n := s.times(); n != 1 {
				t.Errorf("its turn ran %d times", n)
			}
			for _, w := range h.all() {
				if strings.Contains(w, "couldn't finish") {
					t.Errorf("told %q", w)
				}
			}
			if name == "the operator" && len(r.ledger(operatorChat)) != 1 {
				t.Errorf("answered with %q", r.ledger(operatorChat))
			}
		})
	}
}

// It finishes after its message was put back to wait: only one of the two
// answers is said.
func TestALateAnswerToAMessageThatWaitsAgainIsNotSaid(t *testing.T) {
	s := &timedOut{down: true}
	r, _ := timedOutRig(t, s)
	r.send(says(operatorChat, "alpha"))
	r.waitOut(true)
	s.handler(HarnessTurn{Available: true, Text: "the late answer"})
	s.works()
	r.clock.advance(time.Hour)
	r.waitIdle()
	if got := r.ledger(operatorChat); len(got) != 1 || !strings.Contains(got[0], "the answer") {
		t.Errorf("answered with %q", got)
	}
}

// The same with a fallback: one that fails too, and one that a request is not
// handed to, for it is longer than a turn.
func TestATurnThatRanOutOfTimeAndMayHaveActedIsNotRunAgainBehindAFallback(t *testing.T) {
	for name, evt := range map[string]bus.Event{"somebody else": posted("ana", "alpha"), "the operator": says(operatorChat, "alpha")} {
		t.Run(name, func(t *testing.T) {
			s := &timedOut{down: true, unsure: true}
			r, h := timedOutRig(t, s)
			r.a.SetHarnessBrain(NewHarnessBrain(s, "k", "agent", &brainFunc{f: func(string) (string, []karmahelper.ToolCallRecord, error) {
				return "", nil, errors.New("all models failed")
			}}))
			r.send(evt)
			r.waitIdle()
			if n := s.times(); n != 1 {
				t.Errorf("its turn ran %d times", n)
			}
			if said := h.all(); len(said) != 1 {
				t.Errorf("told %q, want one notice", said)
			}
		})
	}
}
