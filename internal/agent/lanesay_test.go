package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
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
