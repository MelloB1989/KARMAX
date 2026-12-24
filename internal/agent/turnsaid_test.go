package agent

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
)

// Only the operator's own messages in a direct chat, and what they ask in the
// app, may release a lost message.
func TestOnlyTheOperatorsDirectMessagesReleaseASend(t *testing.T) {
	a := &Agent{def: AgentDef{ID: "nexus"}, log: zap.NewNop()}
	a.AddOperatorChats("wa", "whatsapp", []string{"15550001111@s.whatsapp.net"})
	said := func(change func(p map[string]any)) int {
		p := map[string]any{"karmax_channel_id": "wa", "channel_type": "whatsapp", "channel_id": "15550001111@s.whatsapp.net",
			"sender_id": "15550001111@s.whatsapp.net", "content": "send again 1", "timestamp": time.Now(), "message_id": "m1",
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
			t.Errorf("%s may release a send", name)
		}
	}
	req := NewRequest("chat-1", RequestChat)
	req.Asked, req.Operator = "send again 1", true
	if len(saidInApp(req)) != 1 {
		t.Error("the operator in the app does not")
	}
	req.Operator = false
	if len(saidInApp(req)) != 0 || len(saidInApp(nil)) != 0 {
		t.Error("a member in the app, or nobody, does")
	}
}

// The operator's reply releases the message, and the turn is told which: the
// text and the person come from the ledger, not from the model.
func TestATurnIsToldWhatTheOperatorReleased(t *testing.T) {
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "1")
	s := replyTestAgent(t).store
	comms.NewManager(nil, s, zap.NewNop()) // becomes the process's manager
	row, _ := json.Marshal(comms.SendRecord{Service: "gmail", Account: "me@example.com", Target: "ana@example.com", Text: "The figures are attached.",
		State: comms.SendUnknown, At: time.Now().Add(-time.Hour), No: 4, Asked: time.Now().Add(-time.Minute), Claim: "c"})
	if err := s.KVSet("comms.sends", "k", string(row), time.Hour); err != nil {
		t.Fatal(err)
	}
	if note := releaseSends([]saying{{"No. Do not send again 4", time.Now()}, {"Thanks", time.Now()}}); note != "" {
		t.Errorf("released: %q", note)
	}
	note := releaseSends([]saying{{"Send again 4.", time.Now()}})
	for _, want := range []string{"send again 4", "ana@example.com", "gmail", "me@example.com", "\nThe figures are attached.\n"} {
		if !strings.Contains(note, want) {
			t.Errorf("the note lacks %q: %q", want, note)
		}
	}
}
