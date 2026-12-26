package agent

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

// twoTurns is a session whose first turn runs out of time and gives its answer
// late, while the second turn of the same chat is at work.
type twoTurns struct {
	mu   sync.Mutex
	runs int
	late func(HarnessTurn)
	gave chan struct{}
	// after: the first turn's answer comes once the second has answered.
	after bool
}

func (s *twoTurns) Send(ctx context.Context, _, _, p string) (HarnessTurn, error) {
	if p == laneProbePrompt {
		return HarnessTurn{Available: true, Text: "OK"}, nil
	}
	s.mu.Lock()
	s.runs++
	run := s.runs
	if run == 1 {
		s.late = LateReplyFrom(ctx)
	}
	late := s.late
	s.mu.Unlock()
	if run == 1 {
		return HarnessTurn{TimedOut: true}, errors.New("harness turn timed out after 10m")
	}
	if strings.Contains(p, "bravo") && s.gave != nil && !s.after {
		late(HarnessTurn{Available: true, Text: "the answer to alpha"})
		close(s.gave)
		s.gave = nil
	}
	return HarnessTurn{Available: true, Text: "the answer to bravo"}, nil
}

// The first message's turn runs out of time; the operator writes again, and
// while the second turn is at work the first one's answer comes late and is
// said. The second turn's own answer is then held back as "already answered",
// though what the chat heard answers the first message only: the second gets
// none, and nobody is told.
func TestReview6mALateAnswerToTheLastTurnDoesNotAnswerTheNext(t *testing.T) {
	h := &heard{}
	r := laneAgent(t, "0s", h.listen)
	s := &twoTurns{gave: make(chan struct{})}
	r.a.SetHarnessBrain(NewHarnessBrain(s, "k", "agent", nil))
	alpha := says(operatorChat, "alpha")
	r.send(alpha)
	r.waitIdle()
	gave := s.gave
	bravo := says(operatorChat, "bravo")
	r.send(bravo)
	<-gave
	r.waitIdle()
	var got []string
	for _, x := range r.ledger(operatorChat) {
		if strings.Contains(x, "the answer to") {
			got = append(got, x)
		}
	}
	want := []string{operatorChat + ": the answer to alpha", operatorChat + ": the answer to bravo"}
	if !slices.Equal(got, want) {
		t.Errorf("the chat has %q, want %q; told %q; bravo closed as %v", got, want, h.all(), r.statuses([]bus.Event{bravo}))
	}
}

// As above, but the first turn's answer comes once the second turn's answer
// is in the chat. That answer is not the first message's: it is still said, or
// the operator is told it was not. Being told "it has finished after all" while
// the chat never heard it is an answer lost.
func TestReview6mALateAnswerAfterTheNextTurnAnsweredIsNotLost(t *testing.T) {
	h := &heard{}
	r := laneAgent(t, "0s", h.listen)
	s := &twoTurns{gave: make(chan struct{}), after: true}
	r.a.SetHarnessBrain(NewHarnessBrain(s, "k", "agent", nil))
	alpha := says(operatorChat, "alpha")
	r.send(alpha)
	r.waitIdle()
	before := len(h.all())
	bravo := says(operatorChat, "bravo")
	r.send(bravo)
	r.waitIdle()
	s.mu.Lock()
	late := s.late
	s.mu.Unlock()
	late(HarnessTurn{Available: true, Text: "the answer to alpha"})
	r.waitIdle()
	var got []string
	for _, x := range r.ledger(operatorChat) {
		if strings.Contains(x, "the answer to") {
			got = append(got, x)
		}
	}
	told := h.all()[before:]
	heardAlpha := slices.Contains(got, operatorChat+": the answer to alpha")
	toldOfIt := slices.ContainsFunc(told, func(x string) bool { return strings.Contains(x, "the answer to alpha") })
	if !heardAlpha && !toldOfIt {
		t.Errorf("the answer to alpha went nowhere: the chat has %q, the operator was told %q", got, told)
	}
}

// Both the turn and its session end with no words. Nothing goes to the chat,
// and the operator is told once.
func TestReview6mBothAnswersEmptyAreToldOnce(t *testing.T) {
	h, sent := &heard{}, &heard{}
	s := &lateOnCue{cue: make(chan struct{}), gave: make(chan struct{})}
	r := laneAgent(t, "0s", func(a *Agent) {
		h.listen(a)
		a.SetCommsSend(func(_, _, text string) error {
			sent.mu.Lock()
			sent.said = append(sent.said, text)
			sent.mu.Unlock()
			return nil
		})
	})
	r.a.SetHarnessBrain(NewHarnessBrain(&emptyLate{lateOnCue: s}, "k", "agent", &brainFunc{f: func(string) (string, []karmahelper.ToolCallRecord, error) {
		return "", nil, nil
	}}))
	e := says(operatorChat, "alpha")
	r.send(e)
	r.waitIdle()
	close(s.cue)
	<-s.gave
	r.waitIdle()
	var chat []string
	for _, x := range sent.all() {
		if x != ackMessage {
			chat = append(chat, x)
		}
	}
	if len(chat) != 0 {
		t.Errorf("the chat heard %q", chat)
	}
	if told := h.all(); len(told) != 1 {
		t.Errorf("told %q, want one notice", told)
	}
	if st := r.statuses([]bus.Event{e}); st[store.TurnOK] != 0 {
		t.Errorf("closed as %v", st)
	}
}

// emptyLate is lateOnCue whose late answer has no words. Only its first run
// has a late answer.
type emptyLate struct {
	*lateOnCue
	mu sync.Mutex
}

func (s *emptyLate) Send(ctx context.Context, a, b, p string) (HarnessTurn, error) {
	if p == laneProbePrompt {
		return HarnessTurn{Available: true, Text: "OK"}, nil
	}
	s.mu.Lock()
	s.runs++
	first := s.runs == 1
	s.mu.Unlock()
	timedOut := errors.New("harness turn timed out after 10m")
	late := LateReplyFrom(ctx)
	if !first || late == nil {
		return HarnessTurn{TimedOut: true}, timedOut // a run again has no late answer of its own
	}
	go func() {
		defer close(s.gave)
		<-s.cue
		late(HarnessTurn{Available: true, Text: ""})
	}()
	return HarnessTurn{TimedOut: true}, timedOut
}

// The session's late answer has the word and its send panics while the
// fallback's answer waits for it. Nothing more is said; the operator is told
// once.
func TestReview6mAPanicInTheLateSendWhileTheOtherWaits(t *testing.T) {
	h, sent := &heard{}, &heard{}
	s := &lateOnCue{cue: make(chan struct{}), gave: make(chan struct{})}
	firstOut := make(chan struct{})
	r := laneAgent(t, "0s", func(a *Agent) {
		h.listen(a)
		a.SetCommsSend(func(_, _, text string) error {
			if text != ofSession && text != ofFallback {
				return nil
			}
			sent.mu.Lock()
			sent.said = append(sent.said, text)
			sent.mu.Unlock()
			if text == ofSession {
				close(firstOut)
				time.Sleep(300 * time.Millisecond) // the fallback waits by now
				panic("the transport broke")
			}
			return nil
		})
	})
	r.a.SetHarnessBrain(NewHarnessBrain(s, "k", "agent", &brainFunc{f: func(string) (string, []karmahelper.ToolCallRecord, error) {
		close(s.cue)
		<-firstOut
		return ofFallback, nil, nil
	}}))
	e := says(operatorChat, "alpha")
	r.send(e)
	r.waitIdle()
	<-s.gave
	r.waitIdle()
	if got := sent.all(); !slices.Equal(got, []string{ofSession}) {
		t.Errorf("sent %q, want only the one in doubt", got)
	}
	if told := h.all(); len(told) != 1 {
		t.Errorf("told %q, want one notice of doubt", told)
	}
	if st := r.statuses([]bus.Event{e}); st[store.TurnOK] != 0 {
		t.Errorf("closed as %v", st)
	}
}
