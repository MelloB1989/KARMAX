package runtime

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// A scheduled loop reads other people's chats (chat-sweep does) and asks for
// what it found there. "own" lets a member decide on it, who can be the person
// whose message it came from.
func TestReviewAScheduledLoopsRequestIsNotKnownToBeNobodyElses(t *testing.T) {
	c := newChat(t)
	k := &loopKit{rt: &KarmaxRuntime{log: zap.NewNop(), store: c.db}, loopName: "chat-sweep", agentID: "main",
		trigger: loopkit.Trigger{Kind: loopkit.TriggerSchedule}}
	if err := k.Propose("Decision — Asha", "Asha wrote in her chat: please give me access", "give asha@example.com access"); err != nil {
		t.Fatal(err)
	}
	all, err := c.db.ListProposals("pending", 10)
	if err != nil || len(all) != 1 {
		t.Fatal(all, err)
	}
	if all[0].RaisedIn == store.RaisedOwn {
		t.Errorf("raised in %q: Asha may say yes to what Asha asked for", all[0].RaisedIn)
	}
}

// Somebody who does not know the code tries five from the fleet's list. The
// operator's own answer, with the code under the request, is to count still.
func TestReviewGuessesFromAFleetLeaveTheOperatorsOwnCode(t *testing.T) {
	c := newChat(t)
	p := c.pending("rev-a", "pay 5", time.Hour)
	code := shownCode(c, p)
	for _, guess := range wrongOnes(code, wrongCodesMost) {
		_ = c.m.fleetCode(p, guess)
	}
	if ok, told := c.says(p, "yes "+code); !ok {
		t.Errorf("the operator's own yes with the code they were shown is refused: %s", told)
	}
}

// The same when the chat had its messages of the hour: no new code comes, so
// the operator has no way left in their chat.
func TestReviewGuessesFromAFleetDoNotShutTheOperatorsChat(t *testing.T) {
	c := newChat(t)
	p := c.pending("rev-b", "pay 5", time.Hour)
	code := shownCode(c, p)
	for i := range mostAnHour {
		_ = c.m.fleetCode(c.pending(fmt.Sprint("rev-b", i), "pay 6", time.Hour), "")
	}
	for _, guess := range wrongOnes(code, wrongCodesMost) {
		_ = c.m.fleetCode(p, guess)
	}
	if ok, _ := c.says(p, "yes "+code); ok {
		return
	}
	// Only a code that went to the chat is one the operator can write.
	if now := approvalCodes.given(p.ID); now != "" && strings.HasSuffix(c.lastSent(), "yes "+now) {
		if ok, _ := c.says(p, "yes "+now); ok {
			return
		}
	}
	t.Errorf("neither the code shown nor another is taken in the operator's chat; %d messages went", len(c.sent))
}

// Asking for codes from the fleet's list spends the hour's messages, and what
// is raised next is not shown to the operator.
func TestReviewAskingForCodesLeavesRoomForWhatIsNew(t *testing.T) {
	c := newChat(t)
	for i := range mostAnHour {
		_ = c.m.fleetCode(c.pending(fmt.Sprint("rev-c", i), "pay 6", time.Hour), "")
	}
	n := len(c.sent)
	c.m.handle(shownEvent(c.pending("rev-new", "stop the payment", 0)))
	if len(c.sent) == n {
		t.Errorf("a new request does not reach the operator's chat after %d asks for a code", mostAnHour)
	}
}

// One send that hangs holds the right code of another approval.
func TestReviewASlowSendHoldsNoOtherApproval(t *testing.T) {
	c := newChat(t)
	slow, other := c.pending("rev-slow", "pay 5", time.Hour), c.pending("rev-other", "pay 6", time.Hour)
	code := shownCode(c, other)
	post, began, gate := c.m.post, make(chan struct{}), make(chan struct{})
	c.m.post = func(producer, text string) (string, error) {
		close(began)
		<-gate
		return post(producer, text)
	}
	asked, took := make(chan struct{}), make(chan error, 1)
	go func() { _ = c.m.fleetCode(slow, ""); close(asked) }()
	<-began
	go func() { took <- c.m.fleetCode(other, code) }()
	select {
	case err := <-took:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(2 * time.Second):
		t.Error("the right code of another approval waits for a send that hangs")
	}
	close(gate)
	<-asked
}

// Ten wrong codes are the most for one approval, over a restart too.
func TestReviewARestartGivesNoNewGuesses(t *testing.T) {
	c := newChat(t)
	p := c.pending("rev-d", "pay 5", time.Hour)
	for range fleetRounds {
		_ = c.m.fleetCode(p, "")
		for _, guess := range wrongOnes(approvalCodes.given(p.ID), wrongCodesMost) {
			_ = c.m.fleetCode(p, guess)
		}
	}
	c.restart()
	_ = c.m.fleetCode(p, "")
	if code := approvalCodes.given(p.ID); code != "" && c.m.fleetCode(p, code) == nil {
		t.Error("it is open to the fleet again after a restart")
	}
}
