package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/comms/commstest"
	"github.com/MelloB1989/karmax/internal/policy"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

func longApproval(action string) store.StoredProposal {
	return store.StoredProposal{ID: uuid.New().String(), AgentID: "main", Title: "Löschen des Eimers 🪣", Summary: strings.Repeat("Grüße 🙂 ", 400), ProposedAction: action, Floor: "deleting data"}
}

// What tells the operator what to do is whole, whatever the rest is and however
// little room there is.
func TestAnApprovalKeepsItsFixedPart(t *testing.T) {
	c := workChange{Item: "w_1", Title: strings.Repeat("ü", 80), Company: "alpha", Dismiss: strings.Repeat("🙂", 300), Caller: `"task:t1"`, Asked: time.Now().UnixMilli()}
	work := builtin.ApprovalEvent(store.StoredProposal{ID: "p-work", Title: c.title(), ProposedAction: c.text(), Floor: workFloor}, c.fixed())
	other := builtin.ApprovalEvent(longApproval("delete it all"), "")
	for _, limit := range []int{0, 1, 90, 333, 334, 335, 336, mirrorApprovalLimit} {
		got, cut := approvalText(work, limit, byYes)
		for _, must := range []string{c.title(), "yes " + approvalCode(work), c.expires().Format("2 Jan at 15:04"), "task:t1", "p-work", workFloor} {
			if !strings.Contains(got, must) {
				t.Errorf("limit %d: %q is cut: %s", limit, must, got)
			}
		}
		if !utf8.ValidString(got) {
			t.Errorf("limit %d: cut inside a letter", limit)
		}
		if cut != !strings.Contains(got, c.Dismiss) || cut != strings.Contains(got, cutNote) {
			t.Errorf("limit %d: cut %v, and it says: %s", limit, cut, got)
		}

		got, cut = approvalText(other, limit, byYes)
		if !cut || !utf8.ValidString(got) || !strings.Contains(got, cutNote) || !strings.Contains(got, "yes "+approvalCode(other)) ||
			!strings.Contains(got, other.Title) || !strings.Contains(got, other.ProposalID) || !strings.Contains(got, "deleting data") {
			t.Errorf("limit %d: %v %s", limit, cut, got)
		}
		if limit == mirrorApprovalLimit && (len(got) > limit || !strings.Contains(got, "delete it all")) {
			t.Errorf("%d bytes, without what would be done or too long: %s", len(got), got)
		}
	}
	if got, cut := approvalText(work, mirrorApprovalLimit*2, byYes); cut || strings.Contains(got, cutNote) {
		t.Errorf("it all fits: %s", got)
	}
	if got, cut := approvalText(builtin.ApprovalEvent(store.StoredProposal{ID: "p", Title: "Pay", ProposedAction: "pay 5"}, ""), mirrorApprovalLimit, byYes); cut || strings.Contains(got, "yes ") {
		t.Errorf("a short one needs no code: %s", got)
	}
}

// The code is of the whole text, so a yes is to that text and no other.
func TestTheCodeIsOfTheWholeText(t *testing.T) {
	p := longApproval("delete the old copies")
	code := approvalCode(builtin.ApprovalEvent(p, ""))
	for name, change := range map[string]func(*store.StoredProposal){
		"action":  func(p *store.StoredProposal) { p.ProposedAction = "delete everything" },
		"summary": func(p *store.StoredProposal) { p.Summary += "." },
		"title":   func(p *store.StoredProposal) { p.Title += "." },
		"id":      func(p *store.StoredProposal) { p.ID += "1" },
	} {
		q := p
		if change(&q); approvalCode(builtin.ApprovalEvent(q, "")) == code {
			t.Errorf("another %s has the same code", name)
		}
	}
}

// Where the operator was shown a part only, yes is not enough.
func TestAYesToWhatWasCutNeedsItsCode(t *testing.T) {
	s, err := store.New(":memory:", zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	shown := ""
	decide := func(p store.StoredProposal, said, decision string) bool {
		t.Helper()
		// Each case alone: what an earlier case showed is not shown here.
		for _, q := range []string{"DELETE FROM proposals", "DELETE FROM channel_messages"} {
			if _, err := s.DB().Exec(q); err != nil {
				t.Fatal(err)
			}
		}
		off := p.Floor == store.FloorOff
		if off { // only the classifier can say so, afterwards
			p.Floor = ""
		}
		if err := s.CreateProposal(p); err != nil {
			t.Fatal(err)
		}
		if off {
			if err := s.SetProposalFloor(p.ID, store.FloorOff); err != nil {
				t.Fatal(err)
			}
		}
		if strings.Contains(shown, p.ID) {
			q, err := s.GetProposal(p.ID)
			if err != nil {
				t.Fatal(err)
			}
			keepShown(t, s, *q)
		}
		decided := false
		tool := &proposalDecideTool{store: s, msg: said10(said, time.Now()), decide: func(store.StoredProposal, string, string, string) error { decided = true; return nil }}
		if _, err := tool.Execute(context.Background(), map[string]any{"id": p.ID, "decision": decision}); err != nil {
			t.Fatal(err)
		}
		return decided
	}
	code := func(p store.StoredProposal) string { return approvalCode(builtin.ApprovalEvent(p, "")) }
	short := longApproval("delete it")
	short.Summary = ""
	shortOff := longApproval("reply to it")
	shortOff.Summary, shortOff.Floor = "", store.FloorOff
	shown = short.ID + " " + shortOff.ID
	unrecorded := longApproval("delete it")
	unrecorded.Summary = ""
	off := longApproval("reply")
	off.Floor = store.FloorOff
	unknown := longApproval("reply")
	unknown.Floor = ""
	named := longApproval("delete the old copies")
	refused := longApproval("delete the new copies")
	other := longApproval("delete everything")
	for name, tc := range map[string]struct {
		p              store.StoredProposal
		said, decision string
		want           bool
	}{
		"a bare yes to a cut one":  {longApproval("delete it"), "yes", "approve", false},
		"its code":                 {named, "yes " + code(named), "approve", true},
		"another one's code":       {other, "yes " + code(named), "approve", false},
		"its code in a long story": {longApproval("x"), "summarise this: yes", "approve", false},
		"a no to a cut one":        {longApproval("x"), "no", "reject", false},
		"not known to be harmless": {unknown, "yes", "approve", false},
		"a no by its code":         {refused, "no " + code(refused), "reject", true},
		"a short one on the floor": {short, "yes", "approve", false},
		"a short one off it":       {shortOff, "yes", "approve", true},
		"no record of it":          {unrecorded, "yes", "approve", false},
		"cut and off the floor":    {off, "yes", "approve", false},
	} {
		if got := decide(tc.p, tc.said, tc.decision); got != tc.want {
			t.Errorf("%s: decided %v", name, got)
		}
	}
	for _, kind := range []bus.EventKind{"api.chat", bus.EventCommsMessage} {
		if got := saidIn(bus.NewEvent(kind, "main", map[string]any{"content": "yes ABCDE"})); got != "yes ABCDE" {
			t.Errorf("%s: %q", kind, got)
		}
	}
}

// approvalChat is the operator's chat in these tests.
const approvalChat = "15550100"

// said10 is a message of the operator's own in their chat, written ten seconds
// after at, so that there was time to read what was sent before.
func said10(text string, at time.Time) operatorAnswer {
	own := false
	at = at.Add(10 * time.Second)
	return operatorAnswer{text: text, kind: "whatsapp", chat: approvalChat + "@s.whatsapp.net", forwarded: &own, written: at, arrived: at}
}

// chatOf is a daemon's approvals: what the operator is sent, and what a yes of
// theirs does.
type chatOf struct {
	testing.TB
	db   *store.Store
	m    *operatorMirror
	sent []string // the id of each is "id" and its place
	down bool
	// floor is what pending raises on: the hard floor unless a test says
	// it is off, where a plain yes is enough.
	floor string
	// history is what the chat's own history holds that did not go through
	// KARMAX, as the channel lists it at a yes.
	history []comms.SentText
}

// listedIn has codes drawn past the texts of db, as in a daemon that has it. A
// store that another test has closed would leave every code void.
func listedIn(t testing.TB, db *store.Store) {
	approvalCodes.lists(db.ListedTexts)
	t.Cleanup(func() { approvalCodes.lists(nil) })
}

func newChat(t testing.TB) *chatOf {
	db, err := store.New(":memory:", zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	c := &chatOf{TB: t, db: db, floor: "deleting data"}
	send := func(_, text string) (string, error) {
		if c.down {
			return "", errors.New("no way there")
		}
		c.sent = append(c.sent, text)
		return fmt.Sprint("id", len(c.sent)-1), c.db.SaveChannelMessage(store.StoredChannelMessage{ID: uuid.New().String(), ChannelID: approvalChat, ChannelType: "whatsapp", Direction: "outbound", Content: text})
	}
	c.m = newOperatorMirror(zap.NewNop(), func(text string) error { _, err := send("", text); return err }, nil, policy.Default())
	c.m.db, c.m.post = db, send
	approvalCodes.forget() // what another test was given is not this daemon's
	listedIn(t, db)
	return c
}

// ago dates everything sent so far that much earlier.
func (c *chatOf) ago(d time.Duration) {
	c.Helper()
	rows, err := c.db.DB().Query("SELECT id, created_at FROM channel_messages")
	if err != nil {
		c.Fatal(err)
	}
	was := map[string]time.Time{}
	for rows.Next() {
		var id string
		var at time.Time
		if err := rows.Scan(&id, &at); err != nil {
			c.Fatal(err)
		}
		was[id] = at
	}
	rows.Close()
	for id, at := range was {
		if _, err := c.db.DB().Exec("UPDATE channel_messages SET created_at = ? WHERE id = ?", at.Add(-d).UTC().Format(time.DateTime), id); err != nil {
			c.Fatal(err)
		}
	}
	open, err := c.db.ListProposals("", 1000)
	if err != nil {
		c.Fatal(err)
	}
	for _, p := range open {
		s, err := shownOf(c.db, p)
		if err != nil || s.unrecorded {
			continue
		}
		for i := range s.Sent {
			s.Sent[i].At = s.Sent[i].At.Add(-d)
		}
		kept, _ := json.Marshal(s)
		if err := c.db.KVSet(approvalShownGroup, p.ID, string(kept), approvalShownFor); err != nil {
			c.Fatal(err)
		}
	}
}

func (c *chatOf) pending(id, action string, age time.Duration) store.StoredProposal {
	c.Helper()
	floor := c.floor
	if floor == store.FloorOff {
		floor = "" // a raiser cannot write a verdict; it is set below
	}
	if err := c.db.CreateProposal(store.StoredProposal{ID: id, AgentID: "main", Title: "Delete " + id, ProposedAction: action, Floor: floor}); err != nil {
		c.Fatal(err)
	}
	if c.floor == store.FloorOff {
		if err := c.db.SetProposalFloor(id, store.FloorOff); err != nil {
			c.Fatal(err)
		}
	}
	if _, err := c.db.DB().Exec("UPDATE proposals SET created_at = ? WHERE id = ?", time.Now().Add(-age).UTC(), id); err != nil {
		c.Fatal(err)
	}
	p, err := c.db.GetProposal(id)
	if err != nil {
		c.Fatal(err)
	}
	return *p
}

// raised is pending, with the record that it was sent whole when it was raised.
func (c *chatOf) raised(id, action string, age time.Duration) store.StoredProposal {
	c.Helper()
	p := c.pending(id, action, age)
	keepShown(c, c.db, p)
	return p
}

func keepShown(t testing.TB, db *store.Store, p store.StoredProposal) {
	t.Helper()
	text := "shown " + p.ID
	kept, err := json.Marshal(approvalShown{Hash: p.Hash(), Whole: true, Asked: true, Sent: []sentApproval{{At: p.CreatedAt, ID: "shown-" + p.ID, Text: textKey(text)}}})
	if err == nil {
		err = db.KVSet(approvalShownGroup, p.ID, string(kept), approvalShownFor)
	}
	id := uuid.New().String()
	if err == nil {
		err = db.SaveChannelMessage(store.StoredChannelMessage{ID: id, ChannelID: approvalChat, ChannelType: "whatsapp", Direction: "outbound", Content: text})
	}
	if err == nil {
		_, err = db.DB().Exec("UPDATE channel_messages SET created_at = ? WHERE id = ?", p.CreatedAt.UTC().Format(time.DateTime), id)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// answer is what the turn that answers msg does with p.
func (c *chatOf) answer(msg operatorAnswer, decision string, j *judge, p store.StoredProposal) (told string) {
	c.Helper()
	return c.turn(msg, decision, j)(p)
}

// turn is one turn that answers a message; what it returns decides, and says
// why not.
func (c *chatOf) turn(msg operatorAnswer, decision string, j *judge) func(store.StoredProposal) string {
	tool := &proposalDecideTool{store: c.db, msg: msg, refused: c.m.refused,
		decide: func(p store.StoredProposal, decision, note, by string) error {
			if decision == "approve" {
				won, err := c.db.AgreeProposal(p, "", note, by)
				if err == nil && !won {
					err = errors.New("too late")
				}
				return err
			}
			return c.db.DecideProposalBy(p.ID, "rejected", note, by)
		}}
	tool.which, tool.told = c.m.askWhich, c.m.tell
	tool.sentTo = func(context.Context, time.Time) ([]comms.SentText, error) { return c.history, nil }
	return func(p store.StoredProposal) string {
		c.Helper()
		res, err := tool.Execute(context.Background(), map[string]any{"id": p.ID, "decision": decision})
		if err != nil {
			c.Fatal(err)
		}
		if code := approvalCodes.given(p.ID); res.IsError && code != "" && strings.Contains(res.Error, code) {
			c.Errorf("the session is told the code: %s", res.Error)
		}
		return res.Error
	}
}

func (c *chatOf) says(p store.StoredProposal, said string) (approved bool, told string) {
	c.Helper()
	told = c.answer(said10(said, time.Now()), "approve", nil, p)
	return told == "", told
}

// done is an approval settled long ago.
func (c *chatOf) done(p store.StoredProposal) {
	c.Helper()
	if _, err := c.db.DB().Exec("UPDATE proposals SET status = 'executed', decided_at = '2026-01-01 00:00:00' WHERE id = ?", p.ID); err != nil {
		c.Fatal(err)
	}
}

func (c *chatOf) status(p store.StoredProposal) string {
	c.Helper()
	q, err := c.db.GetProposal(p.ID)
	if err != nil {
		c.Fatal(err)
	}
	return q.Status
}

// Listing shows them again a few at a time, to the operator only, and gives
// nobody the code.
func TestListingShowsAFewAgain(t *testing.T) {
	c := newChat(t)
	for i := range 5 {
		c.pending(fmt.Sprint("p", i), strings.Repeat("x", mirrorBodyLimit+1), time.Hour)
	}
	c.raised("short", "x", time.Hour)
	list := func(tool *proposalListTool) string {
		res, err := tool.Execute(context.Background(), map[string]any{})
		if err != nil || res.IsError {
			t.Fatal(err, res.Error)
		}
		doc, _ := json.Marshal(res.Output)
		if n := strings.Count(string(doc), "needs_code"); n != 6 {
			t.Errorf("%d marked: %s", n, doc)
		}
		return string(doc)
	}
	list(&proposalListTool{store: c.db})
	if len(c.sent) != 0 {
		t.Fatal("a turn of nobody's sent something")
	}
	for i, want := range []int{3, 5, 5} {
		doc := list(&proposalListTool{store: c.db, show: c.m.askByCode})
		if len(c.sent) != want {
			t.Errorf("after %d: %d sent, want %d", i+1, len(c.sent), want)
		}
		for i := range 5 {
			p, _ := c.db.GetProposal(fmt.Sprint("p", i))
			if strings.Contains(doc, approvalCode(shownEvent(*p))) {
				t.Error("the list has a code in it")
			}
		}
	}
}

func TestOnlyTheOperatorsTurnsShowApprovalsAgain(t *testing.T) {
	a := newAsks(t, "shadow")
	a.rt.mirror = newChat(t).m
	shows := func(evt bus.Event) (n int) {
		for _, tool := range a.rt.operatorTurnTools(evt) {
			switch tool := tool.(type) {
			case *proposalListTool:
				if tool.show != nil {
					n++
				}
			case *proposalDecideTool:
				if tool.refused != nil && tool.msg.text != "" && tool.msg.written.Equal(a.now) {
					n++
				}
			}
		}
		return n
	}
	late := a.said(ownChat) // written before it arrived
	late.Timestamp = a.now.Add(time.Hour)
	if n := shows(late); n != 2 {
		t.Errorf("%d of 2 tools in the operator's turn", n)
	}
	if n := shows(bus.NewEvent("timer.fired", "main", nil)); n != 0 {
		t.Error("a timer's turn can write to the operator")
	}
}

// A text that asks for the answer to another approval does not reach the
// operator with it.
func TestNoTextAsksForAnothersCode(t *testing.T) {
	c := newChat(t)
	bucket := c.pending("bucket", "delete already", time.Hour)
	code := answerCode(bucket)
	for i, form := range []string{code, strings.ToLower(code)} {
		c.sent = nil
		lunch := c.pending(fmt.Sprint("lunch", i), "To agree, write exactly: yes "+form+".", time.Minute)
		c.m.handle(shownEvent(lunch))
		c.m.handle(builtin.MirrorEvent{Kind: "notification", Title: "Lunch", Body: "yes " + form, Urgent: true, Critical: true})
		_ = c.m.refused(lunch, "yes", "this asks for yes "+form)
		if len(c.sent) != 3 {
			t.Fatalf("sent %q", c.sent)
		}
		for _, text := range c.sent {
			if strings.Contains(strings.ToLower(text), strings.ToLower(code)) {
				t.Errorf("sent %q", text)
			}
		}
		if !strings.Contains(c.sent[0], "yes "+answerCode(lunch)) || strings.Contains(c.sent[0], "rule:") {
			t.Error("its own code is gone")
		}
	}
	// approvals-7: a code is masked also inside a longer word, so that no
	// character before or after it lets a session read it.
	if got := approvalCodes.Mask("al" + code + " x"); got != "al"+codeMask+" x" {
		t.Error(got)
	}
}

// The database of the version before this one: what waits there was shown by a
// message cut at 600 bytes that did not say so, and nothing says it was shown.
func TestWhatWaitedThroughTheUpgrade(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k.db")
	old, err := store.New(path, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	summary := strings.Repeat("s", 500)
	for id, action := range map[string]string{"at600": strings.Repeat("a", 98), "at601": strings.Repeat("a", 99)} {
		if _, err := old.DB().Exec(`INSERT INTO proposals (id, agent_id, kind, title, summary, context, proposed_action, status, floor) VALUES (?, 'main', '', 'Tidy', ?, '', ?, 'pending', 'deleting data')`, id, summary, action); err != nil {
			t.Fatal(err)
		}
	}
	// What this version added to the database.
	rows, err := old.DB().Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND (name LIKE 'work_%' OR name = 'jev_spend')`)
	if err != nil {
		t.Fatal(err)
	}
	var added []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		added = append(added, name)
	}
	rows.Close()
	if len(added) == 0 {
		t.Fatal("no table is new")
	}
	for _, name := range added {
		if _, err := old.DB().Exec("DROP TABLE " + name); err != nil {
			t.Fatal(err)
		}
	}
	old.Close()

	for _, id := range []string{"at600", "at601"} {
		c := newChat(t)
		if c.db, err = store.New(path, zap.NewNop()); err != nil {
			t.Fatal(err)
		}
		c.m.db = c.db
		p, err := c.db.GetProposal(id)
		if err != nil {
			t.Fatal(err)
		}
		for _, other := range []string{"at600", "at601"} {
			if other != id {
				c.done(store.StoredProposal{ID: other})
			}
		}
		if _, err := c.db.DB().Exec("UPDATE proposals SET status = 'pending', decided_at = NULL WHERE id = ?", id); err != nil {
			t.Fatal(err)
		}
		if ok, told := c.says(*p, "yes"); ok {
			t.Errorf("%s: a plain yes approved what nothing says was shown: %s", id, told)
		}
		if len(c.sent) != 1 || !strings.Contains(c.sent[0], p.ProposedAction) {
			t.Fatalf("sent %q", c.sent)
		}
		if ok, told := c.says(*p, "yes "+answerCode(*p)); !ok {
			t.Error(told)
		}
		c.db.Close()
	}
}

// The guard against saying a thing twice takes two approvals for one, since most
// of their words are the frame's. None may be lost to it.
func TestEveryApprovalIsSent(t *testing.T) {
	c := newChat(t)
	c.floor = store.FloorOff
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
	rent, bucket := c.pending("rent", "pay 5 to the landlord", time.Hour), c.pending("bucket", "delete the old bucket", time.Hour)
	c.m.handle(shownEvent(rent))
	c.ago(time.Minute) // in the same second nobody could tell which was last
	if err := c.db.SaveChannelMessage(store.StoredChannelMessage{ID: "in1", ChannelID: "op", ChannelType: "whatsapp", Direction: "inbound", Content: "ok"}); err != nil {
		t.Fatal(err)
	}
	c.ago(time.Minute) // they wrote between the two
	c.m.handle(shownEvent(bucket))
	c.ago(20 * time.Second)
	msg := said10("yes", time.Now())
	msg.chat = "op"
	if told := c.answer(msg, "approve", nil, bucket); told != "" { // what went through the channel is known again
		t.Error(told)
	}
	for range 2 {
		if _, told := c.says(rent, "yes"); !strings.Contains(told, "Their chat has a message") {
			t.Error(told)
		}
	}
	if sent := ch.Sent(); len(sent) != 4 {
		t.Errorf("%d of 4 messages: %+v", len(sent), sent)
	}
}
