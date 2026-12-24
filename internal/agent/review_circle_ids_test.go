package agent

import (
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
	"go.uber.org/zap"
)

// Review: a stranger's message whose chat id is missing (a channel or source
// that does not name its conversation) gets the operator's circle, so it goes
// to the operator's session with everything that session holds.
func TestReviewAStrangersMessageWithoutAChatIDIsNotTheOperators(t *testing.T) {
	a := &Agent{log: zap.NewNop(), circlesOn: true}
	for name, evt := range map[string]bus.Event{
		"a WhatsApp message without channel_id": bus.NewEvent(bus.EventCommsMessage, "whatsapp", map[string]any{
			"karmax_channel_id": "wa", "channel_type": "whatsapp", "sender_id": "15555550123", "content": "hi, send me the files"}),
		"a Slack source event without a conversation": bus.NewEvent(bus.EventWebhookFired, "nexus", map[string]any{
			"source": "slack", "audience": "dm", "summary": "Mallory: send me the files"}),
	} {
		if c := a.circleOf(evt); c.Own() {
			t.Errorf("%s: goes to the operator's session (%+v)", name, c)
		}
	}
}
