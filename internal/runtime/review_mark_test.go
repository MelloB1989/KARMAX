package runtime

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/store"
)

// Review: with every session of other circles taken, a question waits for one
// and nothing has been put to anybody. A process killed there did nothing, so
// the message must be answered at the next start, not told as "may have acted".
func TestReviewAQuestionKilledWhileItWaitsForASessionIsAskedAgain(t *testing.T) {
	gateOn(t)
	r := newCircleRig(t, fakeLogin, false)
	rt := loopRuntime(t)
	rt.harness, rt.circles = r.sender.sup, r.sender.circles
	rt.circles.pool.Max = 1
	done, err := rt.circles.pool.Take(t.Context(), "another chat's")
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	trig := groupTrigger("ev")
	if err := rt.ownLoopTrigger("chat-monitor", trig); err != nil {
		t.Fatal(err)
	}
	rt.markTrigger("chat-monitor", trig, store.LoopTriggerRunning, true)
	ctx, stop := context.WithCancel(t.Context())
	k := &loopKit{rt: rt, loopName: "chat-monitor", agentID: "a", trigger: trig, run: &loopRunState{}}
	ended := make(chan struct{})
	go func() { _, _, _ = k.Session("s", "chat").Send(ctx, "answer the group"); close(ended) }()
	defer func() { stop(); <-ended }()
	time.Sleep(500 * time.Millisecond)
	if n := len(spawnsIn(t, r.spawns)); n != 0 {
		t.Fatalf("%d sessions started: it did not wait", n)
	}

	rec := &recordingLoop{}
	next := restartWith(t, rt, rec.loop("chat-monitor"))
	next.replayLoopTriggers(t.Context())
	for until := time.Now().Add(15 * time.Second); len(rec.got()) == 0 && abandoned(t, rt) == 0 && time.Now().Before(until); {
		time.Sleep(10 * time.Millisecond)
	}
	if n, told := len(rec.got()), abandoned(t, rt); n != 1 || told != 0 {
		t.Errorf("answered again %d times, told %d times that it may have acted", n, told)
	}
}

// Review: with KARMAX_PEOPLE off a question that fails, however it ends, leaves
// the trigger as it was before this change: unmarked, to be retried, untold.
func TestReviewPeopleOffAFailedQuestionMarksNothing(t *testing.T) {
	for name, turn := range map[string]agent.HarnessTurn{
		"nothing": {NoFallback: true},
		"unsure":  {NoFallback: true, Unsure: true},
		"acted":   {NoFallback: true, ToolCalls: []agent.HarnessToolCall{{Name: "mcp__karmax__comms_send"}}},
	} {
		t.Run(name, func(t *testing.T) {
			rt := loopRuntime(t)
			var during store.LoopTrigger
			startAsker(t, t.Context(), rt, &circleSession{end: func(context.Context) (agent.HarnessTurn, error) {
				during = triggerStatus(t, rt, "chat-monitor", "ev")
				return turn, errors.New("it broke")
			}})
			a, _ := rt.agents.Get("a")
			a.SetCircles(false)
			l, trig := askingLoop(), groupTrigger("ev")
			if err := rt.ownLoopTrigger(l.Name, trig); err != nil {
				t.Fatal(err)
			}
			rt.runLoopDurable(t.Context(), l, trig, 1)
			after := triggerStatus(t, rt, l.Name, "ev")
			if during.Key == "" || during.Acted || after.Acted || after.Status != store.LoopTriggerRetry || abandoned(t, rt) != 0 {
				t.Errorf("during %+v, after %+v, told %d", during, after, abandoned(t, rt))
			}
		})
	}
}
