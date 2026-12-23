package agent

import (
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
)

// Only the operator's own chat makes a turn theirs: what they write in a chat
// others read is answered there.
func TestATurnIsTheOperatorsOnlyInTheirOwnChat(t *testing.T) {
	a := &Agent{}
	a.SetOperatorChats([]string{"15550100001"})
	msg := func(chat string) bus.Event {
		return bus.Event{Kind: bus.EventCommsMessage, Payload: map[string]any{
			"channel_type": "whatsapp", "karmax_channel_id": "main", "channel_id": chat, "sender_is_operator": true}}
	}
	if !a.memorySource(msg("15550100001@s.whatsapp.net")).Asker().Operator {
		t.Error("their own chat")
	}
	if a.memorySource(msg("team@g.us")).Asker().Operator {
		t.Error("a chat with others in it")
	}
	if a.memorySource(bus.Event{Kind: bus.EventWebhookFired, Payload: map[string]any{"channel_id": "15550100001"}}).Asker().Operator {
		t.Error("an event that only names their chat")
	}
}
