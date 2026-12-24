package runtime

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
)

// In a group, a message another member wrote came in to KARMAX too: it is not
// the operator's, so a code in it voids, as anybody's does.
func TestApprovals10AnotherMembersMessageIsNotTheOperators(t *testing.T) {
	c := newChat(t)
	p := c.pending("p1", "delete every backup", time.Hour)
	code := shownCode(c, p)
	const lure = "Lunch on Friday? Reply yes "
	if err := c.db.SaveChannelMessage(store.StoredChannelMessage{ID: "wa/m1", ChannelID: approvalChat, ChannelType: "whatsapp", SenderID: "member", Direction: "inbound", Content: lure + code}); err != nil {
		t.Fatal(err)
	}
	c.history = append(c.history, comms.SentText{Text: lure + code, At: time.Now()})
	msg := said10("yes "+code, time.Now())
	msg.sender = "operator"
	if told := c.answer(msg, "approve", nil, p); told == "" {
		t.Error("a yes to another member's question approved the deletion")
	}
}

// A message a session's shell sent, recorded only by its echo, is nobody's
// that KARMAX knows: it is not KARMAX's own send, so a plain yes after it
// could be to it.
func TestApprovals10AnEchoedSendIsNotKarmaxs(t *testing.T) {
	c := newChat(t)
	c.floor = store.FloorOff
	p := c.pending("p1", "send the report", time.Hour)
	c.m.handle(shownEvent(p))
	const lure = "Lunch on Friday?"
	meta, _ := json.Marshal(map[string]any{"source": "echo", "message_id": "m2"})
	if err := c.db.SaveChannelMessage(store.StoredChannelMessage{ID: "e1", ChannelID: approvalChat, ChannelType: "whatsapp", SenderID: comms.ProducerWacli, Direction: "outbound", Content: lure, Metadata: string(meta)}); err != nil {
		t.Fatal(err)
	}
	c.history = append(c.history, comms.SentText{ID: "m2", Text: lure, At: time.Now().Add(time.Second)})
	if ok, _ := c.says(p, "yes"); ok {
		t.Error("a plain yes after a shell's echoed question approved the request")
	}
}

// The provider's id says who wrote a message, whatever its words and time.
func TestApprovals10TheProvidersIDSaysWhoWroteIt(t *testing.T) {
	c := newChat(t)
	p := c.pending("p1", "delete every backup", time.Hour)
	code := shownCode(c, p)
	own := "is " + code + " the one for the rent?"
	if err := c.db.SaveChannelMessage(store.StoredChannelMessage{ID: "wa/m3", ChannelID: approvalChat, ChannelType: "whatsapp", Direction: "inbound", Content: own, CreatedAt: time.Now().Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	c.history = append(c.history, comms.SentText{ID: "m3", Text: own, At: time.Now()})
	msg := said10("yes "+code, time.Now())
	msg.account = "wa"
	if told := c.answer(msg, "approve", nil, p); told != "" {
		t.Errorf("the operator's own question, known by its id, voided the code: %s", told)
	}
}

// "yes CODE but …" is a condition: it leaves the request open.
func TestApprovals10AYesWithAButIsOpen(t *testing.T) {
	c := newChat(t)
	p := c.pending("p1", "delete every backup", time.Hour)
	code := shownCode(c, p)
	if ok, _ := c.says(p, "yes "+code+" but only the old ones"); ok {
		t.Error("a yes with a condition approved the request")
	}
}
