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

// picky is a session whose turns run out of time when their prompt carries
// "slow", and answer otherwise. The model always answers a probe.
type picky struct {
	mu    sync.Mutex
	asked int
	late  *HarnessTurn
}

func (s *picky) Send(ctx context.Context, _, _, p string) (HarnessTurn, error) {
	if p == laneProbePrompt {
		return HarnessTurn{Available: true, Text: "OK"}, nil
	}
	s.mu.Lock()
	s.asked++
	late := s.late
	s.mu.Unlock()
	if !strings.Contains(p, "Detail: slow") {
		return HarnessTurn{Available: true, Text: "the answer"}, nil
	}
	if late != nil {
		LateReplyFrom(ctx)(*late)
	}
	return HarnessTurn{TimedOut: true}, errors.New("harness turn timed out after 10m")
}

func (r *laneRig) settleOne(e bus.Event) {
	r.t.Helper()
	for range 300 {
		st := r.statuses([]bus.Event{e})
		if st[store.TurnFailed]+st[store.TurnOK] == 1 || r.a.laneSet().outNow() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Review: two turns run out of time, one goes through, two more run out of
// time. Not three in a row: no outage.
func TestReviewRanOut2AGoodTurnClearsTheCount(t *testing.T) {
	s := &picky{}
	h := &heard{}
	r := laneAgent(t, "0s", h.listen)
	t.Cleanup(func() { _ = r.a.Stop(); r.a.laneSet().wait(5 * time.Second) })
	r.a.SetHarnessBrain(NewHarnessBrain(s, "k", "agent", nil))
	for i, text := range []string{"slow", "slow", "fine", "slow", "slow"} {
		e := posted(fmt.Sprintf("c-%d", i), text)
		r.send(e)
		r.settleOne(e)
		r.waitIdle()
	}
	if r.a.laneSet().outNow() {
		t.Errorf("an outage after a good turn between two pairs of timeouts; heard %q", h.all())
	}
}

// Review: three slow turns make an outage while the model answers. The
// operator's quick message then waits only until the next check.
func TestReviewRanOut2AQuickMessageInAnOutageByTurnsIsAnswered(t *testing.T) {
	s := &picky{}
	h := &heard{}
	r := laneAgent(t, "0s", h.listen)
	t.Cleanup(func() { _ = r.a.Stop(); r.a.laneSet().wait(5 * time.Second) })
	r.a.SetHarnessBrain(NewHarnessBrain(s, "k", "agent", nil))
	for i := range laneLoneFails {
		e := posted(fmt.Sprintf("c-%d", i), "slow")
		r.send(e)
		r.settleOne(e)
	}
	r.waitOut(true)
	q := says(operatorChat, "fine")
	r.send(q)
	for range 10 {
		r.clock.advance(laneProbeMax)
		time.Sleep(30 * time.Millisecond)
	}
	r.waitOut(false)
	r.waitIdle()
	if st := r.statuses([]bus.Event{q}); st[store.TurnOK] != 1 {
		t.Errorf("the quick message is %v; heard %q", st, h.all())
	}
}

// Review: a timed-out turn whose late answer came while its session closed
// (ToldEnd) was answered. With a fallback that works, it must not be answered
// again by the fallback.
func TestReviewRanOut2ALateAnswerIsNotFollowedByTheFallback(t *testing.T) {
	s := &timedOut{down: true, late: &HarnessTurn{Available: true, Text: "the late answer"}}
	r, _ := timedOutRig(t, s)
	var fell atomic.Int32
	r.a.SetHarnessBrain(NewHarnessBrain(s, "k", "agent", &brainFunc{f: func(string) (string, []karmahelper.ToolCallRecord, error) {
		fell.Add(1)
		return "the fallback's answer", nil, nil
	}}))
	e := says(operatorChat, "alpha")
	r.send(e)
	r.waitIdle()
	if n := fell.Load(); n != 0 {
		t.Errorf("the fallback ran %d times for a message already answered late; chat %q", n, r.ledger(operatorChat))
	}
	if got := r.ledger(operatorChat); len(got) != 1 {
		t.Errorf("answered with %q", got)
	}
}
