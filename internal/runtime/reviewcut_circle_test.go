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
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// actsThenIsCut is a session that sends to its chat and is then cut off.
type actsThenIsCut struct {
	sent atomic.Int32
	in   chan circle.Circle
}

func (s *actsThenIsCut) Send(ctx context.Context, _, _, _ string) (agent.HarnessTurn, error) {
	s.sent.Add(1)
	written(ctx)
	c, _ := circle.From(ctx)
	s.in <- c
	<-ctx.Done()
	return agent.HarnessTurn{NoFallback: true, ToolCalls: []agent.HarnessToolCall{{Name: "mcp__karmax__comms_send"}}}, ctx.Err()
}

// Review: a workflow asks for a group, the group's session sends its answer and
// a stop cuts it off. The operator is told not to repeat it, so the next start
// must not repeat it either.
func TestReviewACutQuestionOfAnotherCircleThatActedIsNotAskedAgain(t *testing.T) {
	gateOn(t)
	s := &actsThenIsCut{in: make(chan circle.Circle, 9)}
	start := func(ctx context.Context, rt *KarmaxRuntime) {
		rt.loopDefaultAgent, rt.bus, rt.memory = "a", bus.NewLog(rt.store, "", zap.NewNop()), memory.NewFactory(t.TempDir(), rt.store, zap.NewNop())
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
	l := loopkit.Loop{Name: "chat-monitor", Run: func(ctx context.Context, k loopkit.Kit) error {
		_, err := k.Ask(ctx, "answer the group")
		return err
	}}
	trig := groupMessage("ev-cut")
	trig.Payload["channel_type"], trig.Payload["karmax_channel_id"], trig.Payload["audience"] = "whatsapp", "wa", "group"

	before := loopRuntime(t)
	ctx, stop := context.WithCancel(t.Context())
	start(ctx, before)
	if err := before.ownLoopTrigger(l.Name, trig); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() { before.runLoopDurable(ctx, l, trig, 1); close(ended) }()
	select {
	case c := <-s.in:
		if c.Own() {
			t.Fatal("it ran as the operator's")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("never asked")
	}
	stop()
	<-ended
	notes, _ := before.store.ListNotifications(9)
	for _, n := range notes {
		t.Logf("told: %s: %s", n.Title, n.Body)
	}

	rt := restartWith(t, before, l)
	again, end := context.WithCancel(t.Context())
	defer end()
	start(again, rt)
	rt.replayLoopTriggers(again)
	time.Sleep(500 * time.Millisecond)
	if n := s.sent.Load(); n != 1 {
		t.Errorf("the group was answered %d times; trigger %+v", n, triggerStatus(t, rt, l.Name, "ev-cut").Status)
	}
	end()
	time.Sleep(100 * time.Millisecond)
}
