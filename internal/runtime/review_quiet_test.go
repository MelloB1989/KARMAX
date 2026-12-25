package runtime

import (
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/google/uuid"
)

// dropTurn runs the operator's turn on "drop the old questions" with one
// approval raised that long ago, and returns what became of the approval.
func dropTurn(t *testing.T, raised time.Duration, change func(bus.Event)) string {
	t.Helper()
	a := newAsks(t, "shadow")
	c := newChat(t)
	c.m.db = a.rt.store
	a.rt.mirror = c.m
	if err := a.rt.store.CreateProposal(store.StoredProposal{ID: "p", AgentID: "main", Title: "Pay the rent", ProposedAction: "pay 5"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.rt.store.DB().Exec("UPDATE proposals SET created_at = ? WHERE id = 'p'", time.Now().Add(-raised).UTC()); err != nil {
		t.Fatal(err)
	}
	evt := a.said(ownChat)
	evt.Payload["content"] = "drop the old questions"
	// Each message is its own: decidedFirst knows them by id across tests.
	id := uuid.NewString()
	evt.Payload["message_id"], evt.ID = id, comms.InboundEventID("wa", id)
	change(evt)
	a.rt.operatorTurnTools(evt)
	p, err := a.rt.store.GetProposal("p")
	if err != nil {
		t.Fatal(err)
	}
	return p.Status
}

func TestReviewQuietDropControl(t *testing.T) {
	if s := dropTurn(t, 72*time.Hour, func(bus.Event) {}); s != "expired" {
		t.Errorf("their own words left an old one %s", s)
	}
	if s := dropTurn(t, time.Hour, func(bus.Event) {}); s != "pending" {
		t.Errorf("a recent one is %s", s)
	}
}

// A forwarded message is somebody else's words: it is no answer to an
// approval, and must not close the old ones either.
func TestReviewQuietAForwardedDropClosesNothing(t *testing.T) {
	if s := dropTurn(t, 72*time.Hour, func(e bus.Event) { e.Payload[comms.PayloadForwarded] = true }); s != "pending" {
		t.Errorf("a forwarded message made it %s", s)
	}
}

// Written when the approval was a day old, and delivered two days later: it
// was recent when they wrote, so they did not mean it.
func TestReviewQuietALateDropTakesNoRecentOne(t *testing.T) {
	if s := dropTurn(t, 72*time.Hour, func(e bus.Event) { e.Payload["timestamp"] = time.Now().Add(-48 * time.Hour) }); s != "pending" {
		t.Errorf("recent when the operator wrote, and now %s", s)
	}
}

// The chat is still down when the start asks: once it is up, the question has
// to come, without another start. false from showWaiting ends the only loop.
func TestReviewQuietAStartWithTheChatDownAsksLater(t *testing.T) {
	for name, n := range map[string]int{"one": 1, "two": 2} {
		c := newChat(t)
		for i := range n {
			c.pending(string(rune('a'+i)), "pay 5", time.Hour)
		}
		c.down = true
		more := c.m.showWaiting()
		c.down = false
		if !more {
			t.Errorf("%s: nothing is asked again when the chat is back; sent %q", name, c.sent)
		}
	}
}

// A list is half answered, one new approval comes, KARMAX starts again: the
// rest of the list must still come up.
func TestReviewQuietANewOneDoesNotEndTheList(t *testing.T) {
	c := newChat(t)
	a := c.pending("a", "pay 5", 3*time.Hour)
	c.pending("b", "pay 6", 2*time.Hour)
	c.restart() // the list, and a whole
	c.pending("new", "pay 7", time.Minute)
	approvalCodes.forget()
	c.sent = nil
	more := c.m.showWaiting()
	c.done(a)
	if !more {
		t.Errorf("the loop ended with b never shown; sent %q", c.sent)
	}
}

// Two new approvals after a list was sent: their codes die with the next start,
// which has to ask for them again, or at least say so.
func TestReviewQuietTwoNewOnesAreAskedAfterTheNextStart(t *testing.T) {
	c := newChat(t)
	c.pending("a", "pay 5", 3*time.Hour)
	c.pending("b", "pay 6", 2*time.Hour)
	c.restart()
	c.pending("c", "pay 7", 2*time.Minute)
	c.pending("d", "pay 8", time.Minute)
	c.restart()
	if all := strings.Join(c.sent, "\n"); !strings.Contains(all, "Delete c") || !strings.Contains(all, "Delete d") {
		t.Errorf("c and d wait behind a, and nothing says so; sent %q", c.sent)
	}
}
