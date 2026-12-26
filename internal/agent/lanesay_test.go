package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/identity"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
	"go.uber.org/zap"
)

const (
	ofSession  = "the session's answer"
	ofFallback = "the fallback's answer"
)

// lateOnCue is a session that runs out of time and gives its answer when told.
type lateOnCue struct {
	cue, gave chan struct{}
	runs      int
}

func (s *lateOnCue) Send(ctx context.Context, _, _, p string) (HarnessTurn, error) {
	if p == laneProbePrompt {
		return HarnessTurn{Available: true, Text: "OK"}, nil
	}
	s.runs++
	late := LateReplyFrom(ctx)
	go func() {
		defer close(s.gave)
		<-s.cue
		late(HarnessTurn{Available: true, Text: ofSession})
	}()
	return HarnessTurn{TimedOut: true}, errors.New("harness turn timed out after 10m")
}

// The fallback and the session both have an answer to one message. Whoever
// says its own first, the other's goes only if that send failed for sure.
func TestOneOfTwoAnswersIsSaid(t *testing.T) {
	down := fmt.Errorf("bridge down: %w", comms.ErrRejected)
	for name, c := range map[string]struct {
		first  string
		err    error // of the first send
		hangs  bool  // and it does not come back in time
		both   error // of the second one
		said   []string
		ok     bool
		notice string
	}{
		"the late one is said":                 {first: ofSession, said: []string{ofSession}, ok: true},
		"the late one fails":                   {first: ofSession, err: down, said: []string{ofSession, ofFallback}, ok: true},
		"the late one hangs":                   {first: ofSession, hangs: true, said: []string{ofSession}, notice: ofSession},
		"the fallback's is said":               {first: ofFallback, said: []string{ofFallback}, ok: true},
		"the fallback's fails":                 {first: ofFallback, err: down, said: []string{ofFallback, ofSession}, ok: true},
		"the fallback's hangs, and then fails": {first: ofFallback, hangs: true, err: down, said: []string{ofFallback}, notice: ofFallback},
		"both fail":                            {first: ofSession, err: down, both: down, said: []string{ofSession, ofFallback}, notice: ofFallback},
	} {
		t.Run(name, func(t *testing.T) {
			h, sent := &heard{}, &heard{}
			s := &lateOnCue{cue: make(chan struct{}), gave: make(chan struct{})}
			firstOut, free := make(chan struct{}), make(chan struct{})
			r := laneAgent(t, "0s", func(a *Agent) {
				h.listen(a)
				a.SetCommsSend(func(_, _, text string) error {
					if text != ofSession && text != ofFallback {
						return nil
					}
					sent.mu.Lock()
					sent.said = append(sent.said, text)
					sent.mu.Unlock()
					if text != c.first {
						return c.both
					}
					close(firstOut)
					if text == ofFallback {
						close(s.cue)
					}
					<-free
					return c.err
				})
			})
			l := r.a.laneSet()
			if c.hangs {
				l.sayMax = 200 * time.Millisecond
			}
			r.a.SetHarnessBrain(NewHarnessBrain(s, "k", "agent", &brainFunc{f: func(string) (string, []karmahelper.ToolCallRecord, error) {
				if c.first == ofSession {
					close(s.cue)
					<-firstOut
				}
				return ofFallback, nil, nil
			}}))
			go func() {
				<-firstOut
				time.Sleep(300 * time.Millisecond) // the other one waits by now
				if c.hangs {
					time.Sleep(400 * time.Millisecond)
				}
				close(free)
			}()
			e := says(operatorChat, "alpha")
			r.send(e)
			r.waitIdle()
			<-s.gave
			r.waitIdle()
			if got := sent.all(); !slices.Equal(got, c.said) {
				t.Errorf("sent %q, want %q", got, c.said)
			}
			if st := r.statuses([]bus.Event{e}); (st[store.TurnOK] == 1) != c.ok || s.runs != 1 {
				t.Errorf("closed as %v, run %d times", st, s.runs)
			}
			said := h.all()
			if c.ok && len(said) != 0 || !c.ok && (len(said) != 1 || !strings.Contains(said[0], c.notice)) {
				t.Errorf("told %q, want one with %q: %v", said, c.notice, !c.ok)
			}
		})
	}
}

// The operator speaks to KARMAX in a chat of others, and the late answer cannot
// be sent there. That is for the operator alone: no notice goes into that chat.
// (What others themselves write is for the loops: no turn answers it.)
func TestALateAnswerToAnotherThatFailsIsToldToTheOperator(t *testing.T) {
	for _, when := range []string{"as its session closes", "after the call"} {
		t.Run(when, func(t *testing.T) {
			theirs, reports := &heard{}, &heard{}
			note := func(h *heard, s string) error {
				h.mu.Lock()
				defer h.mu.Unlock()
				h.said = append(h.said, s)
				return nil
			}
			r := laneAgent(t, "0s", func(a *Agent) {
				a.SetCommsSend(func(_, to, text string) error {
					if text == "the answer" {
						return errors.New("bridge down")
					}
					return note(theirs, to+": "+text)
				})
				a.SetStatusSend(func(_, to, text string) error { return note(theirs, to+": "+text) })
				people, err := identity.NewPeople(identity.ModeOn, identity.New("", []string{opNumber}), a.store, zap.NewNop())
				if err != nil {
					t.Fatal(err)
				}
				a.SetPeople(people)
				a.SetOperatorReport(func(s string) error { return note(reports, s) })
			})
			s := &endsWith{when: when, with: HarnessTurn{Available: true, Text: "the answer"}, gave: make(chan struct{})}
			r.a.SetHarnessBrain(NewHarnessBrain(s, "k", "agent", nil))
			e := inGroup(otherGroup, opNumber, "alpha")
			e.Payload["addressed_to_us"] = true
			if r.a.isOperatorMessage(e) || r.a.leftToLoops(e) {
				t.Fatal("not a message a turn answers in a chat of others")
			}
			r.send(e)
			r.waitIdle()
			if n := s.runs.Load(); n != 1 {
				t.Fatalf("the model was asked %d times", n)
			}
			if when == "after the call" {
				<-s.gave
			}
			if got := theirs.all(); len(got) != 0 {
				t.Errorf("their chat was told %q", got)
			}
			if st := r.statuses([]bus.Event{e}); st[store.TurnOK] != 0 {
				t.Errorf("closed as %v", st)
			}
			if got := reports.all(); len(got) != 1 {
				t.Errorf("the operator was told %q", got)
			} else if when != "after the call" && !strings.Contains(got[0], "the answer") {
				t.Errorf("told %q, without the answer", got[0])
			}
		})
	}
}

// A turn that panics is closed as any other that nobody can say the end of:
// one notice, with the answer if there was one, and nothing is done again.
func TestATurnThatPanicsIsToldOfOnce(t *testing.T) {
	for name, c := range map[string]struct{ in, notice string }{
		"in its model":               {"model", "the model broke"},
		"as its answer is sent":      {"send", ofFallback},
		"as its late answer is sent": {"late send", ofSession},
	} {
		t.Run(name, func(t *testing.T) {
			h, runs := &heard{}, 0
			r := laneAgent(t, "0s", func(a *Agent) {
				h.listen(a)
				a.SetCommsSend(func(_, _, text string) error {
					if text == ofFallback || text == ofSession {
						panic("the transport broke")
					}
					return nil
				})
			})
			answer := &brainFunc{f: func(string) (string, []karmahelper.ToolCallRecord, error) {
				if runs++; c.in == "model" {
					panic("the model broke")
				}
				return ofFallback, nil, nil
			}}
			if r.a.SetHarnessBrain(answer); c.in == "late send" {
				s := &endsWith{when: "as its session closes", with: HarnessTurn{Available: true, Text: ofSession}, gave: make(chan struct{})}
				r.a.SetHarnessBrain(NewHarnessBrain(s, "k", "agent", nil))
			}
			e := says(operatorChat, "alpha")
			r.send(e)
			r.waitIdle()
			if said := h.all(); len(said) != 1 || !strings.Contains(said[0], c.notice) {
				t.Errorf("told %q, want one notice with %q", said, c.notice)
			}
			if st := r.statuses([]bus.Event{e}); st[store.TurnOK] != 0 || runs > 1 {
				t.Errorf("closed as %v, run %d times", st, runs)
			}
		})
	}
}

// heldTwice is a session whose first run hangs with the model down, and whose
// answer to it comes while the second run is at work.
type heldTwice struct {
	mu    sync.Mutex
	down  bool
	runs  int
	first func(HarnessTurn)
}

func (s *heldTwice) Send(ctx context.Context, _, _, p string) (HarnessTurn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p == laneProbePrompt {
		if s.down {
			return HarnessTurn{}, errors.New("no model")
		}
		return HarnessTurn{Available: true, Text: "OK"}, nil
	}
	if s.runs++; s.runs == 1 {
		s.first = LateReplyFrom(ctx)
		return HarnessTurn{TimedOut: true}, errors.New("harness turn timed out after 10m")
	}
	s.first(HarnessTurn{Available: true, Text: "of the first run"})
	return HarnessTurn{Available: true, Text: "of the second run"}, nil
}

// A turn taken up again after a restart is held back, as the model is down, and
// runs once more as the same turn. What the session of its first run says then
// is not the second run's answer.
func TestALateAnswerBelongsToItsOwnRun(t *testing.T) {
	h := &heard{}
	r := laneAgent(t, "0s", h.listen) // its notices are no answers
	r.session.mu.Lock()
	r.session.gate = make(chan struct{}) // it is at work when the process stops
	r.session.mu.Unlock()
	e := says(operatorChat, "alpha")
	r.send(e)
	eventually(t, "it is at work", func() bool { return len(r.session.turns()) == 1 })
	s := &heldTwice{down: true}
	r.noEngine = true
	r.rebootStopped()
	r.a.SetHarnessBrain(NewHarnessBrain(s, "k", "agent", nil))
	r.waitOut(true)
	s.mu.Lock()
	s.down = false
	s.mu.Unlock()
	eventually(t, "it runs again", func() bool {
		r.clock.advance(time.Minute)
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.runs > 1
	})
	r.waitIdle()
	var got []string
	for _, x := range r.ledger(operatorChat) {
		if strings.Contains(x, "of the ") {
			got = append(got, x)
		}
	}
	if want := []string{operatorChat + ": of the second run"}; !slices.Equal(got, want) {
		t.Errorf("the chat has %q, want %q", got, want)
	}
	if st := r.statuses([]bus.Event{e}); st[store.TurnOK] != 1 {
		t.Errorf("closed as %v", st)
	}
}

// A message that does not say which channel it came by cannot be answered: the
// operator is told, with the answer, whether it came in time or late.
func TestAnAnswerWithNoChannelToGoByIsTold(t *testing.T) {
	for _, when := range []string{"in time", "as its session closes"} {
		t.Run(when, func(t *testing.T) {
			h := &heard{}
			r := laneAgent(t, "0s", h.listen)
			with := HarnessTurn{Available: true, Text: "the answer"}
			if when == "in time" {
				r.a.SetHarnessBrain(&brainFunc{f: func(string) (string, []karmahelper.ToolCallRecord, error) { return with.Text, nil, nil }})
			} else {
				r.a.SetHarnessBrain(NewHarnessBrain(&endsWith{when: when, with: with, gave: make(chan struct{})}, "k", "agent", nil))
			}
			e := says(operatorChat, "alpha")
			delete(e.Payload, "karmax_channel_id")
			r.send(e)
			r.waitIdle()
			if said := h.all(); len(said) != 1 || !strings.Contains(said[0], with.Text) {
				t.Errorf("told %q, want one notice with the answer", said)
			}
			if st := r.statuses([]bus.Event{e}); st[store.TurnOK] != 0 {
				t.Errorf("closed as %v", st)
			}
		})
	}
}
