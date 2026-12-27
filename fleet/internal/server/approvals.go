package server

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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

// The approvals as people see and decide them: the operator's side all of them, a member what its entries name.

// ApprovalOps is fleetd's side of them.
type ApprovalOps interface {
	ApprovalsSince(since time.Time) ([]ledger.Approval, error)
	ApprovalByID(id int64) (ledger.Approval, error)
	ApprovalProject(a ledger.Approval) string
	ApprovalsChanged() <-chan struct{}
	ApprovalView(a ledger.Approval, who daemon.Decider) fleetapi.ApprovalItem
	DecideSeen(ctx context.Context, id int64, who daemon.Decider, in fleetapi.ApprovalDecide, now time.Time) (ledger.Approval, error)
}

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
	who    daemon.Decider
}

func (a *approvals) sight(r *http.Request, member *Caller) (approvalSight, error) {
	desk, err := opsAs[ApprovalOps](a.ops)
	if err != nil {
		return approvalSight{}, err
	}
	s := approvalSight{desk: desk, member: member, who: daemon.Decider{Login: ledger.Operator}}
	if c := cmp.Or(member, callerOf(r)); c != nil {
		s.who.Login, s.who.Name = c.Login, c.Name
	}
	s.who.Operator = member == nil && isOperator(r)
	return s, nil
}

// given says an entry of the member's covers an approval.
func (s approvalSight) given(api string, a ledger.Approval) bool {
	if s.member == nil {
		return true
	}
	project := s.desk.ApprovalProject(a)
	return slices.ContainsFunc(s.member.rules(api), func(r ruled) bool {
		return r.Approval(a.Kind, identity.Base(a.Agent), project)
	})
}

// as is who the caller is to one approval; decide counts with view alone.
func (s approvalSight) as(a ledger.Approval) daemon.Decider {
	who := s.who
	who.Vouched = s.member != nil && s.given(allow.ApprovalsView, a) && s.given(allow.ApprovalsDecide, a)
	return who
}

func (s approvalSight) item(a ledger.Approval) fleetapi.ApprovalItem {
	who := s.as(a)
	out := s.desk.ApprovalView(a, who)
	if s.member != nil && !who.Vouched && a.State == ledger.Pending {
		out.MayDecide = false
		out.WhyNot = "no group of yours may decide on this one"
	}
	return out
}

func (s approvalSight) board(now time.Time) (fleetapi.ApprovalBoard, error) {
	out := fleetapi.ApprovalBoard{Open: []fleetapi.ApprovalItem{}, Decided: []fleetapi.ApprovalItem{}}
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
	slices.SortStableFunc(out.Decided, func(a, b fleetapi.ApprovalItem) int { return b.Decided.Compare(a.Decided) })
	return out, nil
}

// approvalsLook is how often a held board looks by itself: for one whose time is up, and for rights that changed.
const approvalsLook = 10 * time.Second

func (a *approvals) board(w http.ResponseWriter, r *http.Request, member *Caller) (any, error) {
	s, err := a.sight(r, member)
	if err != nil {
		return nil, err
	}
	var wait time.Duration
	if q := r.URL.Query().Get("wait"); q != "" {
		if wait, err = time.ParseDuration(q); err != nil || wait < 0 {
			return nil, badRequest{fmt.Errorf("wait %q: want e.g. 50s", q)}
		}
	}
	has := r.Header.Get("If-None-Match")
	if wait > 0 && has != "" {
		leave, err := a.holds.enter(s.who.Login, "boards")
		if err != nil {
			return nil, err
		}
		defer leave()
	}
	until := time.NewTimer(min(wait, fleetapi.ApprovalsMaxWait))
	defer until.Stop()
	look := time.NewTicker(approvalsLook)
	defer look.Stop()
	for {
		changed := s.desk.ApprovalsChanged() // before the look, so that nothing falls between the two
		out, err := s.board(time.Now())
		if err != nil {
			return nil, err
		}
		b, err := json.Marshal(out)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(b)
		tag := `"` + hex.EncodeToString(sum[:12]) + `"`
		if tag != has {
			w.Header().Set("ETag", tag)
			return out, nil
		}
		select {
		case <-changed:
		case <-look.C:
		case <-until.C:
			w.Header().Set("ETag", tag)
			w.WriteHeader(http.StatusNotModified)
			return streamed{}, nil
		case <-r.Context().Done():
			return nil, context.Cause(r.Context())
		}
	}
}

// one is the approval a request names, when its caller sees it: one that is not there is refused the same way.
func (s approvalSight) one(r *http.Request) (ledger.Approval, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return ledger.Approval{}, badRequest{fmt.Errorf("approval %q: want its number", r.PathValue("id"))}
	}
	a, err := s.desk.ApprovalByID(id)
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
	if member != nil && !who.Vouched {
		return nil, member.refuses(allow.ApprovalsDecide, "no entry of theirs covers this approval")
	}
	now, err := s.desk.DecideSeen(r.Context(), one.ID, who, in, time.Now())
	if errors.Is(err, daemon.ErrBadInput) || errors.Is(err, daemon.ErrRefused) || errors.Is(err, daemon.ErrConflict) {
		err = told{err} // these say why in words for whoever decides
	}
	if err != nil {
		return nil, err
	}
	return s.item(now), nil
}
