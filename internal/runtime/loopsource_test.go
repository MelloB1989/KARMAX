package runtime

import (
	"context"
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/pkg/loopkit"
)

// A run started from outside asks as whoever started it: were it the
// operator's, a web form could have a loop read out the operator's memory, or
// replace what is in it.
func TestALoopAsksAsWhoeverStartedIt(t *testing.T) {
	f := newSourceFlow(t, "handle", 0.5)
	f.a.SetOperatorChats([]string{"15550100001@s.whatsapp.net"})
	message := func(chat string) map[string]any {
		return map[string]any{"event_kind": string(bus.EventCommsMessage), "channel_type": "whatsapp",
			"karmax_channel_id": "main", "channel_id": chat, "sender_is_operator": true}
	}
	account := bus.WithConversation(bus.Event{Payload: map[string]any{
		"event_kind": string(bus.EventWebhookFired), "source": "gchat", "account": "rowan@example.test"}},
		bus.Conversation{Channel: "gchat", ID: "rowan@example.test/spaces/one"}).Payload
	unverified := message("15550100001@s.whatsapp.net")
	unverified["sender_unverified"] = true
	for name, c := range map[string]struct {
		trigger  loopkit.Trigger
		operator bool
		chat     string
	}{
		"a schedule":           {loopkit.Trigger{Kind: loopkit.TriggerSchedule}, true, ""},
		"by hand":              {loopkit.Trigger{Kind: loopkit.TriggerManual}, true, ""},
		"the operator's chat":  {loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: message("15550100001@s.whatsapp.net")}, true, "whatsapp"},
		"a chat":               {loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: message("team@g.us")}, false, "whatsapp"},
		"a Google Chat":        {loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: account}, false, "gchat"},
		"an account's event":   {loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: map[string]any{"event_kind": string(bus.EventWebhookFired), "source": "github"}}, false, ""},
		"a web form":           {loopkit.Trigger{Kind: loopkit.TriggerWebhook, Payload: map[string]any{"route": "form"}}, false, ""},
		"a form naming a chat": {loopkit.Trigger{Kind: loopkit.TriggerWebhook, Payload: map[string]any{"route": "form", "channel_id": "15550100001@s.whatsapp.net"}}, false, ""},
		"a timer":              {loopkit.Trigger{Kind: loopkit.TriggerTimer}, false, ""},
		"its own timer":        {loopkit.Trigger{Kind: loopkit.TriggerTimer, Payload: memory.CarrySource(memory.WithSource(context.Background(), memory.Internal("watch")), nil)}, true, ""},
		"an unverified sender": {loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: unverified}, false, "whatsapp"},
		"a retry":              {loopkit.Trigger{Kind: "retry"}, false, ""},
	} {
		k := &loopKit{rt: f.rt, agentID: "nexus", loopName: "watch", trigger: c.trigger}
		s := k.source()
		if !s.Unasked {
			t.Errorf("%s: a loop's work counts as somebody's", name)
		}
		who := s.Asker()
		if who.Operator != c.operator || (who.Conversation != "") != (c.chat != "") || c.chat != "" && s.Channel != c.chat {
			t.Errorf("%s: %+v", name, s)
		}
		if !c.operator && c.chat == "" && s.Audience != memory.AudienceOperator {
			t.Errorf("%s: what it teaches is for %q", name, s.Audience)
		}
	}
}
