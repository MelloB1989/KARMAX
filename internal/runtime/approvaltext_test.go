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
	c.Code = c.code()
	work := builtin.ApprovalEvent(store.StoredProposal{ID: "p-work", Title: c.title(), ProposedAction: c.text(), Floor: workFloor}, c.fixed())
	other := builtin.ApprovalEvent(longApproval("delete it all"), "")
	for _, limit := range []int{0, 1, 90, 333, 334, 335, 336, mirrorApprovalLimit} {
		got, cut := approvalText(work, limit, byYes)
		for _, must := range []string{c.title(), "yes " + c.Code, c.expires().Format("2 Jan at 15:04"), "task:t1", "p-work", workFloor} {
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
	c := workChange{Ref: "dir:/srv", To: "alpha", Caller: "nothing", Asked: 1}
	d := c
	d.To = "beta"
	if c.code() == d.code() {
		t.Error("another change has the same code")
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
		if _, err := s.DB().Exec("DELETE FROM proposals"); err != nil {
			t.Fatal(err)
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
		if p.ID == shown {
			q, err := s.GetProposal(p.ID)
			if err != nil {
				t.Fatal(err)
			}
			keepShown(t, s, *q)
		}
		decided := false
		tool := &proposalDecideTool{store: s, said: said, at: time.Now(), decide: func(string, string, string, string) error { decided = true; return nil }}
		if _, err := tool.Execute(context.Background(), map[string]any{"id": p.ID, "decision": decision}); err != nil {
			t.Fatal(err)
		}
		return decided
	}
	code := func(p store.StoredProposal) string { return approvalCode(builtin.ApprovalEvent(p, "")) }
	short := longApproval("delete it")
	short.Summary = ""
	shown = short.ID
	unrecorded := longApproval("delete it")
	unrecorded.Summary = ""
	off := longApproval("reply")
	off.Floor = store.FloorOff
	unknown := longApproval("reply")
	unknown.Floor = ""
	named := longApproval("delete the old copies")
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
		"not known to be harmless": {unknown, "yes", "approve", false},
		"a no needs none":          {longApproval("delete it"), "no", "reject", true},
		"a short one":              {short, "yes", "approve", true},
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

// chatOf is a daemon's approvals: what the operator is sent, and what a yes of
// theirs does.
type chatOf struct {
	*testing.T
	db   *store.Store
	m    *operatorMirror
	sent []string
	down bool
}

func newChat(t *testing.T) *chatOf {
	db, err := store.New(":memory:", zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	c := &chatOf{T: t, db: db}
	c.m = newOperatorMirror(zap.NewNop(), func(text string) error {
		if c.down {
			return errors.New("no way there")
		}
		c.sent = append(c.sent, text)
		return nil
	}, nil, policy.Default())
	c.m.db = db
	return c
}

func (c *chatOf) pending(id, action string, age time.Duration) store.StoredProposal {
	c.Helper()
	if err := c.db.CreateProposal(store.StoredProposal{ID: id, AgentID: "main", Title: "Delete " + id, ProposedAction: action, Floor: "deleting data"}); err != nil {
		c.Fatal(err)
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
	kept, err := json.Marshal(approvalShown{Code: approvalCode(shownEvent(p)), Whole: true, At: []time.Time{p.CreatedAt}})
	if err == nil {
		err = db.KVSet(approvalShownGroup, p.ID, string(kept), approvalShownFor)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func (c *chatOf) says(p store.StoredProposal, said string) (approved bool, told string) {
	c.Helper()
	approve := c.turn(said, time.Now())
	told = approve(p)
	return told == "", told
}

// turn is one turn that answers a message; what it returns approves, and says
// why not.
func (c *chatOf) turn(said string, at time.Time) func(store.StoredProposal) string {
	tool := &proposalDecideTool{store: c.db, said: said, at: at, show: c.m.askByCode, which: c.m.askWhich,
		decide: func(id, _, _, by string) error { return c.db.DecideProposalBy(id, "approved", "", by) }}
	return func(p store.StoredProposal) string {
		c.Helper()
		res, err := tool.Execute(context.Background(), map[string]any{"id": p.ID, "decision": "approve"})
		if err != nil {
			c.Fatal(err)
		}
		return res.Error
	}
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

// An approval that waited through the upgrade was cut at 600 bytes, though all
// of it would fit now.
func TestAnOldCutMessageIsShownAgainOnce(t *testing.T) {
	c := newChat(t)
	p := c.pending("p1", strings.Repeat("x", mirrorBodyLimit)+" and the backups", time.Hour)
	code := approvalCode(shownEvent(p))

	c.down = true
	if ok, told := c.says(p, "yes"); ok || strings.Contains(told, code) {
		t.Errorf("approved %v, told %q", ok, told)
	}
	c.down = false
	for range 3 {
		if ok, told := c.says(p, "yes"); ok || strings.Contains(told, code) {
			t.Errorf("approved %v, told %q", ok, told)
		}
	}
	if len(c.sent) != 1 || !strings.Contains(c.sent[0], "yes "+code) || !strings.Contains(c.sent[0], "and the backups") {
		t.Fatalf("sent %q", c.sent)
	}
	if ok, told := c.says(p, "yes "+code); !ok {
		t.Error(told)
	}
}

func TestWhatWasShownWholeNeedsNoCode(t *testing.T) {
	c := newChat(t)
	fits := c.pending("p1", strings.Repeat("x", mirrorBodyLimit+100), time.Hour)
	c.m.handle(builtin.ApprovalEvent(fits, ""))
	if ok, told := c.says(fits, "yes"); !ok || len(c.sent) != 1 {
		t.Errorf("%s, sent %d", told, len(c.sent))
	}
	c.done(fits)
	cut := c.pending("p2", strings.Repeat("x", 2*mirrorApprovalLimit), time.Hour)
	c.m.handle(builtin.ApprovalEvent(cut, ""))
	if ok, _ := c.says(cut, "yes"); ok || len(c.sent) != 2 {
		t.Errorf("a cut one: %v, sent %d: its message has the code already", ok, len(c.sent))
	}
}

// A plain yes is to what the operator was shown within the last day. What waits
// from before that neither takes it nor stands in its way.
func TestAYesIsToWhatWasShownLately(t *testing.T) {
	c := newChat(t)
	for i := range 20 {
		c.raised(fmt.Sprint("old", i), "tidy", 40*24*time.Hour)
	}
	rent := c.pending("rent", "pay 5", time.Hour)
	c.m.handle(shownEvent(rent))
	if strings.Contains(c.sent[0], "yes ") {
		t.Errorf("nothing else was shown lately: %s", c.sent[0])
	}
	if ok, told := c.says(rent, "yes"); !ok {
		t.Fatal(told)
	}

	old, _ := c.db.GetProposal("old3")
	at := time.Now()
	for range 2 { // the message that is no answer stays none once it was asked about
		if told := c.turn("yes", at)(*old); told == "" || strings.Contains(told, answerCode(*old)) {
			t.Errorf("a plain yes to an old one: %q", told)
		}
	}
	if len(c.sent) != 2 || !strings.Contains(c.sent[1], "yes "+answerCode(*old)) {
		t.Fatalf("sent %q", c.sent)
	}
	if told := c.turn("yes", at.Add(time.Minute))(*old); told != "" { // now it was shown today, and nothing else was
		t.Error(told)
	}
	old, _ = c.db.GetProposal("old4")
	if ok, told := c.says(*old, "yes "+answerCode(*old)); !ok {
		t.Error(told)
	}
}

// A reply to its message approves one however old, also after it was asked
// about again.
func TestAnOldOneIsApprovedByAReply(t *testing.T) {
	c := newChat(t)
	p := c.pending("rent", "pay 5", time.Hour)
	c.m.handle(shownEvent(p))
	for days, tc := range map[time.Duration]struct {
		said string
		ok   bool
	}{0: {"yes", true}, 2: {"yes", false}, 40: {"[replying to: " + c.sent[0] + "] yes", true}} {
		if _, err := c.db.DB().Exec("UPDATE proposals SET status = 'pending', decided_at = NULL, decided_by = '' WHERE id = 'rent'"); err != nil {
			t.Fatal(err)
		}
		if told := c.turn(tc.said, time.Now().Add(days*24*time.Hour))(p); (told == "") != tc.ok {
			t.Errorf("after %d days: %q", days, told)
		}
	}
}

// What a message was sent for after the operator wrote is still what they could
// have meant, if it was shown before too.
func TestShowingOneAgainDoesNotTakeItOutOfTheChoice(t *testing.T) {
	c := newChat(t)
	rent := c.pending("rent", "pay 5", time.Hour)
	cut := c.pending("cut", strings.Repeat("x", mirrorBodyLimit+1), 2*time.Hour)
	approve := c.turn("yes", time.Now())
	if told := approve(cut); told == "" || len(c.sent) != 1 {
		t.Errorf("%q, sent %d", told, len(c.sent))
	}
	if told := approve(rent); told == "" {
		t.Error("the yes could have been to the other one")
	}
}

// What never reached the chat cannot be what a yes there means.
func TestAYesIsNotToWhatWasNeverShown(t *testing.T) {
	c := newChat(t)
	c.down = true
	lost := c.pending("lost", "pay 5", time.Minute)
	c.m.handle(shownEvent(lost))
	c.down = false
	off := c.pending("off", "reply to Asha", time.Minute)
	if err := c.db.SetProposalFloor(off.ID, store.FloorOff); err != nil {
		t.Fatal(err)
	}
	if _, err := c.db.DB().Exec("UPDATE proposals SET floor = ? WHERE id = 'off'", store.FloorOff); err != nil {
		t.Fatal(err)
	}
	seen := c.pending("seen", "pay 6", time.Minute)
	c.m.handle(shownEvent(seen))
	if ok, told := c.says(seen, "yes"); !ok {
		t.Error(told)
	}
	res, err := (&proposalListTool{store: c.db, show: c.m.askByCode}).Execute(context.Background(), map[string]any{})
	if err != nil || res.IsError || len(c.sent) != 1 {
		t.Errorf("%v %s: listing sent the operator %d they were never sent", err, res.Error, len(c.sent)-1)
	}
	for i, id := range []string{"lost", "off"} {
		p, _ := c.db.GetProposal(id)
		if ok, _ := c.says(*p, "yes"); ok || len(c.sent) != 2+i || !strings.Contains(c.sent[1+i], "yes "+answerCode(*p)) {
			t.Errorf("%s: approved %v, sent %q", id, ok, c.sent)
		}
	}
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
		if n := strings.Count(string(doc), "needs_code"); n != 5 {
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
				if tool.show != nil && tool.which != nil && tool.said != "" && tool.at.Equal(a.now) {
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

// What the operator quotes is not what they say: not an answer and not a code.
// But a reply to an approval's own message is about that one.
func TestAReplyIsReadApartFromWhatItQuotes(t *testing.T) {
	const quote = "[replying to: "
	for name, tc := range map[string]struct {
		said func(shown, code string) string
		ok   bool
	}{
		"the code in a reply": {func(shown, code string) string { return quote + shown + "] yes " + code }, true},
		"as the chat marks it up": {func(shown, code string) string {
			return quote + strings.ReplaceAll(shown, "\n\n", "\n") + " ] yes " + code
		}, true},
		"the code in the quote only":   {func(shown, code string) string { return quote + shown + "] yes" }, false},
		"the answer in the quote":      {func(_, code string) string { return quote + "yes " + code + "] who asked this?" }, false},
		"an answer past a bracket":     {func(_, code string) string { return quote + "x] yes " + code + "] ok" }, false},
		"a quote that never ends":      {func(_, code string) string { return quote + "yes " + code }, false},
		"no telling where it ends":     {func(_, code string) string { return quote + "a [b] c] yes " + code }, false},
		"behind a quote mark":          {func(_, code string) string { return "> yes " + code }, false},
		"behind an escaped one":        {func(_, code string) string { return "&gt; yes " + code + "\nwho wrote this?" }, false},
		"in quotation marks":           {func(_, code string) string { return "\"yes " + code + "\"" }, false},
		"a question":                   {func(_, code string) string { return "yes " + code + "?" }, false},
		"under the quote of something": {func(_, code string) string { return "> pay the rent\nyes " + code }, true},
	} {
		c := newChat(t)
		p := c.pending("p1", "delete [all] of it "+strings.Repeat("x", 2*mirrorApprovalLimit), time.Hour)
		c.m.handle(builtin.ApprovalEvent(p, ""))
		if ok, told := c.says(p, tc.said(c.sent[0], approvalCode(shownEvent(p)))); ok != tc.ok {
			t.Errorf("%s: approved %v, told %q", name, ok, told)
		}
	}
}

func TestAWorkChangeIsApprovedByAReplyToItsMessage(t *testing.T) {
	a := newAsks(t, "shadow")
	c := newChat(t)
	c.m.db, c.db = a.rt.store, a.rt.store
	id := a.askMap()
	c.m.handle(a.shown[0])
	other := c.pending("rent", "pay 5", time.Hour)
	c.m.handle(builtin.ApprovalEvent(other, ""))
	say := func(quoted string) bus.Event {
		e := a.said(ownChat, id)
		e.Payload["content"] = "[replying to: " + quoted + "] " + e.Payload["content"].(string)
		return e
	}
	if got := a.approve(say(c.sent[1]), id); got == "done" {
		t.Error("a reply to another approval approved it")
	}
	if got := a.approve(say(c.sent[0]), id); got != "done" || a.boundary() != "alpha" {
		t.Error(got)
	}
}

// One yes approves one thing.
func TestAYesThatCouldBeToSeveralApprovesNone(t *testing.T) {
	c := newChat(t)
	rent, bucket := c.raised("rent", "pay 5", 2*time.Hour), c.raised("bucket", "delete it", time.Hour)
	approve := c.turn("yes", time.Now())
	for _, p := range []store.StoredProposal{rent, bucket, rent} {
		if told := approve(p); told == "" || strings.Contains(told, answerCode(p)) {
			t.Errorf("%s: %q", p.ID, told)
		}
	}
	if len(c.sent) != 1 || !strings.Contains(c.sent[0], "pay 5") || !strings.Contains(c.sent[0], "yes "+answerCode(rent)) || !strings.Contains(c.sent[0], "yes "+answerCode(bucket)) {
		t.Fatalf("sent %q", c.sent)
	}
	// By its code, and the same message is no answer to the one that is left.
	at := time.Now()
	if told := c.turn("yes "+answerCode(rent), at)(rent); told != "" {
		t.Error(told)
	}
	for _, said := range []string{"yes " + answerCode(rent), "yes"} { // also when its turn runs again
		if told := c.turn(said, at)(bucket); told == "" {
			t.Errorf("%q approved a second one", said)
		}
	}
	if c.status(rent) != "approved" || c.status(bucket) != "pending" {
		t.Error(c.status(rent), c.status(bucket))
	}
	// Later it is the only one.
	if told := c.turn("yes", at.Add(time.Minute))(bucket); told != "" {
		t.Error(told)
	}
}

func TestAReplyMeansTheApprovalItQuotes(t *testing.T) {
	c := newChat(t)
	rent := c.pending("rent", "pay 5", 2*time.Hour)
	c.m.handle(builtin.ApprovalEvent(rent, ""))
	bucket := c.pending("bucket", "delete it", time.Hour)
	c.m.handle(builtin.ApprovalEvent(bucket, ""))
	if strings.Contains(c.sent[0], "yes ") || !strings.Contains(c.sent[1], "reply to this message with yes") {
		t.Errorf("sent %q", c.sent)
	}
	approve := c.turn("[replying to: "+c.sent[1]+"] yes", time.Now())
	if told := approve(rent); told == "" {
		t.Error("the other one was approved")
	}
	if told := approve(bucket); told != "" {
		t.Error(told)
	}
	if told := approve(rent); told == "" || len(c.sent) != 2 {
		t.Error("the other one was approved after it")
	}
}

func TestAYesIsNotToWhatWasRaisedAfterIt(t *testing.T) {
	c := newChat(t)
	at := time.Now().Add(-time.Hour)
	if told := c.turn("yes, delete it", at)(c.pending("p1", "delete it", time.Minute)); !strings.Contains(told, "raised after") || len(c.sent) != 0 {
		t.Errorf("the turn approved what it raised itself, or had the operator asked again: %q, sent %d", told, len(c.sent))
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
		_ = c.m.askWhich(lunch, []store.StoredProposal{lunch})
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
	if got := c.m.withoutCodes("al"+code+" x", ""); got != "al"+code+" x" {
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

func TestAQuotedYesIsNoYes(t *testing.T) {
	c := newChat(t)
	p := c.raised("p1", "short", time.Hour)
	for _, said := range []string{"> yes", "[replying to: yes, do it]", "[replying to: shall I?"} {
		if ok, _ := c.says(p, said); ok {
			t.Errorf("%q approved it", said)
		}
	}
	if ok, told := c.says(p, "[replying to: shall I?] yes"); !ok {
		t.Error(told)
	}
}

// The guard against saying a thing twice takes two approvals for one, since most
// of their words are the frame's. None may be lost to it.
func TestEveryApprovalIsSent(t *testing.T) {
	c := newChat(t)
	ch := commstest.New("wa", "whatsapp")
	m := comms.NewManager(bus.NewLog(c.db, store.DefaultWorkspace, zap.NewNop()), c.db, zap.NewNop())
	if err := m.Register(ch, "main"); err != nil {
		t.Fatal(err)
	}
	rt := &KarmaxRuntime{store: c.db, comms: m, log: zap.NewNop(), policy: policy.Default(),
		messageOperator: func(text string) error { return m.SendFrom(comms.ProducerLoop, "wa", "op", text) },
		reportOperator:  func(text string) error { return m.SendFrom(comms.ProducerNotice, "wa", "op", text) }}
	rt.installOperatorMirror(c.db, "main", rt.messageOperator)
	t.Cleanup(func() { builtin.SetMirrorHook(nil) })
	c.m = rt.mirror
	rent, bucket := c.pending("rent", "pay 5 to the landlord", time.Hour), c.pending("bucket", "delete the old bucket", time.Hour)
	c.m.handle(shownEvent(rent))
	c.m.handle(shownEvent(bucket))
	for range 2 { // the second time the list is there already
		if _, told := c.says(rent, "yes"); !strings.Contains(told, "Their chat has a message") {
			t.Error(told)
		}
	}
	if sent := ch.Sent(); len(sent) != 3 {
		t.Errorf("%d of 3 messages: %+v", len(sent), sent)
	}
}
