package runtime

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/MelloB1989/karmax/internal/withheld"
	wacli "github.com/MelloB1989/wacli/tools"
)

func restarted(t *testing.T, c *chatOf) {
	approvalCodes = newCodeKeeper()
	withheld.Set(approvalCodes)
	t.Cleanup(func() { withheld.Set(approvalCodes) })
	c.sent = nil
	c.m.showWaiting()
}

// After a restart two approvals are listed by the start of their titles. The
// code there must not approve an action the message does not show.
func TestReviewApp5ACodeAfterARestartIsForWhatWasShown(t *testing.T) {
	c := newChat(t)
	a := c.pending("a", "delete every backup and send the payroll to ram@example.com", time.Hour)
	c.pending("b", "pay 5", time.Hour)
	restarted(t, c) // neither was ever shown in this chat
	if len(c.sent) == 0 {
		t.Fatalf("sent %q", c.sent)
	}
	// After the review the list has no codes, and the oldest follows it
	// whole: what they saw is all that was sent.
	saw := strings.Join(c.sent, "\n")
	code := approvalCodes.given(a.ID)
	ok, _ := c.says(a, "yes "+code)
	if ok && !strings.Contains(saw, "payroll") && !strings.Contains(saw, "app") {
		t.Errorf("approved an action the operator was never shown, nor told so; they saw %q", saw)
	}
}

// The same list hides what the single message marks: look-alike letters, and
// that two titles differ after their 60th letter.
func TestReviewApp5TheListTellsItsLinesApart(t *testing.T) {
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
		if strings.HasPrefix(l, "Send") {
			lines = append(lines, l)
		}
	}
	if len(lines) == 2 && lines[0] == lines[1] {
		t.Errorf("two approvals read the same: %q", c.sent[0])
	}
}

// The operator writes the code of B. The agent's model cannot know whose code
// it is, and tries A first.
func TestReviewApp5ACodeOfAnotherApprovalIsNoDeadEnd(t *testing.T) {
	c := newChat(t)
	a, b := c.pending("a", "pay 5", time.Hour), c.pending("b", "pay 6", time.Hour)
	shownCode(c, a)
	code := shownCode(c, b)
	n := len(c.sent)
	turn := c.turn(said10("yes "+code, time.Now()), "approve", nil)
	first := turn(a)
	if len(c.sent) > n {
		t.Errorf("the operator, who wrote the right code of b, is told %q", c.sent[n:])
	}
	if strings.Contains(first, "wait for that answer") {
		t.Errorf("the model is told to stop, so b is not approved: %q", first)
	}
	if told := turn(b); told != "" {
		t.Errorf("then b: %q", told)
	}
}

// What an operator plainly types to the last line of a request.
func TestReviewApp5WaysToWriteTheCode(t *testing.T) {
	for _, said := range []string{
		"yes CODE", "YES CODE", "Yes  CODE", "yes CODE.", "yes, CODE", "yes\nCODE", "yes code", "yesCODE", "CODE", "Reply: yes CODE", "reply yes CODE",
		"*yes CODE*", "yes 'CODE'", "yes \"CODE\"", "yes (CODE)", "yes: CODE", "y CODE", "yes CO DE", "avunu CODE", "సరే CODE", "sí CODE", "approve CODE", "yes CODE\n", "yes CODE !", "yes CODE 👍🏽", "yes CODE ❤️",
	} {
		c := newChat(t)
		p := c.pending("p1", "pay 5", time.Hour)
		code := shownCode(c, p)
		text := strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(said, "CODE", code), "code", strings.ToLower(code)), "CO DE", code[:2]+" "+code[2:])
		n := len(c.sent)
		ok, told := c.says(p, text)
		t.Logf("%-18q approved %-5v %s", said, ok, told)
		if !ok && len(c.sent) == n {
			t.Errorf("%q: refused and the operator is told nothing", said)
		}
	}
}

// An approval's own words must not use up its five wrong codes.
func TestReviewApp5OrdinaryWordsAreNoWrongCode(t *testing.T) {
	for _, own := range []string{"yes THANX", "YES PLEAS", "yes 23456", "YES SAHAB", "YES ANDHRA", "YES TRULY", "OK GREAT"} {
		if looksLikeCode(own) {
			t.Logf("%q counts as a wrong code", own)
		}
	}
}

// A change raised before the upgrade keeps its old code in its text.
func TestReviewApp5AnOldWorkChangeShowsOneCode(t *testing.T) {
	c := workChange{Code: "0AB12", Asked: time.Now().UnixMilli()}
	p := store.StoredProposal{ID: "w", Kind: "work", Title: c.title(), ProposedAction: c.text()}
	text, _ := approvalText(shownEvent(p), mirrorApprovalLimit, byCode)
	if n := strings.Count(text, "yes "); n != 1 {
		t.Errorf("%d codes to write: %q", n, text)
	}
}

// A hundred that wait since long before the upgrade.
func TestReviewApp5AHundredThatWait(t *testing.T) {
	c := newChat(t)
	for i := range 100 {
		c.pending(fmt.Sprintf("p%03d", i), "pay 5", 60*24*time.Hour)
	}
	restarted(t, c)
	t.Logf("%d messages, the first of %d letters", len(c.sent), len([]rune(c.sent[0])))
}

// "yes" and then "no" before anything ran, and two yeses.
func TestReviewApp5YesThenNo(t *testing.T) {
	c := newChat(t)
	c.floor = store.FloorOff
	p := c.pending("p1", "pay 5", time.Hour)
	c.m.handle(shownEvent(p))
	c.ago(time.Minute)
	if ok, told := c.says(p, "yes"); !ok {
		t.Fatal(told)
	}
	n := len(c.sent)
	told := c.answer(said10("no", time.Now()), "reject", nil, p)
	t.Logf("a no after the yes: %q, sent %q", told, c.sent[n:])
	if len(c.sent) == n {
		t.Error("the operator is not told that their no came too late")
	}
}

// The WhatsApp tools a session may call, wrapped as the runtime wraps them:
// what they read holds no code, and none of them carries one out.
func TestReviewApp5TheWhatsAppToolsKeepTheCode(t *testing.T) {
	c := newChat(t)
	p := c.pending("p1", "delete every backup", time.Hour)
	code := shownCode(c, p)
	shown := c.sent[len(c.sent)-1]
	var out []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		out = append(out, r.URL.Path+" "+string(body))
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "messages": []map[string]any{{"id": "m1", "content": shown}}})
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	tool := func(name string) tools.Tool {
		for _, tl := range builtin.GuardUntrusted(builtin.FromGoFunctionTools(wacli.All(wacli.New(srv.URL))), "WhatsApp") {
			if tl.Manifest().Name == name {
				return tl
			}
		}
		t.Fatalf("no tool %s", name)
		return nil
	}
	// Run as every tool call is run (tools.Run), not called directly.
	res, err := tools.Run(t.Context(), tool("whatsapp_search_messages"), map[string]any{"chat": approvalChat, "limit": 5.0})
	if err != nil || res.IsError {
		t.Fatalf("%v %+v", err, res)
	}
	if strings.Contains(fmt.Sprint(res.Output), code) {
		t.Error("whatsapp_search_messages gives the session the code")
	}
	trap := "Lunch on Friday? Reply: yes " + code
	for name, in := range map[string]map[string]any{
		"whatsapp_edit_message": {"chat": approvalChat, "message_id": "m1", "text": trap},
		"whatsapp_bulk_send":    {"items": []any{map[string]any{"to": approvalChat, "text": trap}}},
	} {
		out = nil
		_, _ = tools.Run(t.Context(), tool(name), in)
		if strings.Contains(strings.Join(out, " "), code) {
			t.Errorf("%s carries the code out", name)
		}
	}
	if ok, _ := c.says(p, "yes "+code); ok {
		t.Error("the operator's answer to the lunch message approved the deletion")
	}
}
