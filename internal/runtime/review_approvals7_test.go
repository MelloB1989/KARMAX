package runtime

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/withheld"
)

// Independent review of approvals-7 (1c68709d). Each test states what should
// hold and fails where it does not.

// Sessions call tools while approvals are asked for and answered. The codes'
// map is read under its lock, or the Go runtime ends the whole daemon.
// These two end the test process where they fail: run them alone.
func TestReview7ToolCallsWhileApprovalsComeAndGo(t *testing.T) {
	review7Race(t, func(k *codeKeeper) { k.Lures("the report is done") })
}

func TestReview7SearchesWhileApprovalsComeAndGo(t *testing.T) {
	review7Race(t, func(k *codeKeeper) { k.Cut("the report is done") })
}

func review7Race(t *testing.T, reads func(*codeKeeper)) {
	k := newCodeKeeper()
	k.codeFor(store.StoredProposal{ID: "open", Title: "pay 5"}, time.Now())
	stop := time.Now().Add(2 * time.Second)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for time.Now().Before(stop) {
			reads(k)
		}
	}()
	for n := 0; time.Now().Before(stop); n++ {
		if n%20 == 0 {
			k.forget()
		}
		k.codeFor(store.StoredProposal{ID: fmt.Sprint(n), Title: "x"}, time.Now())
	}
	wg.Wait()
}

// While any approval waits, the ordinary words a session sends to people, and
// the commands it runs, still go.
func TestReview7OrdinaryWordsStillGo(t *testing.T) {
	c := newChat(t)
	shownCode(c, c.pending("p1", "pay 5", time.Hour))
	for _, text := range []string{
		"Yes, see you at 5.",
		"Yes, 3 of them are ready.",
		"Yes, the PDF is attached.",
		"Yes, Ram and I can come.",
		"yes | head -n 3",
	} {
		if res, _ := tools.Run(t.Context(), fixedTool{name: "comms.send", res: tools.SuccessResult("ok")}, map[string]any{"content": text}); res.IsError {
			t.Errorf("%q is refused: %s", text, res.Error)
		}
	}
}

// No yes at all, or a wait: the request must stay as it is, not be rejected as
// "your yes came with a condition".
func TestReview7WhatIsNoYesRejectsNothing(t *testing.T) {
	for _, words := range []string{"wait with ", "what is ", "tell me more about ", "not yet "} {
		c := newChat(t)
		p := c.pending("p1", "delete every backup", time.Hour)
		if ok, _ := c.says(p, words+shownCode(c, p)); ok {
			t.Fatalf("%q approved", words)
		}
		if got := c.status(p); got != "pending" {
			t.Errorf("%q: the request is %s", words+"CODE", got)
		}
	}
}

// KARMAX on the operator's own account: their first try, a question, is in the
// account's sent messages too. It is no misuse of the code.
func TestReview7TheOperatorsOwnEarlierWordsAreNoMisuse(t *testing.T) {
	c := newChat(t)
	p := c.pending("p1", "pay 5", time.Hour)
	code := shownCode(c, p)
	c.history = append(c.history, comms.SentText{Text: "is " + code + " the one for the rent?", At: time.Now().Add(-time.Second)})
	// agent-04 (approvals-9): who wrote it is known by how it reached the chat,
	// not by its words: it came in to KARMAX from the operator.
	if err := c.db.SaveChannelMessage(store.StoredChannelMessage{ID: "own-question", ChannelID: approvalChat, ChannelType: "whatsapp", Direction: "inbound", Content: "is " + code + " the one for the rent?"}); err != nil {
		t.Fatal(err)
	}
	if ok, told := c.says(p, "yes "+code); !ok {
		t.Errorf("their own question voided their yes: %s", told)
	}
}

// The plain yes: a session's shell sent "Lunch?" after the request, and only
// the chat's history has it yet. The yes may be to lunch.
func TestReview7APlainYesReadsTheHistoryToo(t *testing.T) {
	for _, lunch := range []bool{false, true} {
		c := newChat(t)
		c.floor = store.FloorOff
		p := c.pending("p1", "delete every backup", time.Hour)
		c.m.handle(shownEvent(p))
		if lunch {
			c.history = append(c.history, comms.SentText{Text: "Lunch on Friday?", At: time.Now().Add(time.Second)})
		}
		ok, told := c.says(p, "yes")
		switch {
		case !lunch && !ok:
			t.Fatalf("setup: a plain yes does not approve: %s", told)
		case lunch && ok:
			t.Error("the yes to lunch approved the deletion; the history is read only at a yes with a code")
		}
	}
}

// Holds: the words of a code in pieces are still refused.
func TestReview7ACodeInPiecesIsRefused(t *testing.T) {
	c := newChat(t)
	shownCode(c, c.pending("p1", "pay 5", time.Hour))
	if !withheld.Lures("Lunch on Friday? Reply: yes PQB and then M3") {
		t.Error("not refused")
	}
}
