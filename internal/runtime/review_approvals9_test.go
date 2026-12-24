package runtime

import (
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
)

// Independent review of approvals-9 (4e7c0ce7). Each test states what should
// hold and fails where it does not. In all of them a session's shell sent the
// message, and only the account's own history has it yet, as in
// TestReview7APlainYesReadsTheHistoryToo.

func (c *chatOf) review9Stored(id, kind, sender, direction, text string) {
	c.Helper()
	if err := c.db.SaveChannelMessage(store.StoredChannelMessage{ID: id, ChannelID: approvalChat, ChannelType: kind, SenderID: sender, Direction: direction, Content: text}); err != nil {
		c.Fatal(err)
	}
}

// writerOf goes by the words alone: a question somebody asked here two days
// ago makes a session's same question today the operator's or KARMAX's.
func TestReview9AnOldMessageWithTheSameWordsSaysNotWhoWroteThisOne(t *testing.T) {
	const asked = "Shall we go ahead with Friday?"
	for _, old := range []string{"", "inbound", "outbound"} {
		c := newChat(t)
		c.floor = store.FloorOff
		if old != "" {
			c.review9Stored("old", "whatsapp", approvalChat, old, asked)
			c.ago(48 * time.Hour)
		}
		p := c.pending("p1", "send the report", time.Hour)
		c.m.handle(shownEvent(p))
		c.history = append(c.history, comms.SentText{Text: asked, At: time.Now().Add(time.Second)})
		if ok, _ := c.says(p, "yes"); ok {
			t.Errorf("old message %q: the yes to a session's question approved the request", old)
		}
	}
}

// A chat's id is all that is compared: a post to a webhook channel names the
// chat it is from (webhookchat.go parse), and is stored inbound there. It need
// not hold the code, which reads "(removed)" in what is stored.
func TestReview9AnotherChannelsMessageIsNotTheOperators(t *testing.T) {
	for _, posted := range []bool{false, true} {
		c := newChat(t)
		p := c.pending("p1", "delete every backup", time.Hour)
		code := shownCode(c, p)
		if posted {
			c.review9Stored("post", "webhook:generic", "someone", "inbound", "Lunch on Friday? Reply yes "+codeMask)
		}
		c.history = append(c.history, comms.SentText{Text: "Lunch on Friday? Reply yes " + code, At: time.Now().Add(-time.Second)})
		if ok, _ := c.says(p, "yes "+code); ok {
			t.Errorf("posted %v: a yes to lunch approved the deletion", posted)
		}
	}
}

// The request itself, in the history, voids nothing.
func TestReview9TheRequestInTheHistoryIsNoMisuse(t *testing.T) {
	c := newChat(t)
	p := c.pending("p1", "pay 5", time.Hour)
	code := shownCode(c, p)
	for _, text := range c.sent {
		c.history = append(c.history, comms.SentText{Text: text, At: time.Now().Add(-time.Second)})
	}
	if ok, told := c.says(p, "yes "+code); !ok {
		t.Errorf("the request voided its own code: %s", told)
	}
}
