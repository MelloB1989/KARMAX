package runtime

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/api"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
)

// What was decided after the look listed the approvals must not be asked: the
// look sends the line about old ones in between, which takes a while.
func TestReviewLookDoesNotAskWhatWasJustApproved(t *testing.T) {
	c := newChat(t)
	c.pending("old", "pay 5", 72*time.Hour)
	p := c.pending("new", "pay 6", time.Hour)
	send := c.m.send
	c.m.send = func(text string) error {
		if strings.Contains(text, "older question") {
			if won, err := c.db.AgreeProposal(p, "", "", "operator"); err != nil || !won {
				t.Fatal("setup", won, err)
			}
		}
		return send(text)
	}
	c.m.showWaiting()
	if all := strings.Join(c.sent, "\n"); strings.Contains(all, "Delete new") {
		t.Errorf("approved already, and asked again: %q", c.sent)
	}
}

// How-tos and questions to a role are raised without the chat: the first wait
// in the app, with one notice a day, and the others are asked of the role. No
// start happens here, only the look that repeats.
func TestReviewLookLeavesAloneWhatIsNotAskedInTheChat(t *testing.T) {
	for _, kind := range []string{api.HowtoProposal, "role:finance"} {
		c := newChat(t)
		c.m.showWaiting() // the look after the start: nothing waits
		for i := range 5 {
			if err := c.db.CreateProposal(store.StoredProposal{ID: fmt.Sprint("p", i), AgentID: "main", Kind: kind,
				Title: fmt.Sprint("Use this ", i), ProposedAction: "a step", Floor: howtoFloor}); err != nil {
				t.Fatal(err)
			}
			c.m.showWaiting()
		}
		if len(c.sent) != 0 {
			t.Errorf("%s: %d messages to the operator's chat, first %q", kind, len(c.sent), c.sent[0])
		}
	}
}

// Every send reaches the chat but times out, and the guard refuses an exact
// repeat, as comms does. A request in parts must not be sent anew each look.
func TestReviewLookDoesNotRepeatALongOneWhoseEndTimesOut(t *testing.T) {
	c := newChat(t)
	c.pending("long", strings.Repeat("pay the rent of the flat ", 100), time.Hour)
	got := map[string]int{}
	c.m.post = func(_, text string) (string, error) {
		if got[text]++; got[text] > 1 {
			return "", comms.ErrDuplicateSend
		}
		c.sent = append(c.sent, text)
		if strings.Contains(text, "Reply: yes ") {
			return "", errors.New("timed out: " + comms.ErrUnknownOutcome.Error())
		}
		return "id", nil
	}
	c.m.showWaiting()
	first := len(c.sent)
	for range 5 {
		c.m.showWaiting()
	}
	if len(c.sent) != first {
		t.Errorf("%d messages after the first look, %d after five more", first, len(c.sent))
	}
}

// Control: one that is short is sent once in the same trouble.
func TestReviewLookControlAShortOneIsSentOnce(t *testing.T) {
	c := newChat(t)
	c.pending("short", "pay 5", time.Hour)
	seen := map[string]bool{}
	c.m.post = func(_, text string) (string, error) {
		if seen[text] {
			return "", comms.ErrDuplicateSend
		}
		seen[text] = true
		c.sent = append(c.sent, text)
		return "", comms.ErrUnknownOutcome
	}
	for range 5 {
		c.m.showWaiting()
	}
	if len(c.sent) != 1 {
		t.Errorf("%d messages: %q", len(c.sent), c.sent)
	}
}

// Ten raised in an outage: one list and one whole request when it ends, and
// nothing more however often it looks.
func TestReviewLookControlNoFloodAfterAnOutage(t *testing.T) {
	c := newChat(t)
	c.down = true
	for i := range 10 {
		c.m.handle(shownEvent(c.pending(fmt.Sprint("p", i), fmt.Sprint("pay ", i), time.Minute)))
		c.m.showWaiting()
	}
	c.down = false
	// The looks wait a minute after a failed send before they try the chat
	// again (chatWaits): the clock moves on past that wait.
	c.m.now = func() time.Time { return time.Now().Add(time.Minute) }
	for range 10 {
		c.m.showWaiting()
	}
	if len(c.sent) != 2 {
		t.Errorf("%d messages: %q", len(c.sent), c.sent)
	}
}
