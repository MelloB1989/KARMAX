package runtime

import (
	"context"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/MelloB1989/karmax/internal/bus"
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
		got, cut := approvalText(work, limit)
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

		got, cut = approvalText(other, limit)
		if !cut || !utf8.ValidString(got) || !strings.Contains(got, cutNote) || !strings.Contains(got, "yes "+approvalCode(other)) ||
			!strings.Contains(got, other.Title) || !strings.Contains(got, other.ProposalID) || !strings.Contains(got, "deleting data") {
			t.Errorf("limit %d: %v %s", limit, cut, got)
		}
		if limit == mirrorApprovalLimit && (len(got) > limit || !strings.Contains(got, "delete it all")) {
			t.Errorf("%d bytes, without what would be done or too long: %s", len(got), got)
		}
	}
	if got, cut := approvalText(work, mirrorApprovalLimit*2); cut || strings.Contains(got, cutNote) {
		t.Errorf("it all fits: %s", got)
	}
	if got, cut := approvalText(builtin.ApprovalEvent(store.StoredProposal{ID: "p", Title: "Pay", ProposedAction: "pay 5"}, ""), mirrorApprovalLimit); cut || strings.Contains(got, "yes ") {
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
