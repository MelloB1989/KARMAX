package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/MelloB1989/karmax/internal/bus"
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
		got, cut := approvalText(work, limit, false)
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

		got, cut = approvalText(other, limit, false)
		if !cut || !utf8.ValidString(got) || !strings.Contains(got, cutNote) || !strings.Contains(got, "yes "+approvalCode(other)) ||
			!strings.Contains(got, other.Title) || !strings.Contains(got, other.ProposalID) || !strings.Contains(got, "deleting data") {
			t.Errorf("limit %d: %v %s", limit, cut, got)
		}
		if limit == mirrorApprovalLimit && (len(got) > limit || !strings.Contains(got, "delete it all")) {
			t.Errorf("%d bytes, without what would be done or too long: %s", len(got), got)
		}
	}
	if got, cut := approvalText(work, mirrorApprovalLimit*2, false); cut || strings.Contains(got, cutNote) {
		t.Errorf("it all fits: %s", got)
	}
	if got, cut := approvalText(builtin.ApprovalEvent(store.StoredProposal{ID: "p", Title: "Pay", ProposedAction: "pay 5"}, ""), mirrorApprovalLimit, false); cut || strings.Contains(got, "yes ") {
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
	decide := func(p store.StoredProposal, said, decision string) bool {
		t.Helper()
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
		decided := false
		tool := &proposalDecideTool{store: s, said: said, decide: func(string, string, string, string) error { decided = true; return nil }}
		if _, err := tool.Execute(context.Background(), map[string]any{"id": p.ID, "decision": decision}); err != nil {
			t.Fatal(err)
		}
		return decided
	}
	code := func(p store.StoredProposal) string { return approvalCode(builtin.ApprovalEvent(p, "")) }
	short := longApproval("delete it")
	short.Summary = ""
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
		"off the floor":            {off, "yes", "approve", true},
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

func (c *chatOf) says(p store.StoredProposal, said string) (approved bool, told string) {
	c.Helper()
	tool := &proposalDecideTool{store: c.db, said: said, show: c.m.askByCode, decide: func(string, string, string, string) error { approved = true; return nil }}
	res, err := tool.Execute(context.Background(), map[string]any{"id": p.ID, "decision": "approve"})
	if err != nil {
		c.Fatal(err)
	}
	return approved, res.Error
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

func TestWhatWasShownWholeNeedsNoCodeForAMonth(t *testing.T) {
	c := newChat(t)
	fits := c.pending("p1", strings.Repeat("x", mirrorBodyLimit+100), time.Hour)
	c.m.handle(builtin.ApprovalEvent(fits, ""))
	if ok, told := c.says(fits, "yes"); !ok || len(c.sent) != 1 {
		t.Errorf("%s, sent %d", told, len(c.sent))
	}
	cut := c.pending("p2", strings.Repeat("x", 2*mirrorApprovalLimit), time.Hour)
	c.m.handle(builtin.ApprovalEvent(cut, ""))
	if ok, _ := c.says(cut, "yes"); ok || len(c.sent) != 2 {
		t.Errorf("a cut one: %v, sent %d: its message has the code already", ok, len(c.sent))
	}
	for id, tc := range map[string]struct {
		age time.Duration
		ok  bool
	}{"young": {29 * 24 * time.Hour, true}, "old": {31 * 24 * time.Hour, false}} {
		p := c.pending(id, "short", tc.age)
		before := len(c.sent)
		if ok, told := c.says(p, "yes"); ok != tc.ok || (len(c.sent) > before) == tc.ok {
			t.Errorf("%s: %v %s, sent %d", id, ok, told, len(c.sent)-before)
		}
		if ok, told := c.says(p, "yes "+approvalCode(shownEvent(p))); !ok {
			t.Errorf("%s by its code: %s", id, told)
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
	c.pending("short", "x", time.Hour)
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
				if tool.show != nil && tool.said != "" {
					n++
				}
			}
		}
		return n
	}
	if n := shows(a.said(ownChat)); n != 2 {
		t.Errorf("%d of 2 tools in the operator's turn", n)
	}
	if n := shows(bus.NewEvent("timer.fired", "main", nil)); n != 0 {
		t.Error("a timer's turn can write to the operator")
	}
}
