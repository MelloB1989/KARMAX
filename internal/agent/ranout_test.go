package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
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
		"an alert":      func() bus.Event { return alarm("cpu", false) },
		"a job": func() bus.Event {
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

// Turn after turn runs out of time, though the model answers: that is an
// outage like any other, so the operator is not told of each.
func TestTurnsThatKeepRunningOutOfTimeAreNotEachToldOf(t *testing.T) {
	for _, unsure := range []bool{false, true} {
		s := &timedOut{slow: true, unsure: unsure}
		r, h := timedOutRig(t, s)
		const events = 8
		var evs []bus.Event
		for i := range events {
			e := posted(fmt.Sprintf("chat-%d", i), "alpha")
			evs = append(evs, e)
			r.send(e)
			for range 200 { // closed, or left to wait
				if r.statuses([]bus.Event{e})[store.TurnFailed] == 1 || r.a.laneSet().outNow() {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
		}
		r.waitOut(true)
		if n := len(h.all()); n > laneLoneFails+1 {
			t.Errorf("unsure %v: told %d times of %d events: %q", unsure, n, events, h.all())
		}
		s.works()
		for range 20 {
			r.clock.advance(laneProbeMax)
			time.Sleep(20 * time.Millisecond)
		}
		r.waitOut(false)
		r.waitIdle()
		if n := len(h.all()); n > laneLoneFails+2 {
			t.Errorf("unsure %v: told %d times in all: %q", unsure, n, h.all())
		}
		all := strings.Join(h.all(), "\n")
		st := r.statuses(evs)
		if st[store.TurnOK]+st[store.TurnFailed] != events || st[store.TurnFailed] < laneLoneFails {
			t.Errorf("unsure %v: %v", unsure, st)
		}
		if !strings.Contains(all, "It works again") {
			t.Errorf("not told of the end: %q", all)
		}
	}
}

func (l *lanes) outNow() bool { l.mu.Lock(); defer l.mu.Unlock(); return l.out != nil }

// The process dies at a step of a turn that runs out of time. At the next
// start its event is handled, or the operator hears that it was not; and one
// that may have acted, once that is known, is not run again.
func TestARestartAroundATurnThatRanOutOfTimeLosesNothing(t *testing.T) {
	for _, step := range []string{"in the turn", "in the check", "given-up", "told", "turn-over", "finished"} {
		for _, down := range []bool{false, true} {
			for _, unsure := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, down %v, unsure %v", step, down, unsure), func(t *testing.T) {
					var h heard
					var m atomic.Pointer[mortal]
					r := laneAgent(t, "0s", func(a *Agent) {
						mine := &mortal{laneStore: a.store}
						m.Store(mine)
						a.laneDeps.store, a.laneDeps.step = mine, mine.at
						hear := func(text string) error {
							mine.at("told")
							h.mu.Lock()
							defer h.mu.Unlock()
							h.said = append(h.said, text)
							return nil
						}
						a.SetOperatorReport(hear)
						a.SetStatusSend(func(_, _, text string) error { return hear(text) })
					})
					first := m.Load()
					s := &timedOut{slow: true, down: down, unsure: unsure}
					dies := &dyingSession{timedOut: s, m: first}
					r.a.SetHarnessBrain(NewHarnessBrain(dies, "k", "agent", nil))
					first.arm(step, 0)
					e := posted("ana", "alpha")
					r.send(e)
					died := false
					for range 150 {
						if died = first.dead.Load(); died {
							break
						}
						time.Sleep(10 * time.Millisecond)
					}
					if !died { // this step is not one of this case
						first.dead.Store(true)
					}
					before := s.times()
					told := len(h.all())
					r.noEngine = true // or the rig's own session may take the event before s is in place
					r.reboot()
					s.works()
					r.a.SetHarnessBrain(NewHarnessBrain(s, "k", "agent", nil))
					_ = r.a.Send(e) // the bus may hand it over again
					for range 10 {
						r.clock.advance(laneProbeMax)
						time.Sleep(20 * time.Millisecond)
					}
					r.waitIdle()
					again := s.times() - before
					notes, _ := r.st.ListNotifications(20)
					if again > 1 {
						t.Errorf("run %d times after the restart", again)
					}
					if again == 0 && told == 0 && len(h.all()) == 0 && len(notes) == 0 {
						t.Error("not run again, and nobody told")
					}
					// Not when it was stopped before that step: a slow machine may not
					// have begun the turn by then, and nothing is known of it.
					if known := died && step != "in the turn" && step != "in the check"; unsure && known && again != 0 {
						t.Error("it may have acted, and was run again")
					}
					t.Logf("died %v, again %d, told %d+%d, notes %d", died, again, told, len(h.all())-told, len(notes))
				})
			}
		}
	}
}

// dyingSession is a session whose process can die while it runs, or is asked.
type dyingSession struct {
	*timedOut
	m *mortal
}

func (d *dyingSession) Send(ctx context.Context, a, b, p string) (HarnessTurn, error) {
	if p == laneProbePrompt {
		d.m.at("in the check")
	} else {
		d.m.at("in the turn")
	}
	return d.timedOut.Send(ctx, a, b, p)
}

// A late answer and the decision to run its message again come at the same
// moment: exactly one of the two happens.
func TestALateAnswerAndAnotherRunExcludeEachOther(t *testing.T) {
	r, _ := timedOutRig(t, &timedOut{})
	l := r.a.laneSet()
	for i := range 2000 {
		b := &turnBatch{id: fmt.Sprintf("batch-%d", i)}
		var said atomic.Bool
		late := r.a.lateReplyIn(turnInput{batch: b}, func(t HarnessTurn) { said.Store(!t.Failed) })
		var again bool
		var wg sync.WaitGroup
		wg.Go(func() { late(HarnessTurn{Available: true, Text: "the late answer"}) })
		wg.Go(func() { again = l.toRunAgain(b) })
		wg.Wait()
		if said.Load() == again {
			t.Fatalf("said %v, run again %v", said.Load(), again)
		}
	}
}

// closingSession runs out of time, and its late answer is on its way to the
// chat, which takes a while, when the process stops or dies.
type closingSession struct{ *timedOut }

// The process stops, or dies, while a late answer is being said: the chat has
// that one answer, and the message is not run again.
func TestARestartWhileALateAnswerIsSaidDoesNotRunItAgain(t *testing.T) {
	for _, how := range []string{"stopped as it is sent", "killed after it was sent", "killed before it was sent"} {
		t.Run(how, func(t *testing.T) {
			var sends atomic.Int32
			sending, goOn := make(chan struct{}, 1), make(chan struct{})
			r := laneAgent(t, "0s", nil)
			first := &mortal{laneStore: r.st}
			r.a.laneSet().st = first
			old := r.a
			r.a.SetCommsSend(func(_, chat, text string) error {
				time.Sleep(1100 * time.Millisecond) // no turn runs out of time in the second it began
				if how == "killed before it was sent" {
					sending <- struct{}{}
					<-goOn
					return errors.New("the process is dead")
				}
				sends.Add(1)
				m := store.StoredChannelMessage{ID: "late-1", ChannelID: chat, ChannelType: "whatsapp", SenderID: "a",
					Content: text, Direction: "outbound", CreatedAt: time.Now()}
				if err := r.st.SaveChannelMessage(m); err != nil {
					return err
				}
				sending <- struct{}{}
				<-goOn
				return nil
			})
			s := &timedOut{slow: true, late: &HarnessTurn{Available: true, Text: "the late answer"}}
			r.a.SetHarnessBrain(NewHarnessBrain(closingSession{s}, "k", "agent", nil))
			e := says(operatorChat, "alpha")
			r.send(e)
			<-sending
			if strings.HasPrefix(how, "stopped") {
				stopped := make(chan error, 1)
				go func() { stopped <- old.Stop() }()
				time.Sleep(100 * time.Millisecond)
				close(goOn)
				if err := <-stopped; err != nil {
					t.Fatal(err)
				}
				old.laneSet().wait(5 * time.Second)
			} else {
				first.dead.Store(true)
				defer close(goOn)
			}
			s.works()
			// Both before its turns start: one may be taken up at once.
			r.noEngine = true
			r.prepare = func(a *Agent) { a.SetCommsSend(func(_, _, _ string) error { sends.Add(1); return nil }) }
			r.boot()
			r.a.SetHarnessBrain(NewHarnessBrain(s, "k", "agent", nil))
			for range 5 {
				r.clock.advance(laneProbeMax)
				time.Sleep(20 * time.Millisecond)
			}
			r.waitIdle()
			if n := sends.Load(); n != 1 {
				t.Errorf("answered %d times", n)
			}
			want := 1
			if how == "killed before it was sent" {
				want = 2 // nothing had left: the next process answers
			}
			if n := s.times(); n != want {
				t.Errorf("run %d times, want %d", n, want)
			}
		})
	}
}

// The session hands the request to a task as its time runs out, and then
// finishes: one task has it, and gets the rest of the turn.
func TestARequestThatBecameATaskAsItsSessionClosedHasOneOwner(t *testing.T) {
	for _, fallback := range []bool{false, true} {
		t.Run(fmt.Sprintf("fallback %v", fallback), func(t *testing.T) {
			o := &fakeOwner{late: map[string][]HarnessTurn{}}
			r, h := timedOutRig(t, &timedOut{})
			r.a.SetTaskOwner(o)
			var fell atomic.Int32
			var back Brain
			if fallback {
				back = &brainFunc{f: func(string) (string, []karmahelper.ToolCallRecord, error) { fell.Add(1); return "again", nil, nil }}
			}
			r.a.SetHarnessBrain(NewHarnessBrain(handsOver{}, "k", "agent", back))
			e := says(operatorChat, "write the report")
			r.send(e)
			r.waitIdle()
			eventually(t, "the task has the rest", func() bool { o.mu.Lock(); defer o.mu.Unlock(); return len(o.late) > 0 })
			o.mu.Lock()
			defer o.mu.Unlock()
			for _, x := range o.handoffs {
				if x.Request.ID != e.ID {
					t.Errorf("handed over as %q, which would be another task", x.Request.ID)
				}
			}
			if fell.Load() != 0 || len(h.all()) != 0 || len(o.late) != 1 {
				t.Errorf("the fallback ran %d times, told %q, late results %v", fell.Load(), h.all(), o.late)
			}
			if st := r.statuses([]bus.Event{e}); st[store.TurnFailed] != 0 {
				t.Errorf("it is %v", st)
			}
		})
	}
}

// handsOver has a task take the request while its session closes.
type handsOver struct{}

func (handsOver) Send(ctx context.Context, _, _, _ string) (HarnessTurn, error) {
	RequestFrom(ctx).TakenBy("req-" + RequestFrom(ctx).ID)
	go LateReplyFrom(ctx)(HarnessTurn{Available: true, Text: "I am on it"})
	return HarnessTurn{TimedOut: true, Unsure: true}, errors.New("harness turn timed out after 10m")
}
