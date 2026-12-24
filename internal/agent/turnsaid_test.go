package agent

import (
	"context"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
)

// Only the operator's own messages in a direct chat, and what they ask in the
// app, may vouch for sending a lost message again.
func TestOnlyTheOperatorsDirectMessagesVouchForARepeat(t *testing.T) {
	a := &Agent{def: AgentDef{ID: "nexus"}, log: zap.NewNop()}
	a.AddOperatorChats("wa", "whatsapp", []string{"15550001111@s.whatsapp.net"})
	said := func(change func(p map[string]any)) int {
		p := map[string]any{"karmax_channel_id": "wa", "channel_type": "whatsapp", "channel_id": "15550001111@s.whatsapp.net",
			"sender_id": "15550001111@s.whatsapp.net", "content": "send it again", "timestamp": time.Now(), "message_id": "m1",
			comms.PayloadAudience: string(comms.AudienceDM)}
		change(p)
		return len(a.saidByOperator([]bus.Event{bus.NewEvent(bus.EventCommsMessage, "nexus", p)}))
	}
	if n := said(func(map[string]any) {}); n != 1 {
		t.Fatalf("the operator's own message: %d", n)
	}
	for name, change := range map[string]func(p map[string]any){
		"a stranger's chat": func(p map[string]any) {
			p["channel_id"], p["sender_id"] = "15550002222@s.whatsapp.net", "15550002222@s.whatsapp.net"
		},
		"a group":            func(p map[string]any) { p[comms.PayloadAudience] = string(comms.AudienceGroup) },
		"nobody knows where": func(p map[string]any) { delete(p, comms.PayloadAudience) },
		"unverified":         func(p map[string]any) { p[comms.PayloadSenderUnverified] = true },
		"an edit":            func(p map[string]any) { p[comms.PayloadRevision] = string(comms.RevisionEdited) },
	} {
		if n := said(change); n != 0 {
			t.Errorf("%s vouches for a repeat", name)
		}
	}
	req := NewRequest("chat-1", RequestChat)
	req.Asked, req.Operator = "send it again", true
	if len(saidInApp(req)) != 1 {
		t.Error("the operator in the app does not")
	}
	req.Operator = false
	if len(saidInApp(req)) != 0 || len(saidInApp(nil)) != 0 {
		t.Error("a member in the app, or nobody, does")
	}
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "")
	if ctx := context.Background(); withSaid(ctx, nil) != ctx {
		t.Error("the turn's context is changed with the switch off")
	}
}
