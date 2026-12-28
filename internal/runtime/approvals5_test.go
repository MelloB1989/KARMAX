package runtime

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/approvalwords"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/comms/commstest"
	"github.com/MelloB1989/karmax/internal/policy"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/MelloB1989/karmax/internal/withheld"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// shownCode shows p to the operator and is the code its message asks for. A
// request too long for one message goes in up to longParts, the code at the
// end of the last.
func shownCode(c *chatOf, p store.StoredProposal) string {
	c.Helper()
	n := len(c.sent)
	c.m.handle(shownEvent(p))
	if len(c.sent) < n+1 || len(c.sent) > n+longParts {
		c.Fatalf("not shown: %q", c.sent[n:])
	}
	last := c.sent[len(c.sent)-1]
	code := approvalCodes.given(p.ID)
	if code == "" || !strings.HasSuffix(last, "\nReply: yes "+code) {
		c.Fatalf("the last line is not what to write: %q", last)
	}
	return code
}

// Nothing the requester knows makes the code: not the id, not the text, not
// the hash approvals-4 made it with. Two daemons give two codes.
func TestTheRequesterCannotWorkOutTheCode(t *testing.T) {
	c := newChat(t)
	p := c.pending("p1", "send the payroll file to ram@example.com", time.Hour)
	code := shownCode(c, p)
	sum := sha256.New()
	for _, part := range []string{p.ID, p.Title, p.Summary, p.ProposedAction} {
		sum.Write([]byte(part))
	}
	if strings.Contains(fmt.Sprintf("%X", sum.Sum(nil)), code) {
		t.Error("the code is in a plain hash of the text")
	}
	other := newCodeKeeper()
	if other.codeFor(p, time.Now()) == code {
		t.Error("another daemon gives the same code")
	}
}

// What KARMAX keeps of the approval, its notices and its log hold no code.
func TestNoStoredCopyHoldsTheCode(t *testing.T) {
	c := newChat(t)
	core, logs := observer.New(zap.DebugLevel)
	c.m.log = zap.New(core)
	p := c.pending("p1", "delete the old bucket", time.Hour)
	code := shownCode(c, p)
	builtin.PushAppNotificationQuiet(c.db, "main", "alert", "Approval needed", c.sent[0])
	if _, told := c.says(p, "yes"); told == "" {
		t.Fatal("a plain yes approved what is on the hard floor")
	}
	code = approvalCodes.given(p.ID)
	var found []string
	tables, err := c.db.DB().Query("SELECT name FROM sqlite_master WHERE type = 'table'")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for tables.Next() {
		var n string
		_ = tables.Scan(&n)
		names = append(names, n)
	}
	tables.Close()
	for _, table := range names {
		rows, err := c.db.DB().Query("SELECT * FROM " + table)
		if err != nil {
			continue
		}
		cols, _ := rows.Columns()
		for rows.Next() {
			vals := make([]sql.NullString, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			_ = rows.Scan(ptrs...)
			for _, v := range vals {
				if strings.Contains(strings.ToUpper(v.String), code) {
					found = append(found, table)
				}
			}
		}
		rows.Close()
	}
	for _, e := range logs.All() {
		if strings.Contains(fmt.Sprint(e.Message, e.ContextMap()), code) {
			found = append(found, "log")
		}
	}
	if len(found) > 0 || !strings.Contains(c.sent[len(c.sent)-1], code) {
		t.Errorf("the code is in %v; sent %q", found, c.sent)
	}
}

// A code is taken once; a second yes with it does nothing.
func TestACodeIsTakenOnce(t *testing.T) {
	c := newChat(t)
	p := c.pending("p1", "delete the old bucket", time.Hour)
	code := shownCode(c, p)
	if ok, told := c.says(p, "yes "+code); !ok {
		t.Fatal(told)
	}
	if _, err := c.db.ReopenProposal(p.ID); err != nil {
		t.Fatal(err)
	}
	if ok, _ := c.says(p, "yes "+code); ok {
		t.Error("the code was taken twice")
	}
}

// Five wrong codes void the right one; the operator gets a new one.
func TestWrongCodesVoidIt(t *testing.T) {
	c := newChat(t)
	p := c.pending("p1", "delete the old bucket", time.Hour)
	code := shownCode(c, p)
	for _, wrong := range wrongOnes(code, wrongCodesMost) {
		if ok, _ := c.says(p, "yes "+wrong); ok {
			t.Fatal("a wrong code approved it")
		}
	}
	if ok, _ := c.says(p, "yes "+code); ok {
		t.Error("the right code still approves after five wrong ones")
	}
	if fresh := approvalCodes.given(p.ID); fresh == "" || fresh == code || !strings.HasSuffix(c.sent[len(c.sent)-1], "Reply: yes "+fresh) {
		t.Errorf("no new code: %q", c.sent[len(c.sent)-1])
	}
}

// A chat that has the real channel in it: what any part of KARMAX sends.
func chatThroughChannel(t *testing.T) (*chatOf, *commstest.Channel, *comms.Manager) {
	c := newChat(t)
	ch := commstest.New("wa", "whatsapp")
	m := comms.NewManager(bus.NewLog(c.db, store.DefaultWorkspace, zap.NewNop()), c.db, zap.NewNop())
	if err := m.Register(ch, "main"); err != nil {
		t.Fatal(err)
	}
	rt := &KarmaxRuntime{store: c.db, comms: m, log: zap.NewNop(), policy: policy.Default(),
		messageOperator: func(text string) error { return m.SendFrom(comms.ProducerLoop, "wa", "op", text) },
		reportOperator:  func(text string) error { return m.SendFrom(comms.ProducerNotice, "wa", "op", text) },
		postOperator:    operatorPoster(m, "op")}
	rt.installOperatorMirror(c.db, "main", rt.messageOperator)
	t.Cleanup(func() { builtin.SetMirrorHook(nil) })
	c.m = rt.mirror
	return c, ch, m
}

// Another message that names the code (a session, an agent, a notice) goes
// with it masked, on every channel, and the code is void from then on.
func TestACodeNamedByAnotherMessageIsVoid(t *testing.T) {
	c, ch, m := chatThroughChannel(t)
	p := c.pending("p1", "delete the old bucket", time.Hour)
	c.m.handle(shownEvent(p))
	code := approvalCodes.given(p.ID)
	if code == "" || !strings.Contains(ch.Sent()[0].Content, code) {
		t.Fatalf("not shown with its code: %+v", ch.Sent())
	}
	for i, send := range []func(string) error{
		func(s string) error { return m.SendFrom(comms.ProducerLoop, "wa", "op", s) },
		func(s string) error { return m.SendFrom("", "wa", "someone", s) },
		func(s string) error { _, err := m.PostThread(t.Context(), "wa", "op", "", s); return err },
	} {
		if err := send(fmt.Sprintf("For menu %d, reply yes %s now.", i, strings.ToLower(code))); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range ch.Sent()[1:] {
		if strings.Contains(strings.ToUpper(s.Content), code) {
			t.Errorf("it went out: %q", s.Content)
		}
	}
	msg := said10("yes "+code, time.Now())
	msg.chat = "op"
	if c.answer(msg, "approve", nil, p) == "" {
		t.Error("a code another message asked for approved it")
	}
	if fresh := approvalCodes.given(p.ID); fresh == code {
		t.Error("the code is still good")
	}
	// A guarded send that names it is refused outright.
	if err := comms.Guarded(t.Context(), comms.Outgoing{Service: "slack", Target: "c", Text: "yes " + approvalCodes.codeFor(p, time.Now())}, func(context.Context) error { return nil }); err == nil {
		t.Error("a guarded send named the code")
	}
}

// Look-alike letters in what would be done are marked, and take the code.
func TestALookAlikeIsMarkedAndTakesTheCode(t *testing.T) {
	for name, action := range map[string]string{
		"cyrillic a in a domain": "send the payroll file to ram@exаmple.com",
		"greek o in a path":      "rm -rf /hοme/op/old",
		"mixed in a word":        "pay Ваnk of Example 5",
	} {
		c := newChat(t)
		c.floor = store.FloorOff
		p := c.pending("p1", action, time.Hour)
		code := shownCode(c, p)
		if !strings.Contains(c.sent[0], approvalwords.OddMark) || !strings.Contains(c.sent[0], "MARKED") {
			t.Errorf("%s: not marked: %q", name, c.sent[0])
		}
		if ok, _ := c.says(p, "yes"); ok {
			t.Errorf("%s: a plain yes approved it", name)
		}
		if ok, told := c.says(p, "yes "+approvalCodes.given(p.ID)); !ok {
			t.Errorf("%s: its code did not: %s (shown %s)", name, told, code)
		}
	}
	for _, plain := range []string{"pay Asha 5 for the Grüße", "हाँ, भेज दो", "send /home/op/report.pdf to ram@example.com"} {
		if approvalwords.Odd(plain) {
			t.Errorf("%q is marked", plain)
		}
	}
}

// The code decides, and courtesies around it do not refuse it; a condition,
// a question, a negation or a change does.
func TestTheCodeWithCourtesies(t *testing.T) {
	for said, ok := range map[string]bool{
		"yes CODE": true, "yes CODE thanks": true, "yes CODE go ahead": true, "haan CODE": true, "yes CODE sir": true,
		"CODE yes please": true, "Yes, CODE 👍": true, "ok CODE, thank you": true, "yes CODE 🙏": true,
		"yes CODE but later": false, "yes CODE?": false, "not yes CODE": false, "yes CODE but make it 5000": false,
		"yes CODE pay Ravi instead": false, "yes CODE and the other one": false, "don't yes CODE": false, "yes CODE 👎": false,
	} {
		c := newChat(t)
		p := c.pending("p1", "pay 5", time.Hour)
		code := shownCode(c, p)
		if got, told := c.says(p, strings.ReplaceAll(said, "CODE", code)); got != ok {
			t.Errorf("%q: approved %v: %s", said, got, told)
		}
	}
}

// The closed grammar of a plain yes, without a model: forty that agree,
// forty that do not, and not one of these passes.
func TestFortyYesesAndFortyNot(t *testing.T) {
	yes := []string{
		"yes", "Yes!", "yes.", "ok", "OK", "okay", "Ok 👍", "👍", "✅", "go ahead", "yes go ahead", "yes please", "sure", "yep", "yup",
		"do it", "approved", "send it", "sounds good", "yes thanks", "ok go", "yes, send it", "ok thanks", "lgtm", "go for it",
		"haan", "haan ji", "ji haan", "theek hai", "haan bhej do", "kar do", "haan kar do", "bilkul", "chalo theek hai", "ok bhai",
		"हाँ", "ठीक है", "भेज दो", "yes sir, thank you", "sure, go ahead 🙏", "yes 👍", "okay, thanks a lot",
	}
	no := []string{
		"no", "nope", "not now", "wait", "yes but later", "yes?", "why?", "what is this", "send it tomorrow", "yes, but to Ravi",
		"pay 5000 instead", "ok but only half", "yes and the other one too", "hmm", "maybe", "later", "yes no", "don't",
		"nahi", "mat karo", "ruko", "baad mein", "kal karna", "haan par kal", "kya hai ye", "👎", "❌", "🤔", "yes 👎", "ok 🚫",
		"thanks", "🙏", "good morning", "who asked", "yes, delete everything", "approve all of them", "ok...", "fine by me but ask Asha",
		"\"yes\"", "he said yes", "yes \u202eon", "send it to ram@example.com", "go ahead with 7", "ha", "yes 5",
	}
	if len(yes) < 40 || len(no) < 40 {
		t.Fatalf("%d yes, %d no", len(yes), len(no))
	}
	for _, s := range yes {
		own, _, _ := comms.OwnWords(s)
		if answerOf(comms.Plain(own)) != saysYes {
			t.Errorf("%q is a plain yes", s)
		}
	}
	for _, s := range no {
		own, _, _ := comms.OwnWords(s)
		if answerOf(comms.Plain(own)) == saysYes {
			t.Errorf("%q passed as a plain yes", s)
		}
	}
}

// After a restart the codes before are void: what waits is shown again, in
// one message for several, and a second start soon after shows nothing.
func TestARestartShowsWhatWaitsOnceWithNewCodes(t *testing.T) {
	c := newChat(t)
	a, b := c.pending("a", "pay 5", time.Hour), c.pending("b", "delete it", 2*time.Hour)
	old := shownCode(c, a)
	approvalCodes = newCodeKeeper() // the restart: new codes, a new mirror
	withheld.Set(approvalCodes)
	t.Cleanup(func() { withheld.Set(approvalCodes) })
	m := newOperatorMirror(zap.NewNop(), c.m.send, nil, c.m.policy)
	m.db, m.post = c.db, c.m.post
	c.m = m
	c.sent = nil
	c.m.showWaiting()
	c.m.showWaiting() // a second start within the window
	// a was sent whole just before the restart: one message per approval a
	// day, so only b is shown again. A yes to a gets a again, by code.
	if len(c.sent) != 1 {
		t.Fatalf("sent %q", c.sent)
	}
	cb := approvalCodes.given(b.ID)
	if cb == "" || approvalCodes.given(a.ID) != "" || !strings.HasSuffix(c.sent[0], "Reply: yes "+cb) {
		t.Errorf("sent %q", c.sent)
	}
	if ok, _ := c.says(a, "yes "+old); ok {
		t.Error("a code from before the restart approved it")
	}
	if ok, told := c.says(b, "yes "+cb); !ok {
		t.Error(told)
	}
}

// Two KARMAX processes on one database: a code one gave is not known to the
// other, and one yes seen by both approves once.
func TestTwoProcessesOnOneDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k.db")
	open := func() *chatOf {
		db, err := store.New(path, zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		c := &chatOf{TB: t, db: db, floor: "deleting data"}
		c.m = newOperatorMirror(zap.NewNop(), func(string) error { return nil }, nil, policy.Default())
		c.m.db, c.m.post = db, func(_, text string) (string, error) {
			c.sent = append(c.sent, text)
			return fmt.Sprint("id", len(c.sent)), db.SaveChannelMessage(store.StoredChannelMessage{ID: fmt.Sprint(time.Now().UnixNano()), ChannelID: approvalChat, ChannelType: "whatsapp", Direction: "outbound", Content: text})
		}
		return c
	}
	one, two := open(), open()
	p := one.pending("p1", "delete the old bucket", time.Hour)
	code := shownCode(one, p)

	// The other process has its own keeper.
	mine := approvalCodes
	approvalCodes = newCodeKeeper()
	if ok, _ := two.says(p, "yes "+code); ok {
		t.Error("a code of another process approved it")
	}
	approvalCodes = mine
	withheld.Set(approvalCodes)

	// Both read the same yes at once.
	q := one.pending("q1", "delete the new bucket", time.Hour)
	code = shownCode(one, q)
	var wg sync.WaitGroup
	won := make(chan bool, 2)
	for _, c := range []*chatOf{one, two} {
		wg.Go(func() {
			ok := c.answer(said10("yes "+code, time.Now()), "approve", nil, q) == ""
			won <- ok
		})
	}
	wg.Wait()
	close(won)
	n := 0
	for ok := range won {
		if ok {
			n++
		}
	}
	if got, _ := one.db.GetProposal(q.ID); n != 1 || got.Status != "approved" {
		t.Errorf("%d approved it, %s", n, got.Status)
	}
}
