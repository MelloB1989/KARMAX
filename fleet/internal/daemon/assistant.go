package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/outbound"
)

// The approvals of the assistant itself: what KARMAX wants to do and waits for. KARMAX keeps them, judges what may be
// decided and checks the code. fleetd reads them in the background, so that a slow KARMAX holds up nobody's list, and
// says who decides.

const (
	assistantEvery = 5 * time.Second
	assistantRead  = 10 * time.Second
	// assistantDecide has room for KARMAX to send a code to the operator's chat first.
	assistantDecide = 45 * time.Second
	// assistantReason is how many characters KARMAX takes for the reason of a no, in UTF-16 units, as the app
	// counts them.
	assistantReason = 1000
)

// ErrAssistantAway: KARMAX does not answer about its own approvals.
var ErrAssistantAway = errors.New("the assistant's approvals cannot be read now")

// Assistant is KARMAX, for its own approvals.
type Assistant interface {
	List(ctx context.Context) (l []outbound.AssistantApproval, more int, err error)
	Decide(ctx context.Context, id string, in outbound.AssistantDecision) (outbound.AssistantApproval, error)
	AskCode(ctx context.Context, id, seen string, by outbound.AssistantPerson) (code string, now outbound.AssistantApproval, err error)
}

// assistantDesk is what was read last. Each approval is a ledger.Approval of kind assistant, with KARMAX's own as its
// Args.
type assistantDesk struct {
	mu   sync.Mutex
	on   bool
	of   Assistant // nil: it has no token
	why  string    // why it cannot be read now, "" when it was
	read []ledger.Approval
	more int              // how many more wait, which KARMAX left out
	ids  map[string]int64 // the numbers given, by KARMAX's own id
	// moved counts the decisions: a list that was asked for before one is older than it.
	moved int
}

// SetAssistant has KARMAX's own approvals on the list; nil is a KARMAX that fleetd has no token for. Without a call they
// are not spoken of.
func (f *Fleet) SetAssistant(a Assistant) {
	d := &f.assist
	d.mu.Lock()
	defer d.mu.Unlock()
	d.on, d.of, d.read, d.more = true, a, nil, 0
	if d.why = "they were not read yet"; a == nil {
		d.why = "fleetd has no token for them"
	}
}

// WatchAssistant reads them until ctx ends.
func (f *Fleet) WatchAssistant(ctx context.Context) {
	f.assist.mu.Lock()
	of := f.assist.of
	f.assist.mu.Unlock()
	if of == nil {
		return
	}
	t := time.NewTicker(assistantEvery)
	defer t.Stop()
	for {
		f.ReadAssistant(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// ReadAssistant reads them once.
func (f *Fleet) ReadAssistant(ctx context.Context) {
	d := &f.assist
	d.mu.Lock()
	of, moved := d.of, d.moved
	d.mu.Unlock()
	if of == nil {
		return
	}
	rctx, cancel := context.WithTimeout(ctx, assistantRead)
	defer cancel()
	l, more, err := of.List(rctx)
	if ctx.Err() != nil {
		return
	}
	why, read := "", []ledger.Approval(nil)
	if err == nil {
		read, err = f.assistantRows(l)
	}
	if err != nil {
		why = assistantWhy(err)
	}
	d.mu.Lock()
	if d.moved != moved { // decided meanwhile: the next read has it
		d.mu.Unlock()
		return
	}
	was := d.why
	changed := was != why
	if d.why = why; why == "" {
		changed = changed || d.more != more || !slices.EqualFunc(d.read, read, sameRow)
		d.read, d.more = read, more
	}
	d.mu.Unlock()
	if was != why {
		if why != "" {
			f.Log("the assistant's approvals cannot be read: %v", err)
		} else {
			f.Log("the assistant's approvals are read")
		}
	}
	if changed {
		f.db.ApprovalsMoved()
	}
}

func sameRow(a, b ledger.Approval) bool { return a.ID == b.ID && string(a.Args) == string(b.Args) }

// assistantWhy is why they cannot be read, in words without an address.
func assistantWhy(err error) string {
	var no *outbound.AssistantRefused
	switch {
	case errors.As(err, &no) && no.Status == http.StatusNotFound:
		return "KARMAX does not give them out: it is too old, or has no token for it"
	case errors.As(err, &no) && no.Status == http.StatusUnauthorized:
		return "KARMAX does not take fleetd's token for them"
	case errors.Is(err, context.DeadlineExceeded):
		return "KARMAX is too slow to answer"
	}
	return "KARMAX does not answer"
}

func (f *Fleet) assistantRows(l []outbound.AssistantApproval) ([]ledger.Approval, error) {
	out := make([]ledger.Approval, 0, len(l))
	for _, x := range l {
		a, err := f.assistantRow(x)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, nil
}

func (f *Fleet) assistantNumber(proposal string) (int64, error) {
	d := &f.assist
	d.mu.Lock()
	id := d.ids[proposal]
	d.mu.Unlock()
	if id != 0 {
		return id, nil
	}
	id, err := f.db.AssistantNumber(proposal, time.Now())
	if err != nil {
		return 0, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.ids == nil {
		d.ids = map[string]int64{}
	}
	d.ids[proposal] = id
	return id, nil
}

func (f *Fleet) assistantRow(x outbound.AssistantApproval) (ledger.Approval, error) {
	if x.ID == "" || x.Seen == "" {
		return ledger.Approval{}, errors.New("an approval of KARMAX without an id or a version")
	}
	id, err := f.assistantNumber(x.ID)
	if err != nil {
		return ledger.Approval{}, err
	}
	args, err := json.Marshal(x)
	a := ledger.Approval{ID: id, Kind: ledger.ApprovalAssistant, Args: args, State: x.State, At: x.At, Decided: x.Decided, Note: x.Note}
	if x.DecidedBy != nil {
		a.DecidedBy, a.DecidedName = x.DecidedBy.Login, x.DecidedBy.Name
	}
	return a, err
}

// list is what waits, and what was decided since then; nothing while KARMAX cannot be read.
func (d *assistantDesk) list(since time.Time) (out []ledger.Approval) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.why != "" {
		return nil
	}
	for _, a := range d.read {
		if a.State == ledger.Pending || !a.Decided.Before(since) {
			out = append(out, a)
		}
	}
	return out
}

func (d *assistantDesk) one(id int64) (ledger.Approval, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.why != "" {
		return ledger.Approval{}, fmt.Errorf("%w: %s", ErrAssistantAway, d.why)
	}
	if i := slices.IndexFunc(d.read, func(a ledger.Approval) bool { return a.ID == id }); i >= 0 {
		return d.read[i], nil
	}
	return ledger.Approval{}, fmt.Errorf("%w: no approval %d", ErrNoTask, id)
}

// keep puts one approval in as it is now.
func (d *assistantDesk) keep(a ledger.Approval) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.moved++
	// A copy: a list that was given out is not changed.
	d.read = slices.Clone(d.read)
	if i := slices.IndexFunc(d.read, func(b ledger.Approval) bool { return a.ID == b.ID }); i >= 0 {
		d.read[i] = a
	}
}

// AssistantUnread is why they cannot be read now, "" when they can, or when fleetd is not to read them.
func (f *Fleet) AssistantUnread() string {
	f.assist.mu.Lock()
	defer f.assist.mu.Unlock()
	if !f.assist.on || f.assist.why == "" {
		return ""
	}
	return ErrAssistantAway.Error() + ": " + f.assist.why
}

// AssistantMore is how many of them wait that are not on the list: KARMAX gives out the newest.
func (f *Fleet) AssistantMore() int {
	f.assist.mu.Lock()
	defer f.assist.mu.Unlock()
	if f.assist.why != "" {
		return 0
	}
	return f.assist.more
}

func ofAssistant(a ledger.Approval) (x outbound.AssistantApproval) {
	_ = json.Unmarshal(a.Args, &x) // assistantRow made it
	return x
}

// assistantView is ApprovalView of one of them.
func (f *Fleet) assistantView(a ledger.Approval, who Decider) fleetapi.ApprovalItem {
	x := ofAssistant(a)
	out := fleetapi.ApprovalItem{ID: a.ID, Source: fleetapi.SourceAssistant, Kind: a.Kind, Agent: fleetapi.SourceAssistant, Args: json.RawMessage(`{}`),
		Effect: "The assistant does this once, with the operator's accounts.", Masked: x.Masked,
		At: x.At, State: x.State, Decided: x.Decided, Seen: x.Seen, CodeOnly: x.CodeOnly}
	clean := func(text string) string {
		got := f.Clean(text)
		out.Masked = out.Masked || got != text
		return got
	}
	out.Title, out.Reason, out.Action, out.Note = clean(x.Title), clean(x.Reason), clean(x.Action), clean(x.Note)
	out.Floor = &fleetapi.ApprovalFloor{State: x.Floor.State, Rule: clean(x.Floor.Rule)}
	if x.DecidedBy != nil {
		out.DecidedBy = &fleetapi.Person{Login: x.DecidedBy.Login, Name: x.DecidedBy.Name}
	}
	if x.State != ledger.Pending {
		return out
	}
	out.NeedsCode, out.YesElsewhere = x.NeedsCode, x.YesElsewhere
	if err := mayDecideAssistant(x, who); err != nil {
		out.WhyNot = strings.TrimPrefix(err.Error(), ErrRefused.Error()+": ")
	} else {
		out.MayDecide = true
	}
	return out
}

// mayDecideAssistant is why who may not decide on x, nil when they may. KARMAX knows the chat a request came from and
// not whose login that is: a member decides only what cannot be their own.
func mayDecideAssistant(x outbound.AssistantApproval, who Decider) error {
	switch {
	case who.Operator:
		return nil
	case !who.Vouched:
		return fmt.Errorf("%w: only a person decides this, on their own device: the full token is the assistant's own", ErrRefused)
	case x.Raised == "own":
		return nil
	case x.Raised == "chat":
		return fmt.Errorf("%w: it was asked for in a chat with somebody else, and fleetd cannot tell whether that was you: only the operator decides it", ErrRefused)
	}
	return fmt.Errorf("%w: it is not known who asked for this: only the operator decides it", ErrRefused)
}

// decideAssistant passes on what who decided; KARMAX judges it.
func (f *Fleet) decideAssistant(ctx context.Context, id int64, who Decider, in fleetapi.ApprovalDecide) (ledger.Approval, error) {
	reason := strings.TrimSpace(in.Reason)
	if *in.Approve && reason != "" {
		return ledger.Approval{}, fmt.Errorf("%w: a yes to the assistant is to the text as it stands and takes no reason", ErrBadInput)
	}
	if len(utf16.Encode([]rune(reason))) > assistantReason {
		return ledger.Approval{}, fmt.Errorf("%w: a reason has at most 1,000 characters", ErrBadInput)
	}
	a, err := f.assist.one(id)
	if err != nil {
		return a, err
	}
	x := ofAssistant(a)
	if err := mayDecideAssistant(x, who); err != nil {
		return a, err
	}
	f.assist.mu.Lock()
	of := f.assist.of
	f.assist.mu.Unlock()
	// Whoever asked may hang up: what was decided is to be known.
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), assistantDecide)
	defer cancel()
	now, err := of.Decide(dctx, x.ID, outbound.AssistantDecision{Approve: *in.Approve, Seen: in.Seen, Reason: reason, Code: strings.TrimSpace(in.Code),
		By: outbound.AssistantPerson{Login: who.Login, Name: who.Name}})
	if no := f.assistantRefused(id, x, err); no != nil {
		return a, no
	}
	if err != nil {
		f.Log("a decision on approval %d of the assistant got no answer: %v", id, err)
		return a, fmt.Errorf("%w: %s. It is not known whether your decision was taken: look again", ErrAssistantAway, assistantWhy(err))
	}
	b, err := f.assistantRow(now)
	if err != nil {
		return a, err
	}
	f.assist.keep(b)
	f.event(f.cfg.Orchestrator.Name, "assistant.decision", "", map[string]any{"approval": id, "approve": *in.Approve, "by": who.Login})
	f.db.ApprovalsMoved()
	return b, nil
}

// AskCode has the code for a yes to one of the assistant's sent to the operator's chat. It is never the yes: when none is
// needed any more it says so, and who asked is to say yes anew.
func (f *Fleet) AskCode(ctx context.Context, id int64, who Decider, in fleetapi.ApprovalDecide) (fleetapi.ApprovalCode, error) {
	var none fleetapi.ApprovalCode
	switch {
	case !in.CodeOnly:
		return none, fmt.Errorf("%w: this asks for a code alone", ErrBadInput)
	case !ledger.OfAssistant(id):
		return none, fmt.Errorf("%w: only the code of one of the assistant's is asked for with code_only", ErrBadInput)
	case in.Seen == "":
		return none, fmt.Errorf("%w: a request for a code needs seen, the version it is for", ErrBadInput)
	case in.Approve != nil && !*in.Approve || strings.TrimSpace(in.Reason) != "" || strings.TrimSpace(in.Code) != "":
		return none, fmt.Errorf("%w: code_only asks for the code and decides nothing: it takes no no, no reason and no code", ErrBadInput)
	}
	who = f.decides(who)
	a, err := f.assist.one(id)
	if err != nil {
		return none, err
	}
	x := ofAssistant(a)
	if err := mayDecideAssistant(x, who); err != nil {
		return none, err
	}
	if !x.CodeOnly {
		return none, fmt.Errorf("%w: KARMAX is too old to send a code without a yes", ErrRefused)
	}
	f.assist.mu.Lock()
	of := f.assist.of
	f.assist.mu.Unlock()
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), assistantDecide)
	defer cancel()
	code, now, err := of.AskCode(dctx, x.ID, in.Seen, outbound.AssistantPerson{Login: who.Login, Name: who.Name})
	if no := f.assistantRefused(id, x, err); no != nil {
		return none, no
	}
	if err != nil {
		f.Log("a request for the code of approval %d of the assistant got no answer: %v", id, err)
		return none, fmt.Errorf("%w: %s. It is not known whether a code was sent: look in the operator's chat", ErrAssistantAway, assistantWhy(err))
	}
	f.event(f.cfg.Orchestrator.Name, "assistant.code", "", map[string]any{"approval": id, "code": code, "by": who.Login})
	if b, err := f.assistantRow(now); err == nil && now.ID == x.ID {
		f.assist.keep(b)
		f.db.ApprovalsMoved()
	}
	return fleetapi.ApprovalCode{Code: code}, nil
}

// assistantRefused is err for whoever asked when KARMAX refused x with it, and nil when it is none of its refusals. What
// it says of x as it is now is kept.
func (f *Fleet) assistantRefused(id int64, x outbound.AssistantApproval, err error) error {
	var no *outbound.AssistantRefused
	if !errors.As(err, &no) {
		return nil
	}
	if no.Now != nil && no.Now.ID == x.ID {
		if b, err := f.assistantRow(*no.Now); err == nil {
			f.assist.keep(b)
			f.db.ApprovalsMoved()
		}
	}
	switch no.Status {
	case http.StatusForbidden:
		return fmt.Errorf("%w: %s", ErrRefused, no.Text)
	case http.StatusConflict:
		return fmt.Errorf("%w: %s", ErrConflict, no.Text)
	case http.StatusBadRequest:
		return fmt.Errorf("%w: %s", ErrBadInput, no.Text)
	case http.StatusNotFound:
		return fmt.Errorf("%w: no approval %d", ErrNoTask, id)
	}
	return fmt.Errorf("%w: %s", ErrAssistantAway, no.Text)
}
