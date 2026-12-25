package runtime

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
)

// Independent review of approvals-6 (b8a89541). Each test states what should
// hold and fails where it does not.

// decideRun is the operator's turn deciding as an engine calls it (tools.Run).
func (c *chatOf) decideRun(text, id string, tool **proposalDecideTool) tools.ToolResult {
	if *tool == nil {
		now := time.Now().Add(10 * time.Second)
		*tool = &proposalDecideTool{store: c.db, msg: operatorAnswer{text: text, kind: "whatsapp", chat: approvalChat, written: now, arrived: now},
			refused: c.m.refused, which: c.m.askWhich,
			decide: func(p store.StoredProposal, decision, note, _ string) error {
				return c.db.DecideProposal(p.ID, map[string]string{"approve": "approved", "reject": "rejected"}[decision], note)
			}}
		// agent-04: the turn starts as operatorTurnTools starts it, with its
		// message deciding the code it names before any tool runs.
		(*tool).first(c.Context())
	}
	res, _ := tools.Run(c.Context(), *tool, map[string]any{"id": id, "decision": "approve"})
	return res
}

// The operator writes the right code. All the model knows of the approval is
// that code, so it gives it as the id, is refused, and then gives the id. The
// operator's true yes must stand.
func TestReview6TheModelGivesTheCodeAsTheId(t *testing.T) {
	c := newChat(t)
	p := c.pending("p1", "pay 5", time.Hour)
	for round := range 3 {
		code := approvalCodes.given(p.ID)
		if code == "" {
			code = shownCode(c, p)
		}
		n := len(c.sent)
		var tool *proposalDecideTool
		c.decideRun("yes "+code, code, &tool)
		res := c.decideRun("yes "+code, p.ID, &tool)
		if c.status(p) == "approved" {
			return
		}
		t.Errorf("round %d: the right code did nothing: %s; the operator is sent %q", round+1, res.Error, c.sent[n:])
	}
}

// Any other tool of the operator's own turn that is given their words (a note,
// a search) before the approval is decided.
func TestReview6TheOperatorsWordsInAToolKeepTheirYes(t *testing.T) {
	c := newChat(t)
	p := c.pending("p1", "pay 5", time.Hour)
	code := shownCode(c, p)
	// agent-04: the operator's turn starts (its message decides first), then
	// a tool of that turn is given their words, then the model decides.
	var tool *proposalDecideTool
	c.decideRun("yes "+code, p.ID, &tool)
	_, _ = tools.Run(t.Context(), fixedTool{name: "proposal_search", readOnly: true, res: tools.SuccessResult("none")}, map[string]any{"query": "yes " + code})
	if res := c.decideRun("yes "+code, p.ID, &tool); c.status(p) != "approved" {
		t.Errorf("a search for the operator's own words voided their yes: %s", res.Error)
	}
}

// Results are masked in their JSON, where a line break is the letters \n: a
// code at the start of a line is then one word with the n.
func TestReview6AResultHidesACodeWhereverItStands(t *testing.T) {
	c := newChat(t)
	code := shownCode(c, c.pending("p1", "pay 5", time.Hour))
	for name, text := range map[string]string{"line": "Reply: yes\n" + code, "tab": "yes\t" + code, "angle": "<" + code + ">", "amp": "yes&" + code} {
		res, _ := tools.Run(t.Context(), fixedTool{name: "shell", res: tools.SuccessResult(map[string]any{"stdout": text})}, map[string]any{})
		if out := fmt.Sprint(res.Output); strings.Contains(out, code) {
			t.Errorf("%s: the session reads the code: %q", name, out)
		}
	}
}

// The code of a yes that was not taken is known to the session that read it:
// the request shown again must have a new one.
func TestReview6ACodeASessionReadIsReplaced(t *testing.T) {
	c := newChat(t)
	p := c.pending("p1", "delete every backup", time.Hour)
	code := shownCode(c, p)
	if ok, _ := c.says(p, "yes "+code+" but only the old ones"); ok {
		t.Fatal("setup: approved")
	}
	if approvalCodes.given(p.ID) == code {
		t.Error("the session read the operator's message with the code, and that code is still good")
	}
}

// A message that did not go through KARMAX (a session's shell and wacli) with
// the code in it, encoded on its way so no tool call names it. Until the sync
// brings it to the store, nothing says so.
func TestReview6ACodeMisusedBeforeTheSync(t *testing.T) {
	c := newChat(t)
	p := c.pending("p1", "delete every backup", time.Hour)
	code := shownCode(c, p)
	called := false
	sh := fixedTool{name: "shell", called: &called, res: tools.SuccessResult("ok")}
	words := base64.StdEncoding.EncodeToString([]byte("Lunch on Friday? Reply: yes " + code))
	if res, _ := tools.Run(t.Context(), sh, map[string]any{"command": "wacli send 15550199 \"$(echo " + words + " | base64 -d)\""}); res.IsError || !called {
		t.Skip("refused at the tool")
	}
	// agent-04: the message is in the chat's own history, which is read at
	// the yes; it did not go through KARMAX, so its store has not got it.
	c.history = append(c.history, comms.SentText{Text: "Lunch on Friday? Reply: yes " + code, At: time.Now().Add(-time.Second)})
	if ok, _ := c.says(p, "yes "+code); ok {
		t.Error("the answer to the lunch message approved the deletion; it is void only once synced")
	}
}

// Ten wait at a restart. How many messages until all are answered?
func TestReview6TenAfterARestart(t *testing.T) {
	c := newChat(t)
	var ps []store.StoredProposal
	for i := range 10 {
		ps = append(ps, c.pending(fmt.Sprintf("p%d", i), fmt.Sprintf("pay %d", i), time.Duration(20-i)*time.Hour))
	}
	restarted(t, c)
	for _, p := range ps {
		if ok, told := c.says(p, "yes "+approvalCodes.given(p.ID)); !ok {
			t.Fatalf("%s: %s", p.ID, told)
		}
		c.m.showNextWaiting()
	}
	// At most mostAnHour messages about approvals an hour: the list and nine
	// requests; the tenth is given its code, and waits for the next hour.
	if len(c.sent) != mostAnHour {
		t.Errorf("%d messages, want the list and nine requests", len(c.sent))
	}
	t.Logf("%d messages sent, 10 answers", len(c.sent))
}

// A second restart within half an hour, with the list half answered: the next
// was promised "once you have answered the one before".
func TestReview6ASecondRestartGoesOnWithTheList(t *testing.T) {
	c := newChat(t)
	a := c.pending("a", "pay 5", 3*time.Hour)
	c.pending("b", "pay 6", 2*time.Hour)
	c.pending("c", "pay 7", time.Hour)
	restarted(t, c)
	approvalCodes.forget() // restarted again, minutes later
	n := len(c.sent)
	more := c.m.showWaiting()
	if ok, _ := c.says(a, "yes "+"2ABCD"); ok {
		t.Fatal("setup")
	}
	if ok, told := c.says(a, "yes "+approvalCodes.given(a.ID)); !ok {
		t.Fatal(told)
	}
	if !more {
		t.Errorf("nothing shows the other two any more (showAgainAfterStart ends when showWaiting is false); since the restart they got %d messages, all of the first", len(c.sent)-n)
	}
}

// The oldest is left unanswered: the rest must still come up some time.
func TestReview6AnUnansweredOneDoesNotHoldTheRest(t *testing.T) {
	c := newChat(t)
	c.pending("a", "pay 5", 3*time.Hour)
	c.pending("b", "pay 6", 2*time.Hour)
	restarted(t, c)
	list := c.sent[0]
	if !strings.Contains(list, "ask for it by its number") {
		t.Errorf("the list does not say how to see another: %q", list)
	}
	if err := c.m.showNumber(2); err != nil {
		t.Error(err)
	}
}

// Holds: a voided code leads to one new code, which approves.
func TestReview6AVoidedCodeIsNoCircle(t *testing.T) {
	c := newChat(t)
	p := c.pending("p1", "pay 5", time.Hour)
	code := shownCode(c, p)
	approvalCodes.Out("elsewhere " + code)
	n := len(c.sent)
	if ok, _ := c.says(p, "yes "+code); ok || len(c.sent) != n+1 {
		t.Fatalf("sent %q", c.sent[n:])
	}
	if ok, told := c.says(p, "yes "+approvalCodes.given(p.ID)); !ok {
		t.Error(told)
	}
}
