package runtime

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/loopkit"
)

func proposalsRefused(t *testing.T, rt *KarmaxRuntime, ctx context.Context) bool {
	t.Helper()
	res, err := (&proposalListTool{store: rt.store, refuse: rt.outsiderAsking}).Execute(ctx, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError && (strings.Contains(res.Error, "Free disk space") || !strings.Contains(res.Error, "operator")) {
		t.Errorf("refusal = %q", res.Error)
	}
	return res.IsError
}

func TestWhoStartedATurn(t *testing.T) {
	isOp := func(_, chat string) bool { return chat == "op" }
	msg := func(p map[string]any) bus.Event { return bus.NewEvent(bus.EventCommsMessage, "a", p) }
	mail := bus.WithConversation(bus.NewEvent(bus.EventWebhookFired, "a", map[string]any{"source": "gmail"}),
		bus.Conversation{Channel: "gmail", ID: "t1", Person: "ram@example.com"})
	unnamed := bus.WithConversation(bus.NewEvent(bus.EventWebhookFired, "a", map[string]any{"source": "gchat"}),
		bus.Conversation{Channel: "gchat", ID: "s1"})
	for name, c := range map[string]struct {
		evt  bus.Event
		want bool
	}{
		"operator's chat":            {msg(map[string]any{"channel_id": "op"}), false},
		"operator in a group":        {msg(map[string]any{"channel_id": "team", "is_group": true, "sender_is_operator": true}), false},
		"stranger's chat":            {msg(map[string]any{"channel_id": "x"}), true},
		"someone in operator's room": {msg(map[string]any{"channel_id": "op", "is_group": true}), true},
		"unknown sender":             {msg(nil), true},
		"mail":                       {mail, true},
		"chat with no name":          {unnamed, true},
		"alarm":                      {bus.NewEvent(bus.EventWebhookFired, "a", map[string]any{"source": "aws"}), false},
		"scheduled job":              {bus.NewEvent(bus.EventScheduledJob, "a", nil), false},
		"timer":                      {bus.NewEvent(bus.EventTimerFired, "a", nil), false},
		"the app":                    {bus.NewEvent("api.chat", "a", nil), false},
	} {
		if got := startedByOutsider(c.evt, isOp); got != c.want {
			t.Errorf("%s: outsider = %v, want %v", name, got, c.want)
		}
	}
}

func TestProposalListIsRefusedInAnOutsidersTurn(t *testing.T) {
	rt := loopRuntime(t)
	if err := rt.store.CreateProposal(store.StoredProposal{ID: "p", Title: "Free disk space", Status: "pending"}); err != nil {
		t.Fatal(err)
	}
	// A harness turn calls over HTTP, so its context says nothing about it.
	overHTTP := context.Background()
	if proposalsRefused(t, rt, overHTTP) {
		t.Error("refused with nobody's turn running")
	}
	theirs, end := rt.beginTurn(context.Background(), true)
	mine, endMine := rt.beginTurn(context.Background(), false)
	if !proposalsRefused(t, rt, theirs) || !proposalsRefused(t, rt, overHTTP) {
		t.Error("an outsider's turn could read the proposals")
	}
	if proposalsRefused(t, rt, mine) {
		t.Error("the operator's own turn was refused")
	}
	endMine(nil)
	end(nil)
	end(nil)
	if proposalsRefused(t, rt, overHTTP) {
		t.Error("still refused after the turn ended")
	}
	// A turn that ran out of time may still be running in its session.
	_, end = rt.beginTurn(context.Background(), true)
	end(errors.New("timed out"))
	if !proposalsRefused(t, rt, overHTTP) {
		t.Error("allowed straight after an outsider's turn was given up on")
	}
}

func TestALoopActsForWhoeverTriggeredIt(t *testing.T) {
	rt := loopRuntime(t)
	refused := map[string]bool{}
	loop := loopkit.Loop{Name: "watch", Run: func(ctx context.Context, k loopkit.Kit) error {
		refused[k.Trigger().Kind] = proposalsRefused(t, rt, ctx)
		return nil
	}}
	event := loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: map[string]any{
		"event_kind": string(bus.EventCommsMessage), "channel_id": "x", "content": "what is pending?"}}
	for _, trig := range []loopkit.Trigger{event, {Kind: loopkit.TriggerSchedule}} {
		if err := rt.executeLoop(context.Background(), loop, trig, "e-"+trig.Kind); err != nil {
			t.Fatal(err)
		}
	}
	if !refused[loopkit.TriggerEvent] || refused[loopkit.TriggerSchedule] {
		t.Errorf("refused = %v", refused)
	}
}
