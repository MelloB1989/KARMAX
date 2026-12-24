package runtime

import (
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// A plain yes to the hard floor is refused wherever it was written (in the
// app's chat, where no approval is shown, as an answer to nothing), and the refusal says that their chat has a message only when one
// was sent there.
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
