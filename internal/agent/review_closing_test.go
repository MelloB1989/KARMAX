package agent

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

// lateThenFallback is a session whose turn runs out of time; its answer comes
// after the call, at lateAt, while the fallback answers in fallAt.
type lateThenFallback struct {
	lateAt time.Duration
	gave   chan struct{}
	runs   atomic.Int32
}

func (s *lateThenFallback) Send(ctx context.Context, _, _, p string) (HarnessTurn, error) {
	if p == laneProbePrompt {
		return HarnessTurn{Available: true, Text: "OK"}, nil
	}
	if s.runs.Add(1) > 1 {
		return HarnessTurn{Available: true, Text: "run again"}, nil
	}
	late := LateReplyFrom(ctx)
	go func() {
		defer close(s.gave)
		time.Sleep(s.lateAt)
		late(HarnessTurn{Available: true, Text: "the session's answer"})
	}()
	return HarnessTurn{TimedOut: true}, errors.New("harness turn timed out after 10m")
}

// Review (closing, item 1, the fallback): the session runs out of time, the
// fallback answers, and the session's own answer arrives late. The operator's
// chat hears one answer, and is not also told the message failed.
func TestReviewClosingFallbackAndALateAnswer(t *testing.T) {
	for name, c := range map[string]struct{ lateAt, fallAt, sendTakes time.Duration }{
		"late answer while the fallback works":       {lateAt: 50 * time.Millisecond, fallAt: 400 * time.Millisecond},
		"late answer after the fallback":             {lateAt: 400 * time.Millisecond, fallAt: 10 * time.Millisecond},
		"late answer still sending as it falls back": {lateAt: 50 * time.Millisecond, fallAt: 150 * time.Millisecond, sendTakes: 500 * time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			h := &heard{}
			r := laneAgent(t, "0s", func(a *Agent) {
				h.listen(a)
				prev := a.commsSend
				a.SetCommsSend(func(ch, to, text string) error {
					if text == "the session's answer" {
						time.Sleep(c.sendTakes)
					}
					return prev(ch, to, text)
				})
			})
			s := &lateThenFallback{lateAt: c.lateAt, gave: make(chan struct{})}
			fb := &brainFunc{f: func(string) (string, []karmahelper.ToolCallRecord, error) {
				time.Sleep(c.fallAt)
				return "the fallback's answer", nil, nil
			}}
			r.a.SetHarnessBrain(NewHarnessBrain(s, "k", "agent", fb))
			e := says(operatorChat, "alpha")
			r.send(e)
			r.waitIdle()
			<-s.gave
			time.Sleep(300*time.Millisecond + c.sendTakes)
			r.waitIdle()
			got := r.ledger(operatorChat)
			t.Logf("runs %d, op chat %q, told %q, st %v", s.runs.Load(), got, h.all(), r.statuses([]bus.Event{e}))
			if len(got) != 1 {
				t.Errorf("the operator's chat heard %d answers: %q", len(got), got)
			}
		})
	}
}
