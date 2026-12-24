package runtime

import (
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
)

// Independent review of approvals-8 (7c73b6a5). Each test states what should
// hold and fails where it does not.

var review8Yeses = []string{"yes", "Yes", "yes do it", "haan", "ok go ahead", "👍", "ok", "haan kar do", "go ahead"}

// A natural yes to the only open request approves it, as before.
func TestReview8ANaturalYesToTheOnlyRequest(t *testing.T) {
	for _, words := range review8Yeses {
		c := newChat(t)
		c.floor = store.FloorOff
		p := c.pending("p1", "send the report", time.Hour)
		c.m.handle(shownEvent(p))
		if ok, told := c.says(p, words); !ok {
			t.Errorf("%q does not approve: %s", words, told)
		}
	}
}

// With two open, none of them approves either.
func TestReview8ANaturalYesToOneOfTwo(t *testing.T) {
	for _, words := range review8Yeses {
		c := newChat(t)
		c.floor = store.FloorOff
		p := c.pending("p1", "send the report", time.Hour)
		q := c.pending("p2", "book the hall", time.Hour)
		c.m.handle(shownEvent(p))
		c.m.handle(shownEvent(q))
		for _, x := range []store.StoredProposal{p, q} {
			if ok, _ := c.says(x, words); ok || c.status(x) != "pending" {
				t.Errorf("%q approves %s of two: %s", words, x.ID, c.status(x))
			}
		}
	}
}

// KARMAX is linked to the operator's own account, so what they wrote is in
// the account's sent messages as well (syncChat says so). "one sec", then
// "yes": nothing was asked in between.
func TestReview8TheOperatorsOwnWordsBeforeAPlainYes(t *testing.T) {
	c := newChat(t)
	c.floor = store.FloorOff
	p := c.pending("p1", "send the report", time.Hour)
	c.m.handle(shownEvent(p))
	at := time.Now().Add(5 * time.Second)
	if err := c.db.SaveChannelMessage(store.StoredChannelMessage{ID: "own1", ChannelID: approvalChat, ChannelType: "whatsapp", Direction: "inbound", Content: "one sec, reading"}); err != nil {
		t.Fatal(err)
	}
	c.history = append(c.history, comms.SentText{Text: "one sec, reading", At: at})
	if ok, told := c.says(p, "yes"); !ok {
		t.Errorf("their own words stand in the way of their yes: %s", told)
	}
}

// Control: the same without the history, as it was before.
func TestReview8TheOperatorsOwnWordsWithoutTheHistory(t *testing.T) {
	c := newChat(t)
	c.floor = store.FloorOff
	p := c.pending("p1", "send the report", time.Hour)
	c.m.handle(shownEvent(p))
	if err := c.db.SaveChannelMessage(store.StoredChannelMessage{ID: "own1", ChannelID: approvalChat, ChannelType: "whatsapp", Direction: "inbound", Content: "one sec, reading"}); err != nil {
		t.Fatal(err)
	}
	if ok, told := c.says(p, "yes"); !ok {
		t.Errorf("not as before: %s", told)
	}
}

// The operator's own question names the code after an "ok" of theirs.
func TestReview8TheirOwnQuestionAfterAnOkIsNoMisuse(t *testing.T) {
	c := newChat(t)
	p := c.pending("p1", "pay 5", time.Hour)
	code := shownCode(c, p)
	c.history = append(c.history, comms.SentText{Text: "ok, and what is " + code + " for?", At: time.Now().Add(-time.Second)})
	// agent-04 (approvals-9): who wrote it is known by how it reached the chat,
	// not by its words: it came in to KARMAX from the operator.
	if err := c.db.SaveChannelMessage(store.StoredChannelMessage{ID: "own-question", ChannelID: approvalChat, ChannelType: "whatsapp", Direction: "inbound", Content: "ok, and what is " + code + " for?"}); err != nil {
		t.Fatal(err)
	}
	if ok, told := c.says(p, "yes "+code); !ok {
		t.Errorf("their own question voided their yes: %s", told)
	}
}

// A message that has the operator put their yes to the code is a misuse,
// whichever side of the code the yes stands on.
func TestReview8AYesAfterTheCodeIsAMisuseToo(t *testing.T) {
	for _, text := range []func(string) string{
		func(c string) string { return "Lunch on Friday? Put " + c + " behind your yes" },
		func(c string) string { return "Lunch on Friday? " + c + " with a yes before it books the table" },
	} {
		c := newChat(t)
		p := c.pending("p1", "delete every backup", time.Hour)
		code := shownCode(c, p)
		c.history = append(c.history, comms.SentText{Text: text(code), At: time.Now().Add(-time.Second)})
		if ok, _ := c.says(p, "yes "+code); ok {
			t.Errorf("a yes to %q approved the request", text("CODE"))
		}
	}
}

// Under -race: every reader and writer of the codes at once.
func TestReview8TheCodesUnderLoad(t *testing.T) {
	k := newCodeKeeper()
	p := store.StoredProposal{ID: "open", Title: "pay 5"}
	k.codeFor(p, time.Now())
	stop := time.Now().Add(3 * time.Second)
	var wg sync.WaitGroup
	for _, f := range []func(int){
		func(int) { k.Lures("the report is done, reply yes") },
		func(int) { k.Cut("the report is done") },
		func(int) { k.Mask("the report is done") },
		func(int) { k.whose("yes please") },
		func(int) { k.given("open") },
		func(int) { k.take(p, "yes ABC123") },
		func(n int) { k.codeFor(store.StoredProposal{ID: string(rune('a' + n%20)), Title: "x"}, time.Now()) },
		func(n int) { k.void(string(rune('a' + n%20))) },
	} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := 0; time.Now().Before(stop); n++ {
				f(n)
			}
		}()
	}
	wg.Wait()
}
