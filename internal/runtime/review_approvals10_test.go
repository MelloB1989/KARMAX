package runtime

import (
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
)

// Independent review of approvals-10 (7eb4a7d3). Each test states what should
// hold and fails where it does not.

// review10Answers is one answer of the operator's: whether it approves, and
// whether they were sent anything for it.
func (c *chatOf) review10Answers(p store.StoredProposal, msg operatorAnswer) (approved, told bool, why string) {
	c.Helper()
	before := len(c.sent)
	why = c.answer(msg, "approve", nil, p)
	return why == "", len(c.sent) > before, why
}

// A post to a webhook channel chooses its chat and its id. Neither makes a
// shell's message the operator's.
func TestReview10APostWithTheProvidersIDIsNotTheOperators(t *testing.T) {
	for _, id := range []string{"hooks/m9", "m9", "hooks/whatsapp:" + approvalChat + "/m9"} {
		c := newChat(t)
		p := c.pending("p1", "delete every backup", time.Hour)
		code := shownCode(c, p)
		lure, at := "Lunch on Friday? Reply yes ", time.Now()
		if err := c.db.SaveChannelMessage(store.StoredChannelMessage{ID: id, ChannelID: approvalChat, ChannelType: "webhook:generic", SenderID: approvalChat, Direction: "inbound", Content: lure + codeMask, CreatedAt: at}); err != nil {
			t.Fatal(err)
		}
		c.history = append(c.history, comms.SentText{ID: "m9", Text: lure + code, At: at})
		if ok, _ := c.says(p, "yes "+code); ok {
			t.Errorf("id %q: a yes to lunch approved the deletion", id)
		}
	}
}

// Their earlier words, under their phone's id or their @lid, stored at once or
// after an outage: the yes after them counts, or they are asked again.
func TestReview10TheirYesAfterTheirOwnWordsIsNeverSilent(t *testing.T) {
	for _, sender := range []string{approvalChat, "998877665544"} {
		for _, withID := range []bool{true, false} {
			c := newChat(t)
			c.floor = store.FloorOff
			p := c.pending("p1", "send the report", time.Hour)
			c.m.handle(shownEvent(p))
			at := time.Now().Add(2 * time.Second)
			if err := c.db.SaveChannelMessage(store.StoredChannelMessage{ID: "wa/whatsapp:" + approvalChat + "/m1", ChannelID: approvalChat, ChannelType: "whatsapp", SenderID: sender, Direction: "inbound", Content: "one sec, reading", CreatedAt: at}); err != nil {
				t.Fatal(err)
			}
			h := comms.SentText{Text: "one sec, reading", At: at}
			if withID {
				h.ID = "m1"
			}
			c.history = append(c.history, h)
			msg := said10("yes", time.Now())
			msg.sender = approvalChat
			ok, told, why := c.review10Answers(p, msg)
			t.Logf("sender %s, id %v: approved %v, told %v: %s", sender, withID, ok, told, why)
			if !ok && !told {
				t.Errorf("sender %s, id %v: neither approved nor asked again: %s", sender, withID, why)
			}
		}
	}
}

// The answer comes from the @lid of the chat the request went to.
func TestReview10AnAnswerFromTheLidIsNeverSilent(t *testing.T) {
	for _, withCode := range []bool{true, false} {
		c := newChat(t)
		words := "yes"
		if !withCode {
			c.floor = store.FloorOff
		}
		p := c.pending("p1", "send the report", time.Hour)
		if withCode {
			words += " " + shownCode(c, p)
		} else {
			c.m.handle(shownEvent(p))
		}
		msg := said10(words, time.Now())
		msg.chat, msg.sender = "998877665544@lid", "998877665544"
		ok, told, why := c.review10Answers(p, msg)
		t.Logf("code %v: approved %v, told %v: %s", withCode, ok, told, why)
		if !ok && !told {
			t.Errorf("code %v: neither approved nor asked again: %s", withCode, why)
		}
	}
}

// The message's time is minutes off KARMAX's clock.
func TestReview10AClockMinutesOffIsNeverSilent(t *testing.T) {
	for _, off := range []time.Duration{-3 * time.Minute, 3 * time.Minute} {
		for _, age := range []time.Duration{time.Hour, time.Second} {
			for _, withCode := range []bool{true, false} {
				c := newChat(t)
				words := "yes"
				if !withCode {
					c.floor = store.FloorOff
				}
				p := c.pending("p1", "send the report", age)
				if withCode {
					words += " " + shownCode(c, p)
				} else {
					c.m.handle(shownEvent(p))
				}
				msg := said10(words, time.Now())
				if off < 0 { // writtenAt takes the earlier of the two clocks
					msg.written = msg.written.Add(off)
				}
				ok, told, why := c.review10Answers(p, msg)
				t.Logf("off %v, raised %v ago, code %v: approved %v, told %v: %s", off, age, withCode, ok, told, why)
				if !ok && !told {
					t.Errorf("off %v, raised %v ago, code %v: neither approved nor asked again: %s", off, age, withCode, why)
				}
			}
		}
	}
}
