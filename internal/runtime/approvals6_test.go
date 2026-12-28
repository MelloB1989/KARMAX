package runtime

import (
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/approvalwords"
	"github.com/MelloB1989/karmax/internal/store"
)

// A plain yes to the hard floor is refused wherever it was written (in the
// app's chat, where no approval is shown, as an answer to nothing), and the
// refusal says that their chat has a message only when one was sent there.
func TestAFloorRefusalSaysOnlyWhatWasSent(t *testing.T) {
	inApp := operatorAnswer{text: "yes", written: time.Now().Add(10 * time.Second), arrived: time.Now().Add(10 * time.Second)}
	for name, msg := range map[string]operatorAnswer{"whatsapp": yesNow(), "the app": inApp} {
		for _, how := range []string{"sent", "down", "no chat"} {
			c := newChat(t)
			p := c.raised("p1", "pay 5", time.Hour)
			c.down = how == "down"
			decided := false
			tool := &proposalDecideTool{store: c.db, msg: msg, decide: func(store.StoredProposal, string, string, string) error {
				decided = true
				return nil
			}}
			if how != "no chat" {
				tool.refused = c.m.refused
			}
			res, _ := tool.Execute(t.Context(), map[string]any{"id": p.ID, "decision": "approve"})
			told := strings.Contains(res.Error, "Their chat has a message")
			switch {
			case !res.IsError || decided:
				t.Errorf("%s, %s: a plain yes approved what is on the hard floor", name, how)
			case name == "whatsapp" && !strings.Contains(res.Error, "it is on the hard floor"):
				t.Errorf("%s, %s: %s", name, how, res.Error)
			case how == "sent" && (!told || len(c.sent) != 1 || !strings.HasSuffix(c.sent[0], "Reply: yes "+answerCode(p))):
				t.Errorf("%s, %s: %s, sent %q", name, how, res.Error, c.sent)
			case how != "sent" && (told || len(c.sent) != 0 || !strings.Contains(res.Error, "answer it in the app")):
				t.Errorf("%s, %s: %s, sent %q", name, how, res.Error, c.sent)
			}
		}
	}
}

// A proposal nothing has classified is on the hard floor until something
// does, and the operator is told so in those words.
func TestAPlainYesToWhatNobodyClassifiedSaysSo(t *testing.T) {
	c := newChat(t)
	c.floor = ""
	p := c.raised("p1", "pay 5", time.Hour)
	tool := &proposalDecideTool{store: c.db, msg: yesNow(), refused: c.m.refused, decide: func(store.StoredProposal, string, string, string) error {
		t.Error("a plain yes approved what nobody classified")
		return nil
	}}
	res, _ := tool.Execute(t.Context(), map[string]any{"id": p.ID, "decision": "approve"})
	why := "it has not been classified as off the hard floor"
	if !res.IsError || !strings.Contains(res.Error, why) || len(c.sent) != 1 || !strings.Contains(c.sent[0], why) {
		t.Errorf("%s, sent %q", res.Error, c.sent)
	}
	if ok, told := c.says(p, "yes "+answerCode(p)); !ok {
		t.Errorf("its code did not approve it: %s", told)
	}
}

// The whole last line copied, with an end sign or an emoji after it, approves.
func TestTheLastLineCopiedApproves(t *testing.T) {
	for _, said := range []string{"Reply: yes CODE", "reply yes CODE", "Reply: yes CODE.", "Reply: yes CODE 👍", "yes CODE ❤️", "Reply: yes CODE ❤️", "yes CODE!"} {
		c := newChat(t)
		p := c.pending("p1", "pay 5", time.Hour)
		code := shownCode(c, p)
		if ok, told := c.says(p, strings.ReplaceAll(said, "CODE", code)); !ok {
			t.Errorf("%q: %s", said, told)
		}
	}
}

// A code has a digit and a letter, so that an ordinary word after a yes is
// never taken for a wrong one, and does not count towards the five.
func TestAnOrdinaryWordIsNoWrongCode(t *testing.T) {
	for _, own := range []string{"yes THANX", "YES PLEAS", "yes 23456", "YES SAHAB", "YES TRULY", "OK GREAT", "yes 99999"} {
		if looksLikeCode(own) {
			t.Errorf("%q counts as a wrong code", own)
		}
	}
	for _, own := range []string{"yes K7QMX", "yes k7qmx", "yes 2ABCD"} {
		if !looksLikeCode(own) {
			t.Errorf("%q is not taken for a code", own)
		}
	}
	k := newCodeKeeper()
	for i := range 2000 {
		code := k.codeFor(store.StoredProposal{ID: "p", Title: strings.Repeat("x", i)}, time.Now())
		if !strings.ContainsAny(code, "23456789") || strings.Trim(code, "23456789") == "" {
			t.Fatalf("code %q lacks a digit or a letter", code)
		}
	}
	c := newChat(t)
	p := c.pending("p1", "pay 5", time.Hour)
	code := shownCode(c, p)
	for range wrongCodesMost + 1 {
		c.says(p, "yes TRULY")
	}
	if approvalCodes.given(p.ID) != code {
		t.Error("ordinary words used up the code")
	}
}

// After a restart: a list without codes that says how many wait, then the
// whole request of the oldest with its code; the next once that one is
// decided, or any by its number.
func TestAfterARestartOneIsShownWholeAtATime(t *testing.T) {
	c := newChat(t)
	old, mid, last := c.pending("old", "pay 5 to the old one", 3*time.Hour), c.pending("mid", "pay 6", 2*time.Hour), c.pending("new", "pay 7", time.Hour)
	restarted(t, c)
	if len(c.sent) != 2 {
		t.Fatalf("sent %q", c.sent)
	}
	if !strings.Contains(c.sent[0], "3 approvals wait") || looksLikeCode(c.sent[0]) {
		t.Errorf("the list: %q", c.sent[0])
	}
	if code := approvalCodes.given(old.ID); code == "" || !strings.Contains(c.sent[1], "pay 5 to the old one") || !strings.HasSuffix(c.sent[1], "Reply: yes "+code) {
		t.Errorf("the oldest: %q", c.sent[1])
	}
	if approvalCodes.given(mid.ID)+approvalCodes.given(last.ID) != "" {
		t.Error("a code was given for what was not shown whole")
	}
	c.m.showNextWaiting()
	if len(c.sent) != 2 {
		t.Errorf("the next was shown before the oldest was decided: %q", c.sent[2:])
	}
	if ok, told := c.says(old, "yes "+approvalCodes.given(old.ID)); !ok {
		t.Fatal(told)
	}
	n := len(c.sent)
	c.m.showNextWaiting()
	if len(c.sent) != n+1 || !strings.Contains(c.sent[n], "pay 6") || !strings.HasSuffix(c.sent[n], "Reply: yes "+approvalCodes.given(mid.ID)) {
		t.Errorf("the next: %q", c.sent[n:])
	}
	if err := c.m.showNumber(3); err != nil || !strings.Contains(c.sent[len(c.sent)-1], "pay 7") {
		t.Errorf("number 3: %v, %q", err, c.sent[len(c.sent)-1])
	}
	if c.m.showNumber(1) == nil || c.m.showNumber(9) == nil {
		t.Error("a decided one, or one not on the list, was shown")
	}
}

// Two lines of the list never read the same, and look-alike letters are marked.
func TestTheListAfterARestartTellsItsLinesApart(t *testing.T) {
	c := newChat(t)
	long := strings.Repeat("Send the monthly statement ", 3)
	for _, id := range []string{"x", "y"} {
		if err := c.db.CreateProposal(store.StoredProposal{ID: id, AgentID: "main", Title: long + "to " + id + "@ex\u0430mple.com", ProposedAction: "send " + id, Floor: "money"}); err != nil {
			t.Fatal(err)
		}
	}
	restarted(t, c)
	var lines []string
	for _, l := range strings.Split(c.sent[0], "\n") {
		if _, title, ok := strings.Cut(l, ". "); ok && strings.Contains(title, "Send") {
			lines = append(lines, title)
		}
	}
	if len(lines) != 2 || lines[0] == lines[1] || !strings.Contains(lines[0], approvalwords.OddMark) {
		t.Errorf("the list: %q", c.sent[0])
	}
}

// The operator asks for one by its number; only their own turn can.
func TestOneIsAskedForByItsNumber(t *testing.T) {
	c := newChat(t)
	c.pending("old", "pay 5", 2*time.Hour)
	c.pending("new", "pay 7", time.Hour)
	restarted(t, c)
	n := len(c.sent)
	if res, _ := (&proposalListTool{store: c.db}).Execute(t.Context(), map[string]any{"number": 2.0}); !res.IsError || len(c.sent) != n {
		t.Errorf("a turn that is not the operator's showed one: %+v", res)
	}
	list := &proposalListTool{store: c.db, show: c.m.askByCode, showNumber: c.m.showNumber}
	if res, _ := list.Execute(t.Context(), map[string]any{"number": 2.0}); res.IsError || len(c.sent) != n+1 || !strings.Contains(c.sent[n], "pay 7") {
		t.Errorf("%+v, sent %q", res, c.sent[n:])
	}
}

// A code stands only under the whole request: when a yes is refused, and when
// the operator is asked which one they answered.
func TestACodeStandsOnlyUnderTheWholeRequest(t *testing.T) {
	c := newChat(t)
	p := c.raised("p1", "pay 5 to the landlord of the flat", time.Hour)
	c.says(p, "yes")
	if len(c.sent) != 1 || !strings.Contains(c.sent[0], "landlord of the flat") || !strings.HasSuffix(c.sent[0], "Reply: yes "+approvalCodes.given(p.ID)) {
		t.Errorf("refused: %q", c.sent)
	}
	c = newChat(t)
	a, b := c.pending("a", "pay 5 to the landlord", time.Hour), c.pending("b", "pay 6 to the plumber", time.Hour)
	shownCode(c, a)
	shownCode(c, b)
	n := len(c.sent)
	c.says(a, "yes")
	for _, s := range c.sent[n:] {
		for _, q := range []store.StoredProposal{a, b} {
			if code := approvalCodes.given(q.ID); strings.Contains(s, code) && !strings.Contains(s, q.ProposedAction) {
				t.Errorf("the code of %s stands under less than the request: %q", q.ID, s)
			}
		}
	}
	if len(c.sent) == n {
		t.Error("nobody asked which")
	}
}
