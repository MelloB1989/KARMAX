package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/workroute"
)

// Work items (internal/work):
//
//	GET  /api/work/status
//	GET  /api/work/items            ?boundary= &state=open,done|all &kind= &owner= &session= &limit= &audience=
//	GET  /api/work/items/{id}       ?audience=   the item, its events and notes, as that chat may see them
//	POST /api/work/items/{id}       {"by","status","waiting_for","next_step","summary","severity","watch","help"}
//	POST /api/work/claim            {"item","by","taken","lease_seconds"}; losing is 200 with "won": false.
//	                                By the operator, it asks the operator
//	POST /api/work/release          {"item","by","to"}; without "to", to nobody
//	POST /api/work/done             {"item","by","outcome","drop","check_passed","successes"}
//	POST /api/work/note             {"item"|"boundary","text","ttl_seconds","audience","event","by"}
//	POST /api/work/join             {"from","into","by"}
//	POST /api/work/split            {"item","event","by"}
//	POST /api/work/settle           {"item","event","into","by"}; an unsure event: into an item, or "" for a new one
//	POST /api/work/heartbeat        {"session","kind","directory","remote","branch","head","ended"}
//	GET  /api/work/map              what is mapped, and what is waiting to be
//	POST /api/work/map              {"ref","boundary","by"}; asks the operator
//	POST /api/work/dismiss          {"item","reason","by"}; asks the operator. Drops a fault only its check could close
//	POST /api/work/install/take     {"by"}; asks the operator. Moves the record to this machine
//	POST /api/work/pack, /recall    served by whoever SetWorkPack and SetWorkRecall name
//
// "by" is {"kind","session","epoch","reason"}, and what it says is not proof.
// Asking the operator answers 202 {"asked":{"proposal","change","expires"}},
// and nothing has changed yet (WorkProposal). Until KARMAX_WORK is set every
// route answers 200 {"mode":"off"}: "KARMAX says it is off", which a caller
// must be able to tell from an error. Only the operator's full token is let
// in, because items hold every company's work.

// SetWork wires the record of live work; without it the routes answer off.
func (s *Server) SetWork(svc work.Service) { s.work.svc = svc }

// SetWorkPack and SetWorkRecall wire the two routes other packages answer.
func (s *Server) SetWorkPack(h http.HandlerFunc)   { s.work.pack = h }
func (s *Server) SetWorkRecall(h http.HandlerFunc) { s.work.recall = h }

// SetWorkWords lets a review show what was said: words reads an event back from
// the log, filter masks the secrets in it.
func (s *Server) SetWorkWords(words func(ctx context.Context, busID string) (workroute.Event, bool), filter func(string) string) {
	s.work.words, s.work.filter = words, filter
}

// WorkProposal is the kind of a proposal for a change to the record of work
// that is the operator's alone. It is answered in their own chat and nowhere
// else: every session and script on the host holds the same full token, so a
// request proves nothing about who sent it.
const WorkProposal = "work.change"

// HowtoProposal is the kind of a proposal for a how-to that waits. The runtime
// files it once it is approved, so no turn of an agent carries it out.
const HowtoProposal = "howto.keep"

// ErrProvenOnly refuses to approve a HowtoProposal with a token, which every
// session on the host may hold.
var ErrProvenOnly = errors.New("only the operator approves a how-to: in their own chat, or on a paired phone")

// ErrOwnChatOnly refuses to approve a WorkProposal anywhere else.
var ErrOwnChatOnly = errors.New("this changes who work belongs to: only the operator approves it, by answering in their own chat")

// WorkDismissal asks that one of KARMAX's own faults may be left. Show the
// operator the reason and the severity it has, and pass that severity to
// work.Service.Dismiss. It is apart from Item, which means a takeover.
type WorkDismissal struct{ Item, Reason string }

// WorkAsk is such a change: Ref to Boundary, taking Item over, Dismiss, or
// Install.
type WorkAsk struct {
	Ref, Boundary string
	Item          string
	Dismiss       *WorkDismissal
	// Install: this machine keeps the record from now on (work.TakeInstall).
	Install bool
	By      work.Actor // what the caller calls itself, which proves nothing
}

// WorkAsked is the proposal that was made of it, or that was waiting already.
type WorkAsked struct {
	Proposal string `json:"proposal"`
	Change   string `json:"change"` // what would happen; how to agree is told to the operator only
	Expires  int64  `json:"expires"`
}

// SetWorkAsk wires how the operator is asked for what only they may do.
func (s *Server) SetWorkAsk(f func(context.Context, WorkAsk) (WorkAsked, error)) { s.work.ask = f }

// SetWorkGap wires why the operator can approve nothing here, "" when they can.
func (s *Server) SetWorkGap(f func() string) { s.work.gap = f }

// SetWorkIdle wires the switches that are set and do nothing.
func (s *Server) SetWorkIdle(idle []string) { s.work.idle = idle }

// WorkStatus is what GET /api/work/status answers.
type WorkStatus struct {
	work.Status
	NoApprovals string `json:"no_approvals,omitempty"`
	// Idle are switches that are set and do nothing, each with why.
	Idle []string `json:"idle,omitempty"`
}

func (s *Server) askOperator(w http.ResponseWriter, r *http.Request, a WorkAsk) {
	if s.work.ask == nil {
		writeJSON(w, http.StatusForbidden, map[string]any{"code": "operator_only", "error": "only the operator may do this, and they cannot be asked"})
		return
	}
	asked, err := s.work.ask(r.Context(), a)
	if err != nil {
		workAnswer(w, nil, err)
		return
	}
	if is := sessionOf(r.Context()); is.by.Kind != "" && !is.who.Operator {
		asked.Change = "" // it names the work, which this chat may not be told
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"asked": asked})
}

// workBy refuses a caller who says they are the operator, which nobody can
// show here.
func (s *Server) workBy(w http.ResponseWriter, by work.Actor) bool {
	if by.Kind != work.Operator {
		return true
	}
	writeJSON(w, http.StatusForbidden, map[string]any{"code": "operator_unproven",
		"error": "KARMAX cannot tell that this is the operator; act for a session, as kind:session, or take the item over"})
	return false
}

type workRoutes struct {
	ask          func(context.Context, WorkAsk) (WorkAsked, error)
	gap          func() string
	idle         []string
	svc          work.Service
	pack, recall http.HandlerFunc
	words        func(ctx context.Context, busID string) (workroute.Event, bool)
	filter       func(string) string
}

func (s *Server) registerWorkRoutes(mux *http.ServeMux) {
	for route, h := range map[string]http.HandlerFunc{
		"GET /api/work/status":        s.workStatus,
		"GET /api/work/items":         s.workItems,
		"GET /api/work/items/{id}":    s.workItem,
		"POST /api/work/items/{id}":   s.workUpdate,
		"POST /api/work/claim":        s.workClaim,
		"POST /api/work/release":      s.workRelease,
		"POST /api/work/done":         s.workDone,
		"POST /api/work/note":         s.workNote,
		"POST /api/work/join":         s.workJoin,
		"POST /api/work/split":        s.workSplit,
		"POST /api/work/settle":       s.workSettle,
		"POST /api/work/heartbeat":    s.workHeartbeat,
		"GET /api/work/map":           s.workMap,
		"POST /api/work/map":          s.workSetMap,
		"POST /api/work/dismiss":      s.workDismiss,
		"POST /api/work/install/take": s.workTakeInstall,
		"POST /api/work/pack":         s.workOther(func() http.HandlerFunc { return s.work.pack }),
		"POST /api/work/recall":       s.workOther(func() http.HandlerFunc { return s.work.recall }),
	} {
		mux.HandleFunc(route, s.auth(s.workAuth(s.workAs(route, h))))
	}
	s.registerWorkReview(mux) // work_routes.go
}

func (s *Server) workAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if scopeFromContext(r.Context()) != scopeFull && !sessionMayWork(r.Context(), r.Pattern) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "work items need the operator's token"})
			return
		}
		if s.work.svc == nil || s.work.svc.Status().Mode == work.Off {
			writeJSON(w, http.StatusOK, map[string]any{"mode": work.Off})
			return
		}
		next(w, r)
	}
}

func (s *Server) workOther(h func() http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h := h(); h != nil {
			h(w, r)
			return
		}
		writeJSON(w, http.StatusNotImplemented, map[string]any{"error": "not available in this build", "code": "unavailable"})
	}
}

// workAnswer writes v, or the error as a code a caller can act on.
func workAnswer(w http.ResponseWriter, v any, err error) {
	if err == nil {
		writeJSON(w, http.StatusOK, v)
		return
	}
	status, code := http.StatusServiceUnavailable, "unavailable"
	for _, m := range []struct {
		err    error
		status int
		code   string
	}{
		{work.ErrNotFound, http.StatusNotFound, "not_found"},
		{work.ErrInvalid, http.StatusBadRequest, "invalid"},
		{work.ErrOwned, http.StatusConflict, "owned"},
		{work.ErrStale, http.StatusConflict, "stale_epoch"},
		{work.ErrBoundary, http.StatusConflict, "boundary"},
		{work.ErrNotSame, http.StatusConflict, "not_same"},
		{work.ErrState, http.StatusConflict, "state"},
		{work.ErrNotGone, http.StatusConflict, "not_gone"},
		{work.ErrChecker, http.StatusForbidden, "checker_only"},
		{work.ErrInstall, http.StatusConflict, "other_install"},
	} {
		if errors.Is(err, m.err) {
			status, code = m.status, m.code
			break
		}
	}
	writeJSON(w, status, map[string]any{"error": err.Error(), "code": code})
}

func workBody(w http.ResponseWriter, r *http.Request, v any) bool {
	d := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid body: " + err.Error(), "code": "invalid"})
		return false
	}
	return true
}

func (s *Server) workStatus(w http.ResponseWriter, _ *http.Request) {
	st := WorkStatus{Status: s.work.svc.Status()}
	if s.work.gap != nil {
		st.NoApprovals = s.work.gap()
	}
	st.Idle = s.work.idle
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) workItems(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	query := work.Query{Boundary: q.Get("boundary"), Kind: work.Kind(q.Get("kind")), Owner: work.OwnerKind(q.Get("owner")),
		Session: q.Get("session"), Limit: min(limit, 1000)}
	switch st := q.Get("state"); st {
	case "", "live":
	case "all":
		query.States = work.AllStates
	default:
		for _, v := range strings.Split(st, ",") {
			query.States = append(query.States, work.State(strings.TrimSpace(v)))
		}
	}
	items, err := s.work.svc.List(r.Context(), query)
	if audience := q.Get("audience"); audience != "" && err == nil {
		seen := []work.Item{}
		for _, it := range items {
			it, err := s.work.svc.View(r.Context(), it.ID, audience)
			if errors.Is(err, work.ErrNotFound) {
				continue
			}
			if err != nil {
				workAnswer(w, nil, err)
				return
			}
			seen = append(seen, it)
		}
		items = seen
	}
	workAnswer(w, map[string]any{"items": items}, err)
}

func (s *Server) workItem(w http.ResponseWriter, r *http.Request) {
	id, audience := r.PathValue("id"), r.URL.Query().Get("audience")
	it, err := s.work.svc.View(r.Context(), id, audience)
	if err != nil {
		workAnswer(w, nil, err)
		return
	}
	events, err := s.work.svc.Events(r.Context(), id, audience, 50)
	if err != nil {
		workAnswer(w, nil, err)
		return
	}
	notes, err := s.work.svc.Notes(r.Context(), work.NoteQuery{Item: id, Audience: audience})
	workAnswer(w, map[string]any{"item": it, "events": events, "notes": notes}, err)
}

func (s *Server) workUpdate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		By         work.Actor   `json:"by"`
		Status     *work.State  `json:"status"`
		WaitingFor *string      `json:"waiting_for"`
		NextStep   *string      `json:"next_step"`
		Summary    *string      `json:"summary"`
		Severity   *string      `json:"severity"`
		Watch      string       `json:"watch"`
		Help       *work.Helper `json:"help"`
	}
	if !workBody(w, r, &in) || !s.workBy(w, in.By) {
		return
	}
	it, err := s.work.svc.Update(r.Context(), r.PathValue("id"), in.By, work.Change{Status: in.Status, WaitingFor: in.WaitingFor,
		NextStep: in.NextStep, Summary: in.Summary, Severity: in.Severity, Watch: in.Watch, Help: in.Help})
	workAnswer(w, map[string]any{"item": s.shownItem(r.Context(), it, err)}, err)
}

func (s *Server) workClaim(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Item         string      `json:"item"`
		By           work.Actor  `json:"by"`
		Taken        work.Taking `json:"taken"`
		LeaseSeconds int         `json:"lease_seconds"`
	}
	if !workBody(w, r, &in) {
		return
	}
	if in.By.Kind == work.Operator {
		s.askOperator(w, r, WorkAsk{Item: in.Item, By: in.By})
		return
	}
	lease := time.Duration(min(max(in.LeaseSeconds, 0), 24*3600)) * time.Second
	got, err := s.work.svc.Claim(r.Context(), work.Claim{Item: in.Item, By: in.By, Taken: in.Taken, Lease: lease})
	got.Item = s.shownItem(r.Context(), got.Item, err)
	workAnswer(w, got, err)
}

func (s *Server) workRelease(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Item string     `json:"item"`
		By   work.Actor `json:"by"`
		To   work.Actor `json:"to"`
	}
	if !workBody(w, r, &in) || !s.workBy(w, in.By) {
		return
	}
	it, err := s.work.svc.Release(r.Context(), in.Item, in.By, in.To)
	workAnswer(w, map[string]any{"item": s.shownItem(r.Context(), it, err)}, err)
}

func (s *Server) workDone(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Item        string     `json:"item"`
		By          work.Actor `json:"by"`
		Outcome     string     `json:"outcome"`
		Drop        bool       `json:"drop"`
		CheckPassed bool       `json:"check_passed"`
		Successes   int        `json:"successes"`
	}
	if !workBody(w, r, &in) || !s.workBy(w, in.By) {
		return
	}
	var it work.Item
	var err error
	if in.Drop {
		it, err = s.work.svc.Drop(r.Context(), in.Item, in.By, in.Outcome)
	} else {
		it, err = s.work.svc.Finish(r.Context(), work.Finish{Item: in.Item, By: in.By, Outcome: in.Outcome,
			CheckPassed: in.CheckPassed, Successes: in.Successes})
	}
	workAnswer(w, map[string]any{"item": s.shownItem(r.Context(), it, err)}, err)
}

// noteTTL is how long a note lives when its writer does not say.
const noteTTL = 14 * 24 * time.Hour

func (s *Server) workNote(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Item       string     `json:"item"`
		Boundary   string     `json:"boundary"`
		Text       string     `json:"text"`
		TTLSeconds int64      `json:"ttl_seconds"`
		Audience   string     `json:"audience"`
		Event      string     `json:"event"`
		By         work.Actor `json:"by"`
	}
	if !workBody(w, r, &in) || !s.workBy(w, in.By) {
		return
	}
	ttl := noteTTL
	if in.TTLSeconds > 0 {
		ttl = time.Duration(min(in.TTLSeconds, 365*24*3600)) * time.Second
	}
	n, err := s.work.svc.AddNote(r.Context(), work.Note{Item: in.Item, Boundary: in.Boundary, Text: in.Text, Audience: in.Audience,
		Event: in.Event, By: strings.Trim(string(in.By.Kind)+":"+in.By.Session, ":"), ExpiresAt: time.Now().Add(ttl).Unix()})
	workAnswer(w, map[string]any{"note": n}, err)
}

func (s *Server) workJoin(w http.ResponseWriter, r *http.Request) {
	var in struct {
		From string     `json:"from"`
		Into string     `json:"into"`
		By   work.Actor `json:"by"`
	}
	if !workBody(w, r, &in) || !s.workBy(w, in.By) {
		return
	}
	in.By.Signed = sessionOf(r.Context()).by.Kind != ""
	it, err := s.work.svc.Join(r.Context(), in.From, in.Into, in.By)
	workAnswer(w, map[string]any{"item": s.shownItem(r.Context(), it, err)}, err)
}

func (s *Server) workSplit(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Item  string     `json:"item"`
		Event string     `json:"event"`
		By    work.Actor `json:"by"`
	}
	if !workBody(w, r, &in) || !s.workBy(w, in.By) {
		return
	}
	in.By.Signed = sessionOf(r.Context()).by.Kind != ""
	it, err := s.work.svc.Split(r.Context(), in.Item, in.Event, in.By)
	workAnswer(w, map[string]any{"item": s.shownItem(r.Context(), it, err)}, err)
}

func (s *Server) workSettle(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Item  string     `json:"item"`
		Event string     `json:"event"`
		Into  string     `json:"into"`
		By    work.Actor `json:"by"`
	}
	if !workBody(w, r, &in) || !s.workBy(w, in.By) {
		return
	}
	it, err := s.work.svc.Settle(r.Context(), in.Item, in.Event, in.Into, in.By)
	workAnswer(w, map[string]any{"item": it}, err)
}

func (s *Server) workHeartbeat(w http.ResponseWriter, r *http.Request) {
	var in work.Beat
	if !workBody(w, r, &in) {
		return
	}
	got, err := s.work.svc.Heartbeat(r.Context(), in)
	workAnswer(w, map[string]any{"session": got}, err)
}

func (s *Server) workMap(w http.ResponseWriter, r *http.Request) {
	mapped, err := s.work.svc.Mappings(r.Context())
	if err != nil {
		workAnswer(w, nil, err)
		return
	}
	unmapped, err := s.work.svc.Unmapped(r.Context())
	workAnswer(w, map[string]any{"mapped": mapped, "unmapped": unmapped}, err)
}

func (s *Server) workSetMap(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Ref      string     `json:"ref"`
		Boundary string     `json:"boundary"`
		By       work.Actor `json:"by"`
	}
	if !workBody(w, r, &in) {
		return
	}
	s.askOperator(w, r, WorkAsk{Ref: in.Ref, Boundary: in.Boundary, By: in.By})
}

func (s *Server) workDismiss(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Item   string     `json:"item"`
		Reason string     `json:"reason"`
		By     work.Actor `json:"by"`
	}
	if !workBody(w, r, &in) {
		return
	}
	if in.Reason = strings.TrimSpace(in.Reason); in.Item == "" || in.Reason == "" {
		workAnswer(w, nil, fmt.Errorf("%w: dismissing needs an item and a reason", work.ErrInvalid))
		return
	}
	s.askOperator(w, r, WorkAsk{Dismiss: &WorkDismissal{Item: in.Item, Reason: in.Reason}, By: in.By})
}

func (s *Server) workTakeInstall(w http.ResponseWriter, r *http.Request) {
	var in struct {
		By work.Actor `json:"by"`
	}
	if !workBody(w, r, &in) {
		return
	}
	s.askOperator(w, r, WorkAsk{Install: true, By: in.By})
}
