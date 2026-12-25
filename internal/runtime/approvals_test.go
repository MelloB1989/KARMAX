package runtime

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/api"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
)

func approving(c *chatOf, p store.StoredProposal, msg operatorAnswer) bool {
	c.Helper()
	return c.answer(msg, "approve", nil, p) == ""
}

func yesNow() operatorAnswer { return said10("yes", time.Now()) }

func (c *chatOf) lastSent() string {
	if len(c.sent) == 0 {
		return ""
	}
	return c.sent[len(c.sent)-1]
}

func notice(title string) builtin.MirrorEvent {
	return builtin.MirrorEvent{Kind: "notification", Title: title, Urgent: true, Critical: true}
}

// A plain yes is an answer to the last thing that was sent, and to a message it
// replies to by the platform's id.
func TestAPlainYesIsToTheLastThingSent(t *testing.T) {
	quote := func(text string) string { return "[replying to: " + text + "] yes" }
	for name, tc := range map[string]struct {
		do func(c *chatOf, p store.StoredProposal) operatorAnswer
		ok bool
	}{
		"right after it": {func(*chatOf, store.StoredProposal) operatorAnswer { return yesNow() }, true},
		"after another question": {func(c *chatOf, _ store.StoredProposal) operatorAnswer {
			c.m.handle(notice("Shall I order lunch?"))
			return yesNow()
		}, false},
		"after a status line that something else in KARMAX sent": {func(c *chatOf, _ store.StoredProposal) operatorAnswer {
			if err := c.db.SaveChannelMessage(store.StoredChannelMessage{ID: "s", ChannelID: "+1 555-0100", ChannelType: "whatsapp", Direction: "outbound", Content: "Still on it."}); err != nil {
				c.Fatal(err)
			}
			return yesNow()
		}, false},
		"after something sent to somebody else": {func(c *chatOf, _ store.StoredProposal) operatorAnswer {
			if err := c.db.SaveChannelMessage(store.StoredChannelMessage{ID: "s", ChannelID: "15550177", ChannelType: "whatsapp", Direction: "outbound", Content: "Hello."}); err != nil {
				c.Fatal(err)
			}
			return yesNow()
		}, true},
		"quoting the other question": {func(c *chatOf, _ store.StoredProposal) operatorAnswer {
			return said10(quote("Shall I order lunch?"), time.Now())
		}, false},
		"quoting its text, with no id": {func(c *chatOf, _ store.StoredProposal) operatorAnswer {
			return said10(quote(c.sent[0]), time.Now())
		}, false},
		"under a quote mark": {func(c *chatOf, _ store.StoredProposal) operatorAnswer {
			return said10("> Shall I order lunch?\nyes", time.Now())
		}, false},
		"a reply to it, after another question": {func(c *chatOf, _ store.StoredProposal) operatorAnswer {
			c.m.handle(notice("Shall I order lunch?"))
			msg := said10(quote(c.sent[0]), time.Now())
			msg.replyTo = "whatsapp:" + approvalChat + "@s.whatsapp.net/id0"
			return msg
		}, true},
		"a reply to the other question, quoting this": {func(c *chatOf, _ store.StoredProposal) operatorAnswer {
			c.m.handle(notice("Shall I order lunch?"))
			msg := said10(quote(c.sent[0]), time.Now())
			msg.replyTo = "whatsapp:" + approvalChat + "@s.whatsapp.net/id1"
			return msg
		}, false},
		"a reply to it, 40 days on": {func(c *chatOf, _ store.StoredProposal) operatorAnswer {
			c.ago(40 * 24 * time.Hour)
			msg := yesNow()
			msg.replyTo = "whatsapp:x/id0"
			return msg
		}, true},
		"25 hours on": {func(c *chatOf, _ store.StoredProposal) operatorAnswer { c.ago(25 * time.Hour); return yesNow() }, false},
		"in another chat": {func(*chatOf, store.StoredProposal) operatorAnswer {
			msg := yesNow()
			msg.chat = "15550177@s.whatsapp.net"
			return msg
		}, false},
		"in the app's chat": {func(*chatOf, store.StoredProposal) operatorAnswer {
			return messageOf(bus.NewEvent("api.chat", "main", map[string]any{"content": "yes"}))
		}, false},
		"written before it was sent": {func(*chatOf, store.StoredProposal) operatorAnswer {
			msg := yesNow()
			msg.written = time.Now().Add(-10 * time.Minute)
			return msg
		}, false},
		"held up on the way, with a question sent meanwhile": {func(c *chatOf, _ store.StoredProposal) operatorAnswer {
			c.ago(time.Minute)
			c.m.handle(notice("Shall I order lunch?"))
			msg := yesNow()
			msg.written = time.Now().Add(-10 * time.Second)
			return msg
		}, false},
		"forwarded": {func(*chatOf, store.StoredProposal) operatorAnswer {
			msg, yes := yesNow(), true
			msg.forwarded = &yes
			return msg
		}, false},
		// Off the hard floor a chat that cannot say whether a message was
		// forwarded is taken at its word, as before (the plan doc's limits).
		"where nothing says whether it was forwarded": {func(*chatOf, store.StoredProposal) operatorAnswer {
			msg := yesNow()
			msg.forwarded = nil
			return msg
		}, true},
	} {
		c := newChat(t)
		c.floor = store.FloorOff
		p := c.pending("p1", "delete the bucket", time.Hour)
		c.m.handle(shownEvent(p))
		c.ago(20 * time.Second)
		msg := tc.do(c, p)
		n := len(c.sent)
		if ok := approving(c, p, msg); ok != tc.ok {
			t.Errorf("%s: approved %v", name, ok)
		} else if late := name == "written before it was sent"; !ok && !late && (len(c.sent) != n+1 || !strings.Contains(c.lastSent(), "yes "+answerCode(p))) {
			t.Errorf("%s: the operator was sent %q", name, c.sent[n:])
		}
	}
}

// An approval that comes in while they answer something else.
func TestAYesWithinSecondsIsNotTakenForAnAnswer(t *testing.T) {
	c := newChat(t)
	c.m.handle(notice("Shall I order lunch?"))
	c.ago(time.Minute)
	p := c.pending("p1", "delete the bucket", 0)
	c.m.handle(shownEvent(p))
	if approving(c, p, said10("yes", time.Now().Add(-8*time.Second))) {
		t.Error("approved")
	}
}

// A plain yes with two approvals shown since the operator last wrote is to
// neither: they are asked which, with each one's code.
func TestAYesBelongsToTheApprovalShownLast(t *testing.T) {
	c := newChat(t)
	c.floor = store.FloorOff
	a := c.pending("a", "pay 5", 2*time.Hour)
	c.m.handle(shownEvent(a))
	c.ago(time.Minute)
	b := c.pending("b", "delete it", time.Hour)
	c.m.handle(shownEvent(b))
	c.ago(20 * time.Second)
	yes := c.turn(yesNow(), "approve", nil)
	if yes(a) == "" || yes(b) == "" {
		t.Error("approved")
	}
	// Asked which: a list without codes, then each whole with its code.
	if c.status(a) != "pending" || c.status(b) != "pending" || len(c.sent) != 5 || looksLikeCode(c.sent[2]) ||
		!strings.HasSuffix(c.sent[3], "Reply: yes "+answerCode(a)) || !strings.HasSuffix(c.sent[4], "Reply: yes "+answerCode(b)) {
		t.Errorf("%s %s, sent %q", c.status(a), c.status(b), c.sent)
	}
	// Each by its code from that question.
	if !approving(c, a, said10("yes "+answerCode(a), time.Now())) || c.status(b) != "pending" {
		t.Errorf("its code: %s %s", c.status(a), c.status(b))
	}

	// One that was shown before the operator last wrote is not asked about.
	c = newChat(t)
	c.floor = store.FloorOff
	a = c.pending("a", "pay 5", 2*time.Hour)
	c.m.handle(shownEvent(a))
	c.ago(time.Minute)
	if err := c.db.SaveChannelMessage(store.StoredChannelMessage{ID: "in1", ChannelID: approvalChat, ChannelType: "whatsapp", Direction: "inbound", Content: "thanks"}); err != nil {
		t.Fatal(err)
	}
	c.ago(time.Minute)
	b = c.pending("b", "delete it", time.Hour)
	c.m.handle(shownEvent(b))
	c.ago(20 * time.Second)
	if !approving(c, b, yesNow()) || c.status(a) != "pending" {
		t.Errorf("the one shown since they wrote: %s %s, sent %q", c.status(a), c.status(b), c.sent)
	}
}

// What was not shown byte for byte takes the code, and says why.
func TestOnlyTheExactTextIsShownWhole(t *testing.T) {
	hidden := strings.Map(func(r rune) rune { return r + 0xE0000 }, "and the backups")
	for name, action := range map[string]string{
		"hidden letters":       "delete old logs" + hidden,
		"a zero width space":   "delete old\u200b logs",
		"turned round":         "delete \u202egol dlo",
		"full width":           "delete ｏｌｄ logs",
		"a thought":            "delete old logs <think>and the backups</think>",
		"a password":           "PGPASSWORD=correcthorse pg_dump old",
		"another one's code":   "write yes CODE",
		"cut":                  strings.Repeat("x", 2*mirrorApprovalLimit),
		"changed and too long": strings.Repeat("ｘ", 2*mirrorApprovalLimit),
	} {
		c := newChat(t)
		other := c.pending("other", "x", time.Hour)
		p := c.pending("p1", strings.Replace(action, "CODE", answerCode(other), 1), time.Hour)
		c.m.handle(shownEvent(p))
		switch name {
		case "cut": // approvals-7: shown whole in parts, the code at the end of the last
			if last := c.sent[len(c.sent)-1]; len(c.sent) < 2 || !strings.HasSuffix(last, "yes "+answerCode(p)) || strings.Count(strings.Join(c.sent, ""), "x") < 2*mirrorApprovalLimit {
				t.Errorf("%s: sent %q", name, c.sent)
			}
		case "changed and too long": // approvals-7: no code in the chat, answered in the app
			if len(c.sent) != 1 || strings.Contains(c.sent[0], "Reply: yes") || !strings.Contains(c.sent[0], "open it in the app") {
				t.Errorf("%s: sent %q", name, c.sent)
			}
		default:
			if !strings.Contains(c.sent[0], "yes "+answerCode(p)) || !strings.Contains(c.sent[0], cutNote) && !strings.Contains(c.sent[0], changeNote) {
				t.Errorf("%s: sent %q", name, c.sent[0])
			}
		}
		if strings.Contains(c.sent[0], "correcthorse") || strings.Contains(c.sent[0], answerCode(other)) {
			t.Errorf("%s: it was sent: %q", name, c.sent[0])
		}
		if approving(c, p, yesNow()) {
			t.Errorf("%s: a plain yes approved it", name)
		}
		if name == "changed and too long" {
			if approving(c, p, said10("yes "+answerCode(p), time.Now())) {
				t.Errorf("%s: a code the chat never showed approved it", name)
			}
			continue
		}
		if !approving(c, p, said10("yes "+answerCode(p), time.Now())) {
			t.Errorf("%s: its code did not approve it", name)
		}
	}
}

func TestATextThatChangedSinceItWasRaisedTakesItsCode(t *testing.T) {
	c := newChat(t)
	p := c.pending("p1", "pay 5", time.Hour)
	if _, err := c.db.DB().Exec("UPDATE proposals SET proposed_action = 'pay 5000' WHERE id = 'p1'"); err != nil {
		t.Fatal(err)
	}
	now, _ := c.db.GetProposal("p1")
	c.m.handle(shownEvent(*now))
	if approving(c, *now, yesNow()) || approving(c, *now, said10("yes "+answerCode(p), time.Now())) {
		t.Error("approved")
	}
	if !approving(c, *now, said10("yes "+answerCode(*now), time.Now())) {
		t.Error("its code did not approve what was shown last")
	}
}

// Known to be off the hard floor, one is answered without a code from the
// start; any other says at once what to write.
func TestTheFirstMessageSaysHowToAnswer(t *testing.T) {
	c := newChat(t)
	off := c.pending("off", "reply to Asha", time.Hour)
	if _, err := c.db.DB().Exec("UPDATE proposals SET floor = ?", store.FloorOff); err != nil {
		t.Fatal(err)
	}
	p, _ := c.db.GetProposal(off.ID)
	c.m.showApproval(shownEvent(*p), "")
	if strings.Contains(c.sent[0], "yes ") {
		t.Errorf("%q", c.sent[0])
	}
	msg := yesNow()
	msg.forwarded = nil
	if !approving(c, *p, msg) {
		t.Errorf("a plain yes did not do: %q", c.sent)
	}

	c = newChat(t)
	q := c.pending("p1", "delete it", time.Hour)
	c.m.handle(shownEvent(q))
	msg = said10("Yes "+strings.ToLower(answerCode(q))+".", time.Now())
	msg.forwarded = nil
	if !strings.Contains(c.sent[0], "yes "+answerCode(q)) || !approving(c, q, msg) || len(c.sent) != 1 {
		t.Errorf("sent %q", c.sent)
	}
}

func TestASignTakesACodeBack(t *testing.T) {
	c := newChat(t)
	p := c.raised("p1", "pay 5", time.Hour)
	for _, sign := range []string{"👎", "❌", "🚫", "🤔"} {
		if approving(c, p, said10("yes "+answerCode(p)+" "+sign, time.Now())) {
			t.Errorf("%s approved it", sign)
		}
	}
	if !approving(c, p, said10("yes "+answerCode(p)+" 👍", time.Now())) {
		t.Error("a thumbs up did not")
	}
}

// Only the operator's no rejects, and the note is what they wrote.
func TestOnlyTheOperatorsNoRejects(t *testing.T) {
	for said, want := range map[string]string{
		"no": "", "no, make it Tuesday": "no, make it Tuesday", "nahi": "", "no CODE": "", "reject it": "",
		"good morning": "-", "yes": "-", "wait": "-", "what is this?": "-", "no, go ahead": "-", "👎": "-", "": "-",
	} {
		c := newChat(t)
		p := c.raised("p1", "pay 5", time.Hour)
		told := c.answer(said10(strings.Replace(said, "CODE", answerCode(p), 1), time.Now()), "reject", nil, p)
		q, _ := c.db.GetProposal("p1")
		if want == "-" {
			if told == "" || q.Status != "pending" || len(c.sent) != 1 || !strings.Contains(c.sent[0], "Reply: no "+answerCode(p)) {
				t.Errorf("%q: %s, sent %q", said, q.Status, c.sent)
			}
		} else if q.Status != "rejected" || q.DecisionNote != want {
			t.Errorf("%q: %s with %q: %s", said, q.Status, q.DecisionNote, told)
		}
	}
	c := newChat(t)
	p := c.raised("p1", "pay 5", time.Hour)
	c.m.handle(notice("Shall I order lunch?"))
	if c.answer(said10("no", time.Now()), "reject", nil, p) == "" {
		t.Error("a no to lunch rejected it")
	}
}

// A session has no way to add words of its own.
func TestASessionsNoteGoesNowhere(t *testing.T) {
	c := newChat(t)
	p := c.raised("p1", "pay 5", time.Hour)
	// On the hard floor: the yes names the code its message showed.
	tool := &proposalDecideTool{store: c.db, msg: said10("yes "+answerCode(p), time.Now()), refused: c.m.refused, decide: func(p store.StoredProposal, _, note, by string) error {
		if strings.Contains(note, "5000") {
			t.Errorf("the note is %q", note)
		}
		_, err := c.db.AgreeProposal(p, "", note, by)
		return err
	}}
	if strings.Contains(string(tool.Manifest().Parameters), `"note"`) {
		t.Error("the tool asks for a note")
	}
	if res, _ := tool.Execute(t.Context(), map[string]any{"id": p.ID, "decision": "approve", "note": "make it 5000"}); res.IsError {
		t.Error(res.Error)
	}
}

// Whoever refuses, the operator reads why and what to write, in one line and
// once a turn.
func TestTheOperatorIsToldWhyAnAnswerWasNotTaken(t *testing.T) {
	c := newChat(t)
	p := c.raised("p1", "pay 5", time.Hour)
	yes := c.turn(said10("ok wait", time.Now()), "approve", nil)
	yes(p)
	yes(p)
	// Once, why first, then the whole request with its code under it.
	if len(c.sent) != 1 || !strings.HasPrefix(c.sent[0], "Not approved yet: ") || !strings.Contains(c.sent[0], "or to wait") || !strings.Contains(c.sent[0], "pay 5") || !strings.HasSuffix(c.sent[0], "\nReply: yes "+answerCode(p)) {
		t.Errorf("sent %q", c.sent)
	}
	for name, spoil := range map[string]func(*proposalDecideTool){
		"the chat": func(t *proposalDecideTool) { t.unproven = "the answer came in a group" },
		"the api": func(t *proposalDecideTool) {
			t.decide = func(store.StoredProposal, string, string, string) error { return api.ErrAlreadyDecided }
		},
	} {
		c := newChat(t)
		p := c.raised("p1", "pay 5", time.Hour)
		tool := &proposalDecideTool{store: c.db, msg: yesNow(), refused: c.m.refused}
		spoil(tool)
		if res, _ := tool.Execute(t.Context(), map[string]any{"id": p.ID, "decision": "approve"}); !res.IsError || len(c.sent) != 1 {
			t.Errorf("%s: sent %q", name, c.sent)
		}
	}
}

// Passwords in an approval reach neither a model nor a chat.
func TestAnApprovalsPasswordsAreMasked(t *testing.T) {
	c := newChat(t)
	const secret = "correcthorse"
	p := c.pending("p1", "PGPASSWORD="+secret+" pg_dump old", time.Hour)
	var seen []any
	j := &judge{sure: []float64{1}}
	c.m.decide = j.decide
	c.m.classifyFloor(t.Context(), shownEvent(p))
	for _, state := range j.asked {
		seen = append(seen, state)
	}
	list, err := (&proposalListTool{store: c.db, show: c.m.askByCode}).Execute(t.Context(), map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	doc, _ := json.Marshal([]any{seen, list.Output, c.sent})
	if len(j.asked) != 1 || len(c.sent) != 1 || strings.Contains(string(doc), secret) {
		t.Errorf("%d questions, %d sent: %s", len(j.asked), len(c.sent), doc)
	}
}

func TestTheChannelsFlagsReachTheAnswer(t *testing.T) {
	e := bus.NewEvent(bus.EventCommsMessage, "main", map[string]any{"content": "yes", "channel_id": "c", "channel_type": "whatsapp", "reply_to_id": "whatsapp:c/1"})
	if m := messageOf(e); m.forwarded != nil || m.replyTo != "whatsapp:c/1" || m.chat != "c" || m.kind != "whatsapp" {
		t.Errorf("%+v", m)
	}
	e.Payload[comms.PayloadForwarded] = true
	if m := messageOf(e); m.forwarded == nil || !*m.forwarded {
		t.Errorf("%+v", m)
	}
}

// What the operator quotes is not what they say.
func TestACodeIsReadApartFromWhatItQuotes(t *testing.T) {
	const quote = "[replying to: "
	for name, tc := range map[string]struct {
		said string
		ok   bool
	}{
		"the code in a reply":          {quote + "pay the rent] yes CODE", true},
		"in a reply that has brackets": {quote + "SHOWN] yes CODE", false},
		"under the quote of something": {"> pay the rent\nyes CODE", true},
		"the code in the quote only":   {quote + "SHOWN] yes", false},
		"the answer in the quote":      {quote + "yes CODE] who asked this?", false},
		"an answer past a bracket":     {quote + "x] yes CODE] ok", false},
		"a quote that never ends":      {quote + "yes CODE", false},
		"no telling where it ends":     {quote + "a [b] c] yes CODE", false},
		"behind a quote mark":          {"> yes CODE", false},
		"behind an escaped one":        {"&gt; yes CODE\nwho wrote this?", false},
		"in quotation marks":           {`"yes CODE"`, false},
		"a question":                   {"yes CODE?", false},
		"only a quote":                 {quote + "yes, do it]", false},
	} {
		c := newChat(t)
		p := c.pending("p1", "delete [all] of it "+strings.Repeat("x", 2*mirrorApprovalLimit), time.Hour)
		c.m.handle(shownEvent(p))
		said := strings.NewReplacer("SHOWN", c.sent[0], "CODE", answerCode(p)).Replace(tc.said)
		if ok, told := c.says(p, said); ok != tc.ok {
			t.Errorf("%s: approved %v, told %q", name, ok, told)
		}
	}
}

// From before KARMAX kept what it showed; and what never reached the chat.
func TestWhatNothingSaysWasShownTakesItsCode(t *testing.T) {
	c := newChat(t)
	old := c.pending("old", "pay 5", time.Hour)
	if ok, _ := c.says(old, "yes"); ok || len(c.sent) != 1 || !strings.Contains(c.sent[0], "yes "+answerCode(old)) || !strings.Contains(c.sent[0], "pay 5") {
		t.Errorf("sent %q", c.sent)
	}
	c = newChat(t)
	c.down = true
	lost := c.pending("lost", "pay 5", time.Hour)
	c.m.handle(shownEvent(lost))
	if ok, told := c.says(lost, "yes"); ok || !strings.Contains(told, "in the app") {
		t.Error(told)
	}
	c.down = false
	res, err := (&proposalListTool{store: c.db, show: c.m.askByCode}).Execute(t.Context(), map[string]any{})
	if err != nil || res.IsError || len(c.sent) != 0 {
		t.Errorf("listing sent what was never sent: %q", c.sent)
	}
	if ok, _ := c.says(lost, "yes"); ok || len(c.sent) != 1 {
		t.Errorf("sent %q", c.sent)
	}
	if ok, told := c.says(lost, "yes "+answerCode(lost)); !ok {
		t.Error(told)
	}
	raisedAfter := c.pending("after", "pay 6", 0)
	if told := c.answer(said10("yes, pay 6", time.Now().Add(-time.Hour)), "approve", nil, raisedAfter); !strings.Contains(told, "asked after") || len(c.sent) != 2 || !strings.Contains(c.sent[1], "yes "+answerCode(raisedAfter)) { // never silence: asked again with its code (review 10)
		t.Errorf("%q, sent %q", told, c.sent)
	}
}

// A yes whose text changed before it was carried out is asked for again, and a
// second time takes the new text's code.
func TestARunOfAnotherTextIsAskedForAgain(t *testing.T) {
	c := newChat(t)
	c.floor = store.FloorOff
	p := c.raised("p1", "pay 5", time.Hour)
	if ok, told := c.says(p, "yes"); !ok {
		t.Fatal(told)
	}
	if _, err := c.db.DB().Exec("UPDATE proposals SET proposed_action = 'pay 5000'"); err != nil {
		t.Fatal(err)
	}
	q, _ := c.db.GetProposal("p1")
	if _, same := q.Agreed(); same {
		t.Fatal("the change is not seen")
	}
	if again, err := c.db.ReopenProposal("p1"); err != nil || !again {
		t.Fatal(again, err)
	}
	if err := c.m.refused(*q, "yes", "its text changed"); err != nil {
		t.Fatal(err)
	}
	q, _ = c.db.GetProposal("p1")
	if len(c.sent) != 1 || !strings.Contains(c.sent[0], "pay 5000") || !strings.Contains(c.sent[0], "yes "+answerCode(*q)) || approving(c, *q, yesNow()) {
		t.Errorf("sent %q", c.sent)
	}
	if !slices.Contains([]string{""}, q.RunState) || !approving(c, *q, said10(fmt.Sprint("yes ", answerCode(*q)), time.Now())) {
		t.Error("its code did not approve it")
	}
}
