package identity

import (
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
)

// matterContext (internal/agent/matter.go) and workActs
// (internal/runtime/workone.go) once asked InOperatorChat, which answers by the
// chat alone: in a group that holds the operator, another person's message was
// taken as the operator's. They ask FromOperator now, which answers by the
// sender, so a stranger in the operator's group is not the operator even when
// the chat is the operator's (byChat is true).
func TestAStrangerInTheOperatorsGroupIsNotTheOperator(t *testing.T) {
	p := peopleWith(ModeOn, testStore(t), opPhone, opGroup)
	group := func(id string, addressed bool) bus.Event {
		return bus.NewEvent(bus.EventCommsMessage, "nexus", map[string]any{"channel_type": "whatsapp", "channel_id": opGroup,
			"sender_jid": id, "audience": string(comms.AudienceGroup), comms.PayloadAddressedToUs: addressed})
	}
	// byChat is true throughout: every message here is in the operator's own group.
	if FromOperator(group(stranger, false), true, p) {
		t.Error("a stranger chattering in the operator's group is taken as the operator")
	}
	if FromOperator(group(stranger, true), true, p) {
		t.Error("a stranger addressing KARMAX in the operator's group is taken as the operator")
	}
	if !FromOperator(group(opPhone+"@s.whatsapp.net", true), true, p) {
		t.Error("the operator addressing KARMAX in the group is not taken as the operator")
	}
}
