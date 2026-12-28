package api

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf16"

	"github.com/MelloB1989/karmax/internal/approvalwords"
	"github.com/MelloB1989/karmax/internal/safety"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/withheld"
	"go.uber.org/zap"
)

// The approvals for a fleetd, which shows them to people of its own and passes
// on what one of them decided. fleetd vouches for who that is; what may be
// decided, and what takes the code of the operator's chat, is judged here.

const (
	fleetDecidedFor  = 7 * 24 * time.Hour
	fleetDecidedMost = 200
	fleetTokenLeast  = 24
	// fleetOpenMost is how many of those that wait are given out, newest first.
	fleetOpenMost = 200
	// fleetReasonMost is how many characters the reason of a no may have, in
	// UTF-16 units, as the app counts them.
	fleetReasonMost = 1000
	// byFleet begins DecidedBy of a decision that came through a fleetd.
	byFleet = "fleet: "
)

// fleetDoor is what opens the approvals to a fleetd; the zero one is shut.
type fleetDoor struct {
	token string
	// code takes the code that the person with that login gave for a yes to p,
	// or says why it is not taken; "" has it asked for in the operator's chat,
	// and that is a FleetCodeAsked when it is there. Nil when they have no such
	// chat.
	code func(p store.StoredProposal, code, login string) error
	// elsewhere is where alone the code of p is taken, "" when it is here too.
	elsewhere func(p store.StoredProposal) string
	// words are those of the approvals given out last, by their hash.
	mu    sync.Mutex
	words map[string]fleetWords
}

// fleetWords is what an approval says, without its secrets.
type fleetWords struct {
	title, reason, action string
	masked                bool
	// seem is that they are what they seem to a reader, whole.
	seem bool
}

// wordsOf masks p's words once for each text of it: that is slow, and a fleetd
// asks for the list every few seconds.
func (d *fleetDoor) wordsOf(p store.StoredProposal) fleetWords {
	key := p.Hash()
	d.mu.Lock()
	w, ok := d.words[key]
	d.mu.Unlock()
	if ok {
		return w
	}
	w = fleetWords{title: safety.MaskCommands(p.Title), reason: safety.MaskCommands(p.Summary), action: safety.MaskCommands(p.ProposedAction)}
	w.masked = w.title != p.Title || w.reason != p.Summary || w.action != p.ProposedAction
	w.seem = !w.masked && approvalwords.AsTheySeem(p.Title, p.Summary, p.ProposedAction)
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.words == nil {
		d.words = map[string]fleetWords{}
	}
	d.words[key] = w
	return w
}

// noteOf is the reason of a no as whoever gave it wrote it, without secrets. The
// codes in it are not looked for: which word is hidden would say which one is a
// code, to somebody who may only have guessed.
func (d *fleetDoor) noteOf(p store.StoredProposal) fleetWords {
	key := noteKey(p)
	d.mu.Lock()
	w, ok := d.words[key]
	d.mu.Unlock()
	if ok {
		return w
	}
	note := p.DecisionNote
	if r := []rune(note); len(r) > fleetReasonMost { // not from here: a longer one is not taken
		note = string(r[:fleetReasonMost])
		// Not half of a secret, which would not be known for one.
		note = note[:strings.LastIndexFunc(note, unicode.IsSpace)+1] + "…"
	}
	w.reason = safety.MaskCommands(note)
	w.masked = w.reason != note
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.words == nil {
		d.words = map[string]fleetWords{}
	}
	d.words[key] = w
	return w
}

func noteKey(p store.StoredProposal) string { return "note " + p.Hash() }

// keepOnly forgets the words of all but those in l.
func (d *fleetDoor) keepOnly(l []store.StoredProposal) {
	on := make(map[string]bool, len(l))
	for _, p := range l {
		on[p.Hash()], on[noteKey(p)] = true, true
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	maps.DeleteFunc(d.words, func(key string, _ fleetWords) bool { return !on[key] })
}

// SetFleetToken opens the approvals to the holder of token, and nothing else
// to them. "" leaves them shut, and so does one that opens something else.
// Call it before Start, after SetWorkerToken.
func (s *Server) SetFleetToken(token string) error {
	token = strings.TrimSpace(token)
	s.fleet.token = ""
	switch {
	case token == "":
		return nil
	case len(token) < fleetTokenLeast:
		return fmt.Errorf("KARMAX_FLEET_APPROVALS_TOKEN is shorter than %d characters", fleetTokenLeast)
	case slices.Contains([]string{s.token, s.browserToken, s.workerToken}, token):
		return errors.New("KARMAX_FLEET_APPROVALS_TOKEN is also another token of this KARMAX; it needs one of its own")
	}
	s.fleet.token = token
	return nil
}

// OnFleetApprovals sets who checks a code, and who says where alone the code of
// an approval is taken.
func (s *Server) OnFleetApprovals(code func(p store.StoredProposal, code, login string) error, elsewhere func(store.StoredProposal) string) {
	s.fleet.code, s.fleet.elsewhere = code, elsewhere
}

// FleetCodeAsked says that the code of an approval is in the operator's chat, or
// on its way there. It is why a yes without the code is not taken.
type FleetCodeAsked string

func (e FleetCodeAsked) Error() string { return string(e) }

// fleetAuth lets in the fleet token and no other, the operator's own included:
// a decision here is in the name of a person whom only fleetd knows. Every
// other caller hears what auth has to say to them.
func (s *Server) fleetAuth(next http.HandlerFunc) http.HandlerFunc {
	others := s.auth(func(w http.ResponseWriter, _ *http.Request) {
		if s.fleet.token == "" {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "the approvals are not open to a fleetd: KARMAX_FLEET_APPROVALS_TOKEN is not set"})
			return
		}
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "only a fleetd's own token opens this"})
	})
	return func(w http.ResponseWriter, r *http.Request) {
		got, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if s.fleet.token == "" || !bearer || subtle.ConstantTimeCompare([]byte(got), []byte(s.fleet.token)) != 1 {
			others(w, r)
			return
		}
		next(w, r)
	}
}

// FleetPerson is who decided, as fleetd knows them.
type FleetPerson struct {
	Login string `json:"login"`
	Name  string `json:"name,omitempty"`
}

// FleetApproval is one approval as a fleetd is given it: never the context it
// came from, nor what the agent answered.
type FleetApproval struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Reason string `json:"reason,omitempty"`
	Action string `json:"action"`
	Masked bool   `json:"masked,omitempty"`
	// Seen is this text of it; a decision is on one text.
	Seen  string `json:"seen"`
	Floor struct {
		State string `json:"state"` // on, off, unknown
		Rule  string `json:"rule,omitempty"`
	} `json:"floor"`
	// Raised is store.RaisedOwn, store.RaisedChat, or "" when it is not known.
	Raised string    `json:"raised"`
	At     time.Time `json:"at"`
	State  string    `json:"state"` // pending, approved, ran, failed, denied, withdrawn
	Note   string    `json:"note,omitempty"`
	// NeedsCode: a yes takes the code of the operator's chat. YesElsewhere is
	// where alone a yes can be given.
	NeedsCode    bool         `json:"needs_code,omitempty"`
	YesElsewhere string       `json:"yes_elsewhere,omitempty"`
	Decided      *time.Time   `json:"decided,omitempty"`
	DecidedBy    *FleetPerson `json:"decided_by,omitempty"`
	// CodeOnly: a decision on it may be a request for the code alone, which is
	// never a yes. A KARMAX that does not say so does not know that request.
	CodeOnly bool `json:"code_only"`
}

// needsCode: only what is known to be off the hard floor, and says what it said
// when that was judged, goes without the code.
func needsCode(p store.StoredProposal) bool {
	return p.Floor != store.FloorOff || p.RaisedHash != p.Hash()
}

func (s *Server) yesElsewhere(p store.StoredProposal) string {
	switch {
	case p.Kind == WorkProposal:
		return "It changes who work belongs to: a yes counts only in the operator's own chat."
	case p.Kind == HowtoProposal:
		return "It is kept as a how-to: a yes counts only in the operator's own chat or on their paired phone."
	case !s.asSeen(p):
		return "Some of its words are masked here, or can be read as others than they are: a yes counts only where the operator sees the exact text."
	case !needsCode(p):
		return ""
	case s.fleet.code == nil:
		return "It takes a code, and the operator has no chat to get one in: a yes counts only in their app."
	case s.fleet.elsewhere != nil:
		return s.fleet.elsewhere(p)
	}
	return ""
}

// asSeen reports that whoever reads p in a fleetd's list reads what it says.
func (s *Server) asSeen(p store.StoredProposal) bool {
	w := s.fleet.wordsOf(p)
	return w.seem && !slices.ContainsFunc([]string{w.title, w.reason, w.action}, func(text string) bool { return withheld.Mask(text) != text })
}

func (s *Server) forFleet(p store.StoredProposal) FleetApproval {
	out := FleetApproval{ID: p.ID, Seen: p.Hash(), Raised: p.RaisedIn, At: p.CreatedAt.UTC(), CodeOnly: true}
	hide := func(text string) string {
		// A code in here would be another approval's. The codes change, so
		// this is not kept.
		got := withheld.Mask(text)
		out.Masked = out.Masked || got != text
		return got
	}
	w := s.fleet.wordsOf(p)
	out.Masked = w.masked
	out.Title, out.Reason, out.Action = hide(w.title), hide(w.reason), hide(w.action)
	switch p.Floor {
	case store.FloorOff:
		out.Floor.State = "off"
	case "":
		out.Floor.State = "unknown"
	default:
		rule := safety.MaskCommands(p.NamedFloor())
		out.Masked = out.Masked || rule != p.NamedFloor()
		out.Floor.State, out.Floor.Rule = "on", hide(rule)
	}
	if p.Status == "pending" {
		out.State = "pending"
		if out.YesElsewhere = s.yesElsewhere(p); out.YesElsewhere == "" {
			out.NeedsCode = needsCode(p)
		}
		return out
	}
	out.State, out.Note = fleetState(p)
	if p.DecidedAt != nil {
		at := p.DecidedAt.UTC()
		out.Decided = &at
	}
	out.DecidedBy = decidedBy(p)
	if out.State == "denied" && strings.HasPrefix(p.DecidedBy, byFleet) {
		note := s.fleet.noteOf(p)
		out.Note, out.Masked = note.reason, out.Masked || note.masked
	}
	return out
}

// fleetState is how a decided approval stands, in words that are none of the
// agent's.
func fleetState(p store.StoredProposal) (state, note string) {
	switch p.Status {
	case "executed":
		return "ran", ""
	case "failed":
		return "failed", "it was not done, or not all of it: KARMAX has the reason"
	case "rejected":
		return "denied", ""
	case "approved":
		switch p.RunState {
		case store.RunRunning:
			return "approved", "it runs now"
		case store.RunUnknown:
			return "approved", "not known whether it was done: KARMAX stopped before the answer came. Look there before it is asked for again"
		}
	}
	return p.Status, ""
}

func decidedBy(p store.StoredProposal) *FleetPerson {
	switch who, fleet := strings.CutPrefix(p.DecidedBy, byFleet); {
	case fleet:
		login, name, _ := strings.Cut(who, " ")
		return &FleetPerson{Login: login, Name: name}
	case p.DecidedBy == ByPolicy:
		return &FleetPerson{Login: "policy"}
	case p.Status == "withdrawn" || p.DecidedBy == "nobody":
		return nil
	}
	return &FleetPerson{Login: "operator"}
}

// fleetPerson is by as DecidedBy keeps it, "" when it names nobody.
func fleetPerson(by FleetPerson) string {
	login := strings.TrimSpace(by.Login)
	if login == "" || len(login) > 200 || strings.ContainsFunc(login, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) }) {
		return ""
	}
	return strings.TrimSpace(byFleet + login + " " + store.SanitizeName(by.Name, 100))
}

func (s *Server) handleFleetApprovals(w http.ResponseWriter, _ *http.Request) {
	open, err := s.store.ListProposals("pending", 10000)
	if err == nil {
		var done []store.StoredProposal
		if done, err = s.store.ProposalsDecidedWithin(fleetDecidedFor, fleetDecidedMost); err == nil {
			more := max(0, len(open)-fleetOpenMost)
			all := slices.Concat(open[:len(open)-more], done)
			out := make([]FleetApproval, 0, len(all))
			for _, p := range all {
				out = append(out, s.forFleet(p))
			}
			s.fleet.keepOnly(all)
			writeJSON(w, http.StatusOK, map[string]any{"approvals": out, "more": more})
			return
		}
	}
	s.log.Error("the approvals could not be read for a fleetd", zap.Error(err))
	writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "the approvals could not be read"})
}

// Why a decision of a fleetd was not taken, beside the words.
const (
	fleetChanged   = "changed"   // it says something else than what was seen
	fleetDecided   = "decided"   // somebody was faster
	fleetCode      = "code"      // it takes the code, or that was a wrong one
	fleetElsewhere = "elsewhere" // a yes cannot be given here
)

func (s *Server) handleFleetDecision(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Approve *bool       `json:"approve"`
		Seen    string      `json:"seen"`
		Reason  string      `json:"reason"`
		Code    string      `json:"code"`
		By      FleetPerson `json:"by"`
		// CodeOnly asks for the code and decides nothing, whatever Approve says.
		CodeOnly bool `json:"code_only"`
	}
	refuse := func(status int, reason, text string, p *store.StoredProposal) {
		out := map[string]any{"error": text, "reason": reason}
		if p != nil {
			out["approval"] = s.forFleet(*p)
		}
		writeJSON(w, status, out)
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
		refuse(http.StatusBadRequest, "", "invalid json", nil)
		return
	}
	by, reason := fleetPerson(in.By), strings.TrimSpace(in.Reason)
	decides := reason != "" || strings.TrimSpace(in.Code) != ""
	if in.Approve != nil {
		decides = decides || !*in.Approve
	}
	switch {
	case in.CodeOnly && decides:
		refuse(http.StatusBadRequest, "", "code_only asks for the code and decides nothing: it takes no no, no reason and no code", nil)
		return
	case in.Approve == nil && !in.CodeOnly || in.Seen == "":
		refuse(http.StatusBadRequest, "", "a decision needs approve, true or false, and seen, the text it is on", nil)
		return
	case by == "":
		refuse(http.StatusBadRequest, "", "a decision needs by.login: who decided", nil)
		return
	case in.CodeOnly: // what follows is of a decision
	case *in.Approve && reason != "":
		refuse(http.StatusBadRequest, "", "a yes is to the text as it stands and takes no reason", nil)
		return
	case !*in.Approve && reason == "":
		refuse(http.StatusBadRequest, "", "a no needs a reason", nil)
		return
	case len(utf16.Encode([]rune(reason))) > fleetReasonMost:
		refuse(http.StatusBadRequest, "", "a reason has at most 1,000 characters", nil)
		return
	}
	id := r.PathValue("id")
	read := func() *store.StoredProposal {
		p, err := s.store.GetProposal(id)
		if err != nil {
			s.log.Error("an approval could not be read for a fleetd", zap.String("proposal", id), zap.Error(err))
			refuse(http.StatusInternalServerError, "", "the approval could not be read", nil)
			return nil
		}
		if p == nil {
			refuse(http.StatusNotFound, "", "no such approval", nil)
		}
		return p
	}
	p := read()
	if p == nil {
		return
	}
	if p.Status != "pending" {
		if !in.CodeOnly && p.DecidedBy == by && p.Hash() == in.Seen && *in.Approve == (p.Status != "rejected") {
			writeJSON(w, http.StatusOK, map[string]any{"approval": s.forFleet(*p)})
			return
		}
		refuse(http.StatusConflict, fleetDecided, "it is decided already", p)
		return
	}
	if p.Hash() != in.Seen {
		refuse(http.StatusConflict, fleetChanged, "its text is not what was seen: look again", p)
		return
	}
	if in.CodeOnly {
		s.askFleetCode(w, *p, in.By.Login, refuse)
		return
	}
	decision := "reject"
	if *in.Approve {
		decision = "approve"
		if where := s.yesElsewhere(*p); where != "" {
			refuse(http.StatusForbidden, fleetElsewhere, where, p)
			return
		}
		// Before the code, which is used up by being read.
		if !s.canRunApproval() {
			refuse(http.StatusServiceUnavailable, "", "KARMAX has no agent to do it with now", p)
			return
		}
		if needsCode(*p) {
			if err := s.fleet.code(*p, strings.TrimSpace(in.Code), in.By.Login); err != nil {
				refuse(http.StatusForbidden, fleetCode, err.Error(), p)
				return
			}
		}
	}
	won, err := s.recordDecision(*p, decision, "", reason, by)
	if err == nil && won && *in.Approve {
		// A no's reason is not given to the agent: there it would be the
		// operator's words, with the operator's rights.
		err = s.actOnDecision(*p, decision, "")
	}
	if err != nil {
		s.log.Error("a decision from a fleetd was not carried out", zap.String("proposal", id), zap.Error(err))
		refuse(http.StatusInternalServerError, "", "the decision could not be kept or carried out: look again", nil)
		return
	}
	now := read()
	if now == nil {
		return
	}
	if !won {
		why, text := fleetDecided, "somebody else decided it just now"
		if now.Status == "pending" {
			why, text = fleetChanged, "its text is not what was seen: look again"
		}
		refuse(http.StatusConflict, why, text, now)
		return
	}
	s.log.Info("an approval was decided through a fleetd", zap.String("proposal", id), zap.String("decision", decision), zap.String("by", by))
	writeJSON(w, http.StatusOK, map[string]any{"approval": s.forFleet(*now)})
}

// What became of a request for the code alone.
const (
	fleetCodeSent      = "sent"       // it is in the operator's chat, or on its way
	fleetCodeNotNeeded = "not_needed" // a yes is taken without one now; none was given
)

// askFleetCode answers a request for the code of p. It never decides: when no
// code is needed any more, whoever asked is to say yes anew.
func (s *Server) askFleetCode(w http.ResponseWriter, p store.StoredProposal, login string, refuse func(status int, reason, text string, p *store.StoredProposal)) {
	if where := s.yesElsewhere(p); where != "" {
		refuse(http.StatusForbidden, fleetElsewhere, where, &p)
		return
	}
	if !s.canRunApproval() {
		refuse(http.StatusServiceUnavailable, "", "KARMAX has no agent to do it with now", &p)
		return
	}
	code := fleetCodeNotNeeded
	if needsCode(p) {
		err := s.fleet.code(p, "", login)
		if asked := FleetCodeAsked(""); !errors.As(err, &asked) {
			why := "the code could not be asked for"
			if err != nil {
				why = err.Error()
			}
			refuse(http.StatusForbidden, fleetCode, why, &p)
			return
		}
		code = fleetCodeSent
	}
	writeJSON(w, http.StatusOK, map[string]any{"code": code, "approval": s.forFleet(p)})
}
