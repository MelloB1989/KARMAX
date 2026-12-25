package runtime

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// circleSession counts the turns it is given and ends each as end says.
type circleSession struct {
	asked atomic.Int32
	end   func(ctx context.Context) (agent.HarnessTurn, error)
}

func (s *circleSession) Send(ctx context.Context, _, _, _ string) (agent.HarnessTurn, error) {
	s.asked.Add(1)
	return s.end(ctx)
}

// startAsker starts on rt an agent whose sessions are s.
func startAsker(t *testing.T, ctx context.Context, rt *KarmaxRuntime, s agent.HarnessSender) {
	t.Helper()
	rt.loopDefaultAgent, rt.bus = "a", bus.NewLog(rt.store, "", zap.NewNop())
	rt.memory = memory.NewFactory(t.TempDir(), rt.store, zap.NewNop())
	rt.agents = agent.NewRegistry(rt.bus, rt.store, zap.NewNop())
	a, err := rt.agents.Register(agent.AgentDef{ID: "a"}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.SetHarnessBrain(agent.NewHarnessBrain(s, "agent:a", "agent", nil))
	a.SetCircles(true)
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
}

func askingLoop() loopkit.Loop {
	return loopkit.Loop{Name: "chat-monitor", Run: func(ctx context.Context, k loopkit.Kit) error {
		_, err := k.Ask(ctx, "answer the group")
		return err
	}}
}

func groupTrigger(id string) loopkit.Trigger {
	trig := groupMessage(id)
	trig.Payload["channel_type"], trig.Payload["karmax_channel_id"], trig.Payload["audience"] = "whatsapp", "wa", "group"
	return trig
}

// abandoned counts the notices that a run was cut off and is not run again.
func abandoned(t *testing.T, rt *KarmaxRuntime) (n int) {
	t.Helper()
	notes, err := rt.store.ListNotifications(20)
	if err != nil {
		t.Fatal(err)
	}
	for _, note := range notes {
		if note.Kind == "abandoned" {
			n++
		}
	}
	return n
}

// Killed with no chance to write anything, between what the group's session
// sent and any word of it: the question is not put again, and that is told once.
func TestAKilledQuestionOfAnotherCircleIsNotAskedAgain(t *testing.T) {
	gateOn(t)
	sent, dead := make(chan struct{}, 9), make(chan struct{})
	s := &circleSession{end: func(context.Context) (agent.HarnessTurn, error) {
		sent <- struct{}{}
		<-dead // the process is gone: nothing after this line of it runs
		return agent.HarnessTurn{Available: true}, nil
	}}
	before := loopRuntime(t)
	startAsker(t, t.Context(), before, s)
	l, trig := askingLoop(), groupTrigger("ev-killed")
	if err := before.ownLoopTrigger(l.Name, trig); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() { before.runLoopDurable(t.Context(), l, trig, 1); close(ended) }()
	<-sent

	for range 2 { // and not at the start after that either
		rt := restartWith(t, before, l)
		startAsker(t, t.Context(), rt, s)
		rt.startedAt = time.Now()
		rt.resumeInterruptedRuns() // the dead run's lease goes with it
		rt.replayLoopTriggers(t.Context())
	}
	time.Sleep(300 * time.Millisecond)
	if n, told := s.asked.Load(), abandoned(t, before); n != 1 || told != 1 {
		t.Errorf("asked %d times, told %d times", n, told)
	}
	if st := triggerStatus(t, before, l.Name, "ev-killed").Status; st != store.LoopTriggerDone {
		t.Errorf("the trigger is %s", st)
	}
	close(dead)
	<-ended
}

// What a question that ended leaves behind: one that did nothing is put again,
// one that acted or may have is not, whether a stop or a failure ended it.
func TestWhatAQuestionOfAnotherCircleLeaves(t *testing.T) {
	gateOn(t)
	sends := []agent.HarnessToolCall{{Name: "mcp__karmax__comms_send"}}
	for name, c := range map[string]struct {
		turn   agent.HarnessTurn
		stop   bool
		status string
		told   int
	}{
		"stopped, did nothing": {agent.HarnessTurn{}, true, store.LoopTriggerRetry, 0},
		"stopped, acted":       {agent.HarnessTurn{ToolCalls: sends}, true, store.LoopTriggerDone, 1},
		"stopped, unsure":      {agent.HarnessTurn{Unsure: true}, true, store.LoopTriggerDone, 1},
		"failed, did nothing":  {agent.HarnessTurn{}, false, store.LoopTriggerRetry, 0},
		"failed, acted":        {agent.HarnessTurn{ToolCalls: sends}, false, store.LoopTriggerDone, 1},
		"failed, unsure":       {agent.HarnessTurn{Unsure: true}, false, store.LoopTriggerDone, 1},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			c.turn.NoFallback = true
			s := &circleSession{end: func(ctx context.Context) (agent.HarnessTurn, error) {
				if c.stop {
					stop()
					<-ctx.Done()
				}
				return c.turn, context.Canceled
			}}
			rt := loopRuntime(t)
			startAsker(t, ctx, rt, s)
			l, trig := askingLoop(), groupTrigger("ev")
			if err := rt.ownLoopTrigger(l.Name, trig); err != nil {
				t.Fatal(err)
			}
			rt.runLoopDurable(ctx, l, trig, 1)
			row := triggerStatus(t, rt, l.Name, "ev")
			if told := abandoned(t, rt); row.Status != c.status || row.Acted != (c.told == 1) || told != c.told {
				t.Errorf("trigger %s, acted %v, told %d times", row.Status, row.Acted, told)
			}
		})
	}
}

// A loop's own session with a group is under the same rule as its Ask.
func TestALoopsSessionWithAGroupCountsAsActedWhileItRuns(t *testing.T) {
	gateOn(t)
	r := newCircleRig(t, fakeLogin, false)
	rt := loopRuntime(t)
	rt.harness, rt.circles = r.sender.sup, r.sender.circles
	trig := groupTrigger("ev")
	if err := rt.ownLoopTrigger("chat-monitor", trig); err != nil {
		t.Fatal(err)
	}
	var during store.LoopTrigger
	rt.circles.record = func(context.Context, string, circle.Circle) string {
		during = triggerStatus(t, rt, "chat-monitor", "ev")
		return ""
	}
	k := &loopKit{rt: rt, loopName: "chat-monitor", agentID: "a", trigger: trig, run: &loopRunState{}}
	if _, ran, err := k.Session("s", "chat").Send(t.Context(), "answer the group"); err != nil || !ran {
		t.Fatalf("ran %v: %v", ran, err)
	}
	if after := triggerStatus(t, rt, "chat-monitor", "ev"); !during.Acted || !during.Asked || after.Acted {
		t.Errorf("during %+v, after %+v", during, after)
	}
}

// With KARMAX_PEOPLE off a question marks nothing.
func TestAQuestionMarksNothingWithPeopleOff(t *testing.T) {
	rt := loopRuntime(t)
	var during store.LoopTrigger
	startAsker(t, t.Context(), rt, &circleSession{end: func(context.Context) (agent.HarnessTurn, error) {
		during = triggerStatus(t, rt, "chat-monitor", "ev")
		return agent.HarnessTurn{Available: true, Text: "ok"}, nil
	}})
	a, _ := rt.agents.Get("a")
	a.SetCircles(false)
	l, trig := askingLoop(), groupTrigger("ev")
	if err := rt.ownLoopTrigger(l.Name, trig); err != nil {
		t.Fatal(err)
	}
	rt.runLoopDurable(t.Context(), l, trig, 1)
	if during.Key == "" || during.Acted {
		t.Errorf("during the question: %+v", during)
	}
}
