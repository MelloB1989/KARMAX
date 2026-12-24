package runtime

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/comms/commstest"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/workclaim"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// Third independent review of "one matter, one session" (24554542). Each test
// states what should hold and fails where it does not.

func review3Claims(t *testing.T) (*claims, *commstest.Channel) {
	c := newClaims(t, "on", "1") // workRecord installs the real check at the door
	t.Cleanup(func() { comms.SetAnswerCheck(nil) })
	ch := commstest.New("wa", "whatsapp")
	c.rt.comms = comms.NewManager(bus.NewLog(c.rt.store, store.DefaultWorkspace, zap.NewNop()), c.rt.store, zap.NewNop())
	if err := c.rt.comms.Register(ch, "main"); err != nil {
		t.Fatal(err)
	}
	return c, ch
}

func review3Answer(ctx context.Context, who, turn, event string, err error) error {
	return comms.Door(comms.AnsweringIn(comms.AnsweringFor(ctx, who, event), turn), comms.Exit{Way: comms.WayMessage, Target: "dana", Text: "yes, " + turn}, func(context.Context) error { return err })
}

// The orchestrator, as owner, answered dana. An installed workflow then sends
// on the same event, by the kit's own sends (what a recipe's and a wasm
// loop's send step call). Its run's context names the event; the kit drops it.
func TestReview3AWorkflowsSendIsHeldOnceAnswered(t *testing.T) {
	c, ch := review3Claims(t)
	trigger := loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: map[string]any{"event_id": "b1", "event_kind": string(bus.EventCommsMessage)}}
	if err := review3Answer(t.Context(), workclaim.WhoOwner, "turn:o", "b1", nil); err != nil {
		t.Fatal(err)
	}
	ctx := c.rt.loopAnswering(t.Context(), "gchat-watch", trigger)
	if a, ok := comms.AnsweringOf(ctx); !ok || a.Events[0] != "b1" {
		t.Fatalf("setup: the run does not answer b1: %+v", a)
	}
	k := &loopKit{loopName: "gchat-watch", agentID: "main", rt: c.rt, trigger: trigger}
	_ = k.SendWhatsApp(ctx, "dana", "an answer from the workflow")
	if n := len(ch.Sent()); n != 0 {
		t.Errorf("SendWhatsApp: dana is answered twice: %+v", ch.Sent())
	}
	before := len(ch.Sent())
	_ = k.SendTo(ctx, "wa:dana", "", "another answer from the workflow")
	if len(ch.Sent()) != before {
		t.Errorf("SendTo: dana is answered twice: %+v", ch.Sent())
	}
}

// Today's route could not send its answer, and its turn ended. The desk gives
// the event back to today's route: a turn must open again, or the operator be
// told; else dana hears nothing.
func TestReview3AFailedAnswerOfTodaysRouteIsTriedAgain(t *testing.T) {
	for _, status := range []string{store.TurnRunning, store.TurnOK} {
		c, _ := review3Claims(t)
		c.turn("b1", status)
		if err := review3Answer(t.Context(), workclaim.WhoRoute, "turn:b1", "b1", errors.New("provider down")); err == nil {
			t.Fatal("the send did not fail")
		}
		evt := bus.Event{ID: "b1", AgentID: "main", Kind: bus.EventCommsMessage, Timestamp: time.Now()}
		if !c.rt.workActs(nil, evt) {
			t.Fatal("setup: today's route does not have it")
		}
		if !c.rt.openTurn(evt) {
			t.Errorf("turn %s: no turn opens again (openTurn), and nothing says so: dana hears nothing", status)
		}
	}
}

// Both switches off: comms.send as runtime.go wires it must send as it did
// before the door, whatever becomes of the caller's context (a turn past its
// budget, an HTTP caller that hung up).
func TestReview3OffASendOutlivesItsCaller(t *testing.T) {
	comms.SetAnswerCheck(nil)
	c := newClaims(t, "off", "")
	ch := &review3Slow{Channel: commstest.New("wa", "whatsapp")}
	m := comms.NewManager(bus.NewLog(c.rt.store, store.DefaultWorkspace, zap.NewNop()), c.rt.store, zap.NewNop())
	if err := m.Register(ch, "main"); err != nil {
		t.Fatal(err)
	}
	for name, tool := range map[string]*builtin.CommsSendTool{
		"before (bbb73dc2)": {SendFunc: m.Send},
		"now":               {SendFunc: m.Send, SendContext: m.SendContext},
	} {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		n := len(ch.Sent())
		res, err := tool.Execute(ctx, map[string]any{"channel_id": "wa", "target": "dana", "content": "a message " + name})
		if err != nil || res.IsError || len(ch.Sent()) != n+1 {
			t.Errorf("%s: not sent: %v %s", name, err, res.Error)
		}
	}
}

// review3Slow sends as a real connector does: with ctx, which may have ended.
type review3Slow struct{ *commstest.Channel }

func (c *review3Slow) Send(ctx context.Context, target, content string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.Channel.Send(ctx, target, content)
}

// Holds: a matter the orchestrator owns gets a session of its own only with
// the switch on; off, nothing is asked and nothing written.
func TestReview3AnOrchestratorsMatter(t *testing.T) {
	c, _ := review3Claims(t)
	it := c.item(work.Actor{Kind: work.Orchestrator, Session: "main"})
	evt := bus.Event{ID: "b1", AgentID: "main", Kind: bus.EventCommsMessage, Payload: map[string]any{"work_item": it.ID}}
	if got := c.rt.matterOf(t.Context(), evt); got != it.ID {
		t.Errorf("on: %q", got)
	}
	off := newClaims(t, "on", "")
	if got := off.rt.matterOf(t.Context(), evt); got != "" {
		t.Errorf("off: %q", got)
	}
}
