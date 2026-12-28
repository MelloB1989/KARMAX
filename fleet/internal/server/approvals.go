package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/identity"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// The approvals as people see and decide them: the operator's side all of the fleet's, a member what its entries name.
// The assistant's own are for the people whose group names that kind and for nobody else, an admin device neither.

// ApprovalOps is fleetd's side of them.
type ApprovalOps interface {
	ApprovalsSince(since time.Time) ([]ledger.Approval, error)
	ApprovalByID(id int64) (ledger.Approval, error)
	ApprovalProject(a ledger.Approval) string
	ApprovalsChanged() <-chan struct{}
	// AssistantUnread is why the assistant's own approvals cannot be read now, "" when they can or are not to be.
	AssistantUnread() string
	// AssistantMore is how many more of the assistant's wait than are on the list.
	AssistantMore() int
	ApprovalView(a ledger.Approval, who daemon.Decider) fleetapi.ApprovalItem
	DecideSeen(ctx context.Context, id int64, who daemon.Decider, in fleetapi.ApprovalDecide, now time.Time) (ledger.Approval, error)
	// AskCode has a code sent and decides nothing.
	AskCode(ctx context.Context, id int64, who daemon.Decider, in fleetapi.ApprovalDecide) (fleetapi.ApprovalCode, error)
}

// anyOfAssistant stands for all of the assistant's: a right to them is by kind alone.
var anyOfAssistant = ledger.Approval{Kind: ledger.ApprovalAssistant}

type approvals struct {
	ops   Ops
	holds held // by login
}

func approvalRoutes(route func(string, func(http.ResponseWriter, *http.Request) (any, error), ...scope), long func(func(http.ResponseWriter, *http.Request) (any, error)) func(http.ResponseWriter, *http.Request) (any, error), ops Ops) {
	a := &approvals{ops: ops}
	all := func(h memberHandler) func(http.ResponseWriter, *http.Request) (any, error) {
		return func(w http.ResponseWriter, r *http.Request) (any, error) { return h(w, r, nil) }
	}
	route("GET "+fleetapi.PathApprovalBoard, long(live(all(a.board))), fullOnly...)
	route("GET "+fleetapi.PathApprovals+"{id}/detail", all(a.detail), fullOnly...)
	route("POST "+fleetapi.PathApprovals+"{id}/decide", all(a.decide), fullOnly...)
}

// approvalSight is one caller's: which approvals they see, and as whom they decide on each. member is nil for the
// operator's side.
type approvalSight struct {
	desk   ApprovalOps
	member *Caller
	// person is whose groups count for the assistant's: the member, or who is at an admin device. host is the operator's
	// token on fleetd's own machine, which needs none. The full token is neither.
	person *Caller
	host   bool
	who    daemon.Decider
}

func (a *approvals) sight(r *http.Request, member *Caller) (approvalSight, error) {
	desk, err := opsAs[ApprovalOps](a.ops)
	if err != nil {
		return approvalSight{}, err
	}
	s := approvalSight{desk: desk, member: member} // with the full token nobody is named: it is the orchestrator's
	if s.who.Operator = member == nil && isOperator(r); s.who.Operator {
		s.who.Login = ledger.Operator
	}
	s.person = cmp.Or(member, callerOf(r))
	s.host = s.who.Operator && s.person == nil
	if c := s.person; c != nil {
		s.who.Login, s.who.Name = c.Login, shownName(c.Person, c.Name)
	}
	return s, nil
}

// sightOf is what a person's device sees of the approvals, asked by nobody's request.
func sightOf(desk ApprovalOps, c *Caller) approvalSight {
	s := approvalSight{desk: desk, member: c, person: c, who: daemon.Decider{Login: c.Login, Name: c.Name}}
	if c.Role == string(fleetapi.RoleAdmin) && !c.Own {
		s.member, s.who.Operator = nil, true
	}
	return s
}

// given says who asks has a right to an approval: by an entry that covers it, or as the operator's side.
func (s approvalSight) given(api string, a ledger.Approval) bool {
	c := s.member
	if a.Kind == ledger.ApprovalAssistant {
		if s.host {
			return true
		}
		c = s.person // nil has no rules
	} else if c == nil {
		return true
	}
	if a.Kind == ledger.ApprovalMemory { // an operator's alone, to see and to decide
		return false
	}
	project := s.desk.ApprovalProject(a)
	return slices.ContainsFunc(c.rules(api), func(r ruled) bool {
		return r.Approval(a.Kind, identity.Base(a.Agent), project)
	})
}

// as is who the caller is to one approval; decide counts with view alone.
func (s approvalSight) as(a ledger.Approval) daemon.Decider {
	who := s.who
	given := s.given(allow.ApprovalsView, a) && s.given(allow.ApprovalsDecide, a)
	who.Vouched, who.Operator = s.member != nil && given, who.Operator && given
	return who
}

func (s approvalSight) item(a ledger.Approval) fleetapi.ApprovalItem {
	who := s.as(a)
	out := s.desk.ApprovalView(a, who)
	if s.person != nil && !who.Vouched && !who.Operator && a.State == ledger.Pending {
		out.MayDecide = false
		out.WhyNot = "no group of yours may decide on this one"
	}
	return out
}

func (s approvalSight) board(now time.Time) (fleetapi.ApprovalBoard, error) {
	out := fleetapi.ApprovalBoard{Open: []fleetapi.ApprovalItem{}, Decided: []fleetapi.ApprovalItem{}, Unread: []fleetapi.UnreadSource{}, More: []fleetapi.MoreOpen{}}
	l, err := s.desk.ApprovalsSince(now.Add(-fleetapi.ApprovalsKept))
	if err != nil {
		return out, err
	}
	for _, a := range l {
		if !s.given(allow.ApprovalsView, a) {
			continue
		}
		if a.State == ledger.Pending {
			out.Open = append(out.Open, s.item(a))
		} else {
			out.Decided = append(out.Decided, s.item(a))
		}
	}
	if why := s.desk.AssistantUnread(); why != "" && s.given(allow.ApprovalsView, anyOfAssistant) {
		out.Unread = append(out.Unread, fleetapi.UnreadSource{Source: fleetapi.SourceAssistant, Why: why})
	}
	if n := s.desk.AssistantMore(); n > 0 && s.given(allow.ApprovalsView, anyOfAssistant) {
		out.More = append(out.More, fleetapi.MoreOpen{Source: fleetapi.SourceAssistant, Open: n})
	}
	slices.SortStableFunc(out.Open, func(a, b fleetapi.ApprovalItem) int { return a.At.Compare(b.At) })
	slices.SortStableFunc(out.Decided, func(a, b fleetapi.ApprovalItem) int { return b.Decided.Compare(a.Decided) })
	return out, nil
}

func (a *approvals) board(w http.ResponseWriter, r *http.Request, member *Caller) (any, error) {
	s, err := a.sight(r, member)
	if err != nil {
		return nil, err
	}
	return heldUntilNew(w, r, &a.holds, s.who.Login, "boards", s.desk.ApprovalsChanged, func() (any, error) {
		s, err := a.sight(r, member) // anew: an admin's groups may have changed while it was held
		if err != nil {
			return nil, err
		}
		return s.board(time.Now())
	})
}

// one is the approval a request names, when its caller sees it: one that is not there is refused the same way.
func (s approvalSight) one(r *http.Request) (ledger.Approval, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return ledger.Approval{}, badRequest{fmt.Errorf("approval %q: want its number", r.PathValue("id"))}
	}
	if ledger.OfAssistant(id) && !s.given(allow.ApprovalsView, anyOfAssistant) {
		return ledger.Approval{}, notYours("approval", r.PathValue("id"))
	}
	a, err := s.desk.ApprovalByID(id)
	if errors.Is(err, daemon.ErrAssistantAway) {
		return a, told{err}
	}
	if s.member == nil {
		return a, err
	}
	if err != nil {
		return a, hidden(err, "approval", r.PathValue("id"))
	}
	if !s.given(allow.ApprovalsView, a) {
		return a, notYours("approval", r.PathValue("id"))
	}
	return a, nil
}

func (a *approvals) detail(_ http.ResponseWriter, r *http.Request, member *Caller) (any, error) {
	s, err := a.sight(r, member)
	if err != nil {
		return nil, err
	}
	one, err := s.one(r)
	if err != nil {
		return nil, err
	}
	return s.item(one), nil
}

func (a *approvals) decide(_ http.ResponseWriter, r *http.Request, member *Caller) (any, error) {
	var in fleetapi.ApprovalDecide
	if err := body(r, &in); err != nil {
		return nil, err
	}
	s, err := a.sight(r, member)
	if err != nil {
		return nil, err
	}
	one, err := s.one(r)
	if err != nil {
		return nil, err
	}
	who := s.as(one)
	if s.person != nil && !who.Vouched && !who.Operator {
		return nil, s.person.refuses(allow.ApprovalsDecide, "no entry of theirs covers this approval")
	}
	var now ledger.Approval
	var code fleetapi.ApprovalCode
	if in.CodeOnly {
		code, err = s.desk.AskCode(r.Context(), one.ID, who, in)
	} else {
		now, err = s.desk.DecideSeen(r.Context(), one.ID, who, in, time.Now())
	}
	if errors.Is(err, daemon.ErrBadInput) || errors.Is(err, daemon.ErrRefused) || errors.Is(err, daemon.ErrConflict) || errors.Is(err, daemon.ErrAssistantAway) {
		err = told{err} // these say why in words for whoever decides
	}
	switch {
	case err != nil:
		return nil, err
	case in.CodeOnly:
		return code, nil
	}
	return s.item(now), nil
}
