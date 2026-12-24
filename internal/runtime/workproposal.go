package runtime

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/MelloB1989/karmax/internal/api"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/workclaim"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// Changes to the record of work that are the operator's alone: which company
// an account, chat, repository owner or directory belongs to, and taking an
// item over. Anybody may ask for one. It becomes a proposal that says exactly
// what changes, and code carries it out, once, when the operator answers it in
// their own chat. No agent turn does it, so nothing else can come of the yes.

const (
	workAskLasts  = 24 * time.Hour
	workAsksAtOne = 10  // waiting for the operator at once
	workRefMax    = 200 // bytes; more would not be shown in full
	// workFloor is why these always wait, whatever the operating policy is.
	workFloor = "who work belongs to"
	// workDecidedBy marks a decision made here. No other path writes it.
	workDecidedBy = "operator (own chat)"
)

// workChange is the change, as it was shown. It is kept as the proposal's
// context, and the proposal's words are made from it alone.
type workChange struct {
	Ref   string `json:"ref,omitempty"`
	To    string `json:"to,omitempty"`
	From  string `json:"from,omitempty"` // the company it was mapped to, "" for none
	Items int    `json:"items,omitempty"`
	Lost  int    `json:"lost,omitempty"` // sessions whose work is another's then

	Item     string `json:"item,omitempty"`
	Title    string `json:"title,omitempty"`
	Company  string `json:"company,omitempty"`
	Owner    string `json:"owner,omitempty"`
	Epoch    int64  `json:"epoch,omitempty"`
	Enforced bool   `json:"enforced,omitempty"`
	// Dismiss is why the fault Item may be left.
	Dismiss  string `json:"dismiss,omitempty"`
	Severity string `json:"severity,omitempty"`

	// Install is the KARMAX that keeps the record now.
	Install string `json:"install,omitempty"`

	// Code names the proposal in the operator's answer.
	Code   string `json:"code"`
	Caller string `json:"caller,omitempty"`
	Asked  int64  `json:"asked"` // Unix milliseconds
}

func (c workChange) same(o workChange) bool {
	return c.Ref == o.Ref && c.To == o.To && c.Item == o.Item && c.Dismiss == o.Dismiss && c.Install == o.Install
}

func (c workChange) expires() time.Time { return time.UnixMilli(c.Asked).Add(workAskLasts) }

func (c workChange) title() string {
	if c.Install != "" {
		return "Keep the record of work on this machine"
	}
	if c.Dismiss != "" {
		return fmt.Sprintf("Leave the fault %q", c.Title)
	}
	if c.Item != "" {
		return fmt.Sprintf("Take over %q", c.Title)
	}
	return c.Ref + " belongs to " + c.To
}

// change says what happens, whole.
func (c workChange) change() string {
	var b strings.Builder
	switch {
	case c.Install != "":
		fmt.Fprintf(&b, "This KARMAX keeps the record of work from then on. The one that keeps it now (install %s) writes nothing more; stop it first, or both work on the same things until it notices.\n", c.Install)
	case c.Dismiss != "":
		fmt.Fprintf(&b, "The fault %s, %q, is dropped though it is still there. Its severity: %s. The reason given: %q.\nIt comes back if it is seen in a week, or gets worse.\n",
			c.Item, c.Title, cmp.Or(c.Severity, "none given"), c.Dismiss)
	case c.Item != "":
		fmt.Fprintf(&b, "Item %s of %s, %q, becomes yours. Its owner now: %s.\n", c.Item, c.Company, c.Title, c.Owner)
		if c.Enforced {
			b.WriteString("KARMAX's sessions leave it alone from then on.\n")
		} else {
			b.WriteString("Ownership is only recorded so far: nothing stops a session that works on it.\n")
		}
	default:
		was := "It belongs to no company yet"
		if c.From != "" {
			was = "It belongs to " + c.From + " now, and its open work leaves there"
		}
		fmt.Fprintf(&b, "Everything from %s is filed under %s.\n%s.\nOpen items that move: %d, and any that arrive before you answer.\n", c.Ref, c.To, was, c.Items)
		if c.Lost > 0 {
			fmt.Fprintf(&b, "Sessions that lose their work to another one that has the same there: %d.\n", c.Lost)
		}
	}
	return strings.TrimSpace(b.String())
}

// fixed is what the operator needs to answer; it is never cut from the message.
func (c workChange) fixed() string {
	return fmt.Sprintf("To agree, write exactly: yes %s\nWithout an answer it lapses on %s.\nAsked for by something that calls itself %s.", c.Code, c.expires().Format("2 Jan at 15:04"), c.Caller)
}

// text is all of it, as the app has it.
func (c workChange) text() string { return c.fixed() + "\n\n" + c.change() }

// code stands for the whole text, so that a yes is to this change and no other.
func (c workChange) code() string {
	c.Code = ""
	return codeOf(c.title(), c.text(), strconv.FormatInt(c.Asked, 10))
}

// changeOf reads a proposal's change back, and refuses one whose words are not
// the ones that change was shown with.
func changeOf(p store.StoredProposal) (c workChange, err error) {
	if err = json.Unmarshal([]byte(p.Context), &c); err != nil {
		return c, errors.New("this proposal does not say what it changes")
	}
	if p.Kind != api.WorkProposal || c.Code != c.code() || p.Title != c.title() || p.ProposedAction != c.text() {
		return c, errors.New("this proposal is not what the operator was shown; ask again")
	}
	return c, nil
}

// shown makes a stranger's words safe to show inside a sentence.
func shown(s string, most int) string {
	return clipRunes(store.SanitizeName(strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, s), 4*most), most)
}

type workProposals struct {
	st    *store.Store
	svc   work.Service
	desk  *workclaim.Desk // nil: nobody is told to stop
	log   *zap.Logger
	now   func() time.Time
	agent string
	// own says whether a chat is known to be the operator's. A doubt is a no.
	own func(agentID, chatID string) bool
	// account says whether an id on a channel is an account of the operator's.
	account func(channel, id string) bool
	// gap is why nobody can approve on this install, "" when the operator can.
	gap func() string

	mu sync.Mutex // one change is asked for or carried out at a time
}

// ask makes a proposal of a change. The same change asked for again is the
// proposal that already waits.
func (w *workProposals) ask(ctx context.Context, a api.WorkAsk) (api.WorkAsked, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	c, err := w.describe(ctx, a)
	if err != nil {
		return api.WorkAsked{}, err
	}
	waiting, err := w.proposals("pending")
	if err != nil {
		return api.WorkAsked{}, err
	}
	open := 0
	for _, p := range waiting {
		was, err := changeOf(p)
		if err != nil || !w.now().Before(was.expires()) {
			continue
		}
		if open++; was.same(c) {
			return api.WorkAsked{Proposal: p.ID, Change: was.change(), Expires: was.expires().Unix()}, nil
		}
	}
	if open >= workAsksAtOne {
		return api.WorkAsked{}, fmt.Errorf("%w: %d such changes already wait for the operator", work.ErrState, open)
	}
	refused, err := w.proposals("rejected")
	if err != nil {
		return api.WorkAsked{}, err
	}
	for _, p := range refused {
		if was, err := changeOf(p); err == nil && p.DecidedBy == workDecidedBy && was.same(c) && w.now().Before(was.expires()) {
			return api.WorkAsked{}, fmt.Errorf("%w: the operator said no to this today", work.ErrState)
		}
	}
	c.Code = c.code()
	doc, err := json.Marshal(c)
	if err != nil {
		return api.WorkAsked{}, err
	}
	p := store.StoredProposal{ID: uuid.New().String(), AgentID: w.agent, Kind: api.WorkProposal, Title: c.title(),
		Context: string(doc), ProposedAction: c.text(), Floor: workFloor}
	if err := w.st.CreateProposal(p); err != nil {
		return api.WorkAsked{}, err
	}
	builtin.AnnounceProposal(w.st, p, "high", c.fixed())
	w.log.Info("work: the operator was asked", zap.String("proposal", p.ID), zap.String("change", p.Title))
	return api.WorkAsked{Proposal: p.ID, Change: c.change(), Expires: c.expires().Unix()}, nil
}

func (w *workProposals) describe(ctx context.Context, a api.WorkAsk) (c workChange, err error) {
	c = workChange{Asked: w.now().UnixMilli(), Caller: "nothing"}
	if by := shown(strings.Trim(string(a.By.Kind)+":"+a.By.Session, ":"), 60); by != "" {
		c.Caller = fmt.Sprintf("%q", by)
	}
	if a.Install {
		if c.Install = shown(w.svc.Status().OtherInstall, 80); c.Install == "" {
			return c, fmt.Errorf("%w: this KARMAX keeps the record already", work.ErrState)
		}
		return c, nil
	}
	if d := a.Dismiss; d != nil {
		it, err := w.svc.Get(ctx, d.Item)
		if err != nil {
			return c, err
		}
		if !it.Status.Live() {
			return c, fmt.Errorf("%w: %s is %s", work.ErrState, it.ID, it.Status)
		}
		if it.Kind != work.KindFault || it.GoneWhen.Check == "" {
			return c, fmt.Errorf("%w: %s is no fault that KARMAX's own checks opened", work.ErrState, it.ID)
		}
		if c.Dismiss = shown(d.Reason, 300); c.Dismiss == "" {
			return c, fmt.Errorf("%w: dismissing needs a reason", work.ErrInvalid)
		}
		c.Item, c.Title, c.Company, c.Severity = it.ID, shown(it.Title, 80), it.Boundary, shown(it.Severity, 20)
		return c, nil
	}
	if a.Item != "" {
		it, err := w.svc.Get(ctx, a.Item)
		if err != nil {
			return c, err
		}
		if !it.Status.Live() {
			return c, fmt.Errorf("%w: %s is %s", work.ErrState, it.ID, it.Status)
		}
		if it.Owner.Kind == work.Operator {
			return c, fmt.Errorf("%w: the operator has %s already", work.ErrState, it.ID)
		}
		c.Item, c.Title, c.Company, c.Epoch = it.ID, shown(it.Title, 80), it.Boundary, it.Epoch
		c.Owner, c.Enforced = ownerShown(it.Owner), w.svc.Status().Claims
		return c, nil
	}
	if c.Ref, c.To, err = work.MapKey(a.Ref, a.Boundary); err != nil {
		return c, err
	}
	if len(c.Ref) > workRefMax || strings.ContainsFunc(c.Ref, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return c, fmt.Errorf("%w: a ref the operator could not be shown as it is", work.ErrInvalid)
	}
	m, err := w.mapping(ctx, c.Ref)
	if err != nil {
		return c, err
	}
	if c.From = m.Boundary; c.From == c.To {
		return c, fmt.Errorf("%w: %s belongs to %s already", work.ErrState, c.Ref, c.To)
	}
	would, err := w.svc.PreviewMapping(ctx, c.Ref, c.To)
	if err != nil {
		return c, err
	}
	c.Items, c.Lost = len(would.Items), lost(would.Owners)
	return c, nil
}

func lost(moves []work.OwnerMove) (n int) {
	for _, m := range moves {
		if m.Lost() {
			n++
		}
	}
	return n
}

func ownerShown(o work.Owner) string {
	if o.Kind == "" {
		return "nobody"
	}
	return shown(strings.Trim(string(o.Kind)+" "+strings.Join(o.Sessions, ", "), " "), 80)
}

// mapping is what the map says of a ref; the zero Mapping when nothing.
func (w *workProposals) mapping(ctx context.Context, ref string) (work.Mapping, error) {
	for _, list := range []func(context.Context) ([]work.Mapping, error){w.svc.Mappings, w.svc.Unmapped} {
		ms, err := list(ctx)
		if err != nil {
			return work.Mapping{}, err
		}
		for _, m := range ms {
			if m.Ref == ref {
				return m, nil
			}
		}
	}
	return work.Mapping{}, nil
}

func (w *workProposals) proposals(status string) ([]store.StoredProposal, error) {
	all, err := w.st.ListProposals(status, 1000)
	var mine []store.StoredProposal
	for _, p := range all {
		if p.Kind == api.WorkProposal {
			mine = append(mine, p)
		}
	}
	return mine, err
}

// agrees reports a message that says yes to this proposal and nothing else: a
// yes and the proposal's code. What else is in a message may be anything, a
// page the operator passes on included.
func (c workChange) agrees(text string) bool { return agreesTo(c.Code, text) }

func agreesTo(code, text string) bool {
	if strings.ContainsAny(text, "?\"'`“”„‘’«»") {
		return false // a question, or somebody's words
	}
	yes, named := false, false
	for _, w := range wordsOf(text) {
		switch {
		case w == strings.ToLower(code):
			named = true
		case slices.Contains([]string{"yes", "ok", "okay", "approve", "approved", "agree", "agreed"}, w):
			yes = true
		case !slices.Contains([]string{"i", "it", "please", "to"}, w):
			return false
		}
	}
	return yes && named && code != ""
}

// operatorSaid is the proof, or says what it lacks: a message that came in
// through a channel that checks a signature, from an account of the operator's
// there, in a direct chat known to be theirs. Not a request to the API, not an
// event that something made to look like one, nothing over a channel anybody on
// this machine can post to, and nobody else who can write in a chat of theirs.
//
// A webhook channel's token vouches for who posts, and not for the sender the
// post names; and sessions may hold it.
func (w *workProposals) operatorSaid(evt bus.Event) error {
	channel, _ := evt.Payload["karmax_channel_id"].(string)
	message, _ := evt.Payload["message_id"].(string)
	in, ok := comms.InboundFromEvent(evt)
	if !ok || evt.Kind != bus.EventCommsMessage || channel == "" || message == "" ||
		evt.ID != comms.InboundEventID(channel, message) || !isOperatorTurn(evt, w.own) {
		return api.ErrOwnChatOnly
	}
	if gap := w.gap(); gap != "" {
		return fmt.Errorf("%w. Nobody can on this install: %s", api.ErrOwnChatOnly, gap)
	}
	if !in.From.Verified {
		return fmt.Errorf("%w. This message came over a channel that checks no signature, so anybody can have written it; set the channel's secret", api.ErrOwnChatOnly)
	}
	from, _ := evt.Payload["sender_jid"].(string)
	if in.Revision.Kind != comms.RevisionNew || in.Audience != comms.AudienceDM || strings.HasPrefix(in.Channel, "webhook:") || !w.account(in.Channel, cmp.Or(from, in.From.ID)) {
		return fmt.Errorf("%w, from an account of theirs that the channel itself vouches for", api.ErrOwnChatOnly)
	}
	return nil
}

// decide carries out what the operator answered in evt's turn, and says what
// was done.
func (w *workProposals) decide(ctx context.Context, evt bus.Event, id, decision, note string) (string, error) {
	if err := w.operatorSaid(evt); err != nil {
		return "", err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	p, err := w.st.GetProposal(id)
	if err != nil {
		return "", err
	}
	if p == nil {
		return "", errors.New("no such proposal")
	}
	if p.Status != "pending" {
		return "", fmt.Errorf("%w: %s", api.ErrAlreadyDecided, p.Status)
	}
	if decision == "reject" {
		if won, err := w.st.DecideProposalIfPending(id, "rejected", note, workDecidedBy); err != nil || !won {
			return "", errors.Join(err, notWon(won))
		}
		return "Nothing changes.", nil
	}
	c, err := changeOf(*p)
	if err != nil {
		return "", err
	}
	// The message has to answer the question: whatever runs in the same turn
	// could ask and approve otherwise.
	in, _ := comms.InboundFromEvent(evt)
	asked := time.UnixMilli(c.Asked)
	// Channels give a message's time in whole seconds.
	if !evt.Timestamp.After(asked) || in.At.Before(asked.Truncate(time.Second)) {
		return "", errors.New("the operator's message is older than this proposal, so it does not answer it; show it to them and wait for their next message")
	}
	own, about, err := answerIn(w.st, in.Text)
	if err != nil {
		return "", err
	}
	if about != "" && about != id {
		return "", errors.New("the operator's message replies to another approval, not to this one")
	}
	if !c.agrees(own) {
		return "", errors.New("the operator's message does not agree to this proposal by its code, which is in the message they got about it; wait for that answer")
	}
	if !w.now().Before(c.expires()) {
		w.lapse(*p)
		return "", errors.New("it lapsed after 24 hours without an answer; ask again")
	}
	if won, err := w.st.DecideProposalIfPending(id, "approved", note, workDecidedBy); err != nil || !won {
		return "", errors.Join(err, notWon(won))
	}
	return w.carryOut(ctx, *p, c)
}

func notWon(won bool) error {
	if won {
		return nil
	}
	return api.ErrAlreadyDecided
}

// carryOut does an approved change if things still are as they were shown.
// Doing it again changes nothing.
func (w *workProposals) carryOut(ctx context.Context, p store.StoredProposal, c workChange) (string, error) {
	did, err := w.apply(ctx, c)
	if ctx.Err() != nil {
		return "", ctx.Err() // still approved: tick goes on with it
	}
	status, result := "executed", did
	if err != nil {
		status, result = "failed", err.Error()
	}
	w.log.Info("work: the operator's change", zap.String("proposal", p.ID), zap.String("status", status), zap.String("result", result))
	return did, errors.Join(err, w.st.SetProposalResult(p.ID, status, result))
}

func (w *workProposals) apply(ctx context.Context, c workChange) (string, error) {
	changed := func(what string) error {
		return fmt.Errorf("%w: %s since the operator was asked; nothing was done, ask again", work.ErrState, what)
	}
	if c.Install != "" {
		switch now := shown(w.svc.Status().OtherInstall, 80); now {
		case "":
			return "This KARMAX keeps the record.", nil
		case c.Install:
		default:
			return "", changed("the record went to install " + now)
		}
		if err := w.svc.TakeInstall(ctx); err != nil {
			return "", err
		}
		return "This KARMAX keeps the record as soon as it reaches GitLoom, within a minute or so.", nil
	}
	if c.Dismiss != "" {
		it, err := w.svc.Get(ctx, c.Item)
		if err != nil {
			return "", err
		}
		if it.Status.Live() {
			if _, err := w.svc.Dismiss(ctx, c.Item, c.Severity, c.Dismiss); err != nil {
				return "", err
			}
		} else if it.Dismissed == nil {
			return fmt.Sprintf("%s was over already: it is %s.", c.Item, it.Status), nil
		}
		return fmt.Sprintf("%s is dropped. It comes back if it is seen in a week, or gets worse.", c.Item), nil
	}
	if c.Item != "" {
		it, err := w.svc.Get(ctx, c.Item)
		if err != nil {
			return "", err
		}
		if it.Owner.Kind != work.Operator {
			if it.Epoch != c.Epoch || ownerShown(it.Owner) != c.Owner {
				return "", changed("the item changed hands")
			}
			got, err := w.svc.Claim(ctx, work.Claim{Item: c.Item, By: work.Actor{Kind: work.Operator, Epoch: c.Epoch}})
			if err != nil {
				return "", err
			}
			if !got.Won {
				return "", changed("the item changed hands")
			}
			if err := w.desk.Took(ctx, got); err != nil {
				w.log.Error("the owner an item was taken from could not be told to stop", zap.String("item", c.Item), zap.Error(err))
			}
		}
		return fmt.Sprintf("%s is the operator's now; it was with %s before.", c.Item, c.Owner), nil
	}
	m, err := w.mapping(ctx, c.Ref)
	if err != nil {
		return "", err
	}
	if m.Boundary == c.To {
		return fmt.Sprintf("%s belongs to %s.", c.Ref, c.To), nil
	}
	if m.Boundary != c.From {
		return "", changed(c.Ref + " was given to " + m.Boundary)
	}
	got, err := w.svc.SetMapping(ctx, c.Ref, c.To)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s belongs to %s now; %d open items moved.", c.Ref, c.To, len(got.Items)), nil
}

func (w *workProposals) lapse(p store.StoredProposal) {
	if won, err := w.st.DecideProposalIfPending(p.ID, "failed", "", "nobody"); err != nil || !won {
		return
	}
	if err := w.st.SetProposalResult(p.ID, "failed", "lapsed after 24 hours without an answer"); err != nil {
		w.log.Warn("a lapsed proposal does not say so", zap.String("proposal", p.ID), zap.Error(err))
	}
}

// tick ends what nobody answered, and does what was approved just before the
// daemon stopped.
func (w *workProposals) tick(ctx context.Context) {
	w.mu.Lock()
	defer w.mu.Unlock()
	waiting, err := w.proposals("pending")
	for _, p := range waiting {
		if c, bad := changeOf(p); bad == nil && !w.now().Before(c.expires()) {
			w.lapse(p)
		}
	}
	approved, err2 := w.proposals("approved")
	for _, p := range approved {
		if c, bad := changeOf(p); bad == nil && p.DecidedBy == workDecidedBy {
			_, _ = w.carryOut(ctx, p, c) // logged, and kept on the proposal
		}
	}
	if err = errors.Join(err, err2); err != nil && ctx.Err() == nil {
		w.log.Warn("could not read the changes the operator was asked for", zap.Error(err))
	}
}
