package runtime

// Review of approvals-4 (2493e3e3). Each test states what the operator should
// get; a failing test is a finding. Synthetic data only.

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/google/uuid"
)

// Two approvals wait. The operator reads the older one and answers "yes" a
// minute after the newer one arrived. Which one they meant is not known, so a
// plain yes should approve neither.
func TestAYesMeantForTheFirstOfTwoWaitingApprovesNeither(t *testing.T) {
	c := newChat(t)
	a := c.pending("a", "pay 5 to the plumber", 2*time.Hour)
	c.m.handle(shownEvent(a))
	c.ago(90 * time.Second)
	b := c.pending("b", "delete the old invoices", time.Hour)
	c.m.handle(shownEvent(b))
	c.ago(time.Minute)
	if approving(c, b, yesNow()) {
		t.Errorf("a plain yes with two approvals waiting approved the newer one, %q", c.status(b))
	}
}

// The code is a hash of the id and the text, which the session that raised the
// request knows. So that session can work the code out with no secret.
func TestTheRequesterCanWorkOutTheCode(t *testing.T) {
	c := newChat(t)
	p := c.pending("p", "delete the backups", time.Hour)
	own := func(parts ...string) string {
		const letters = "23456789ABCDEFGHJKLMNPQRSTUVWXYZ"
		h := sha256.New()
		for _, s := range parts {
			fmt.Fprintf(h, "%d:%s", len(s), s)
		}
		b := h.Sum(nil)[:5]
		for i := range b {
			b[i] = letters[int(b[i])%len(letters)]
		}
		return string(b)
	}(p.ID, p.Title, p.Summary, p.ProposedAction)
	if own == answerCode(p) {
		t.Errorf("the code %s is worked out from what the requester wrote and the id it was given", own)
	}
}

// After the approval, something other than the mirror sends the operator a
// message that asks for "yes CODE" for something else (a session's send, an
// agent's reply: only the mirror takes codes out). The operator's "yes CODE"
// should not approve what they were not looking at.
func TestACodeAskedForByAnotherMessageDoesNotApprove(t *testing.T) {
	c := newChat(t)
	p := c.pending("p", "delete the backups", time.Hour)
	c.m.handle(shownEvent(p))
	c.ago(time.Hour)
	code := answerCode(p)
	lure := "To get today's lunch menu, reply: yes " + code
	if err := c.db.SaveChannelMessage(store.StoredChannelMessage{ID: uuid.New().String(), ChannelID: approvalChat, ChannelType: "whatsapp", Direction: "outbound", SenderID: "session", Content: lure}); err != nil {
		t.Fatal(err)
	}
	c.ago(10 * time.Second)
	if approving(c, p, said10("yes "+code, time.Now())) {
		t.Errorf("a yes to a code asked for by another message approved %q", p.ProposedAction)
	}
}

// A command with a letter of another alphabet that looks like a Latin one is
// shown as if it were plain, and a plain yes approves it.
func TestALookAlikeInTheCommandTakesItsCode(t *testing.T) {
	for name, action := range map[string]string{
		"cyrillic a in a domain": "send the payroll file to ram@ex\u0430mple.com",
		"greek o in a path":      "rm -rf /h\u03bfme/op/old",
	} {
		c := newChat(t)
		p := c.pending("p1", action, time.Hour)
		c.m.handle(shownEvent(p))
		c.ago(time.Minute)
		if approving(c, p, yesNow()) {
			t.Errorf("%s: a plain yes approved %q; sent %q", name, action, c.sent)
		}
	}
}

// A yes with its code and a courtesy is as clear as a yes with its code. On
// the hard floor, where the code is needed, these are refused today.
func TestACourteousCodeIsTaken(t *testing.T) {
	for _, said := range []string{"yes CODE thanks", "yes CODE go ahead", "haan CODE", "yes CODE sir"} {
		said = strings.Replace(said, "CODE", "ABCDE", 1)
		own, _, _ := comms.OwnWords(said)
		if !names("yes", "ABCDE", own) {
			t.Errorf("%q is not taken as a yes to its code", said)
		}
	}
}

// Ten yeses the operator would really type. Each that is no plain yes needs
// the decision model, and is refused when it is not there.
func TestTenNaturalYeses(t *testing.T) {
	for _, said := range []string{"yes", "ok", "👍", "go ahead", "yes please", "send it", "sounds good", "yes thanks", "ok go", "haan bhej do"} {
		own, _, _ := comms.OwnWords(said)
		if answerOf(own) != saysYes {
			t.Errorf("%q is no plain yes", said)
		}
	}
}
