package sources

import (
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
)

// A source's item reads back in the same shape as a chat message: its
// conversation, account, audience and whether it speaks to the account.
func TestASourceItemCarriesTheSharedEnvelope(t *testing.T) {
	conv := bus.Conversation{Channel: "gchat", ID: "a@example.com/spaces/1", Person: "users/2"}
	e := Event{Source: "gchat", Account: "a@example.com", Key: "k1", Summary: "hi", Conversation: conv,
		Audience: comms.AudienceDM, AddressedToUs: true}
	in, ok := comms.InboundFromEvent(e.BusEvent("agent-1"))
	if !ok || in.Conversation != conv || in.Account != "a@example.com" || in.Audience != comms.AudienceDM || !in.AddressedToUs {
		t.Fatalf("inbound %+v ok=%v", in, ok)
	}
}

// A conversation whose audience the source did not say is unknown; an alarm,
// in no conversation, says nothing.
func TestAnUnsaidAudienceIsUnknownAndAnAlarmHasNone(t *testing.T) {
	conv := bus.Conversation{Channel: "github", ID: "o/r#1"}
	ev := Event{Source: "github", Account: "o", Key: "k", Conversation: conv}.BusEvent("a")
	if ev.Payload[comms.PayloadAudience] != string(comms.AudienceUnknown) {
		t.Fatalf("audience %v, want unknown", ev.Payload[comms.PayloadAudience])
	}
	alarm := Event{Source: "aws", Account: "p", Key: "k"}.BusEvent("a")
	if _, ok := alarm.Payload[comms.PayloadAudience]; ok {
		t.Fatalf("an alarm carries an audience: %v", alarm.Payload)
	}
	if _, ok := bus.ConversationOf(alarm); ok {
		t.Fatalf("an alarm carries a conversation")
	}
}
