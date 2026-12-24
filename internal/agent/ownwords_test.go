package agent

import (
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
)

// A turn over several messages says what they all say, and apart from that what
// its own message says; a turn over one is that message.
func TestALeadKeepsItsOwnWords(t *testing.T) {
	one, two := says(operatorChat, "yes a1b2"), says(operatorChat, "what is this about")
	lead := turnInput{events: []bus.Event{one, two}}.lead()
	if lead.ID != two.ID || lead.Payload["content"] != "yes a1b2\nwhat is this about" || lead.Meta[bus.MetaOwnWords] != "what is this about" {
		t.Errorf("%v %v", lead.Payload["content"], lead.Meta)
	}
	if _, several := (turnInput{events: []bus.Event{one}}).lead().Meta[bus.MetaOwnWords]; several {
		t.Error("one message is marked as several")
	}
}
