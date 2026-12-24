package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/MelloB1989/karmax/internal/api"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/jevgate"
	"github.com/MelloB1989/karmax/internal/policy"
	"github.com/MelloB1989/karmax/internal/policy/attention"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

const (
	mirrorJevTimeout = 15 * time.Second
	mirrorBodyLimit  = 600
	// mirrorApprovalLimit is for the whole message of an approval, in bytes.
	mirrorApprovalLimit = 1500
)

// operatorMirror carries app notifications and approvals to the operator's
// WhatsApp DM, as far as the operating policy allows.
//
// Everything reaching here is already in the app. The mirror used to ask Jev
// whether each item was also "worth WhatsApp" and send whenever Jev could not
// answer, so a status line, a loop's digest and a quota notice all landed in
// the operator's personal chat. Now the policy decides: an approval reaches
// WhatsApp when it is on the hard floor, a notification when it is urgent, and
// nothing else does.
//
// It is also where a proposal raised for the operator meets the policy. Under
// "act, then report" a proposal that is not on the hard floor — a loop's
// suggested reply, say — needs no one's yes; it used to sit unseen in the
// app's inbox. approve carries it out through the operator's own approval
// path, and what it sends is reported after, like any turn's.
type operatorMirror struct {
	log  *zap.Logger
	send func(text string) error
	// ask sends an approval, as a notice: another one's words are mostly the
	// same, and it must not be taken for a repeat of it. Nil is send.
	ask    func(text string) error
	decide func(ctx context.Context, state any, q loopkit.Questions) (*loopkit.Decision, error)
	policy policy.Policy
	// approve decides a proposal as the policy (see installOperatorMirror).
	// Nil leaves every proposal to the operator.
	approve func(id, note string) error
	// attention routes an urgent notification by its level: now, at the end
	// of quiet hours, or in a digest. Nil sends every urgent one now.
	attention *attention.Engine
	// recordFloor keeps the classifier's verdict on a proposal, so a paired
	// phone can be allowed only what is recorded as off the hard floor. Nil
	// records nothing; an unknown verdict is never recorded (it stays
	// unknown, which a phone cannot approve).
	recordFloor func(id string, onFloor bool)

	// db keeps what the operator was shown of an approval. Nil keeps nothing.
	db     *store.Store
	asking sync.Mutex // one approval is shown again at a time

	mu       sync.Mutex
	inFlight map[string]int
}

func newOperatorMirror(log *zap.Logger, send func(string) error,
	decide func(context.Context, any, loopkit.Questions) (*loopkit.Decision, error), p policy.Policy) *operatorMirror {
	return &operatorMirror{log: log, send: send, decide: decide, policy: p, inFlight: map[string]int{}}
}

// Hook is the builtin mirror hook; it never blocks the caller.
func (m *operatorMirror) Hook(ev builtin.MirrorEvent) {
	go m.handle(ev)
}

func (m *operatorMirror) handle(ev builtin.MirrorEvent) {
	ctx, cancel := context.WithTimeout(context.Background(), mirrorJevTimeout)
	defer cancel()

	var worth bool
	if ev.Kind == builtin.MirrorApproval {
		waits := m.waitsForOperator(ctx, ev)
		if !waits && m.actOn(ev) {
			return // carried out (or already decided); its turn reports what it sent
		}
		if ev.Push != nil {
			ev.Push() // it waits in the app: the phone says so
		}
		// Off the floor it waits in the app only; WhatsApp is for the floor.
		worth = waits && m.policy.ToWhatsApp(policy.Approval)
	} else if m.attention != nil && !m.policy.ToWhatsApp(policy.Notification) {
		m.routeNotification(ctx, ev)
		return
	} else {
		worth = m.worthWhatsApp(ctx, ev)
	}
	if !worth {
		m.showed(ev, "", false, false, false)
		return
	}
	if ev.Kind != builtin.MirrorApproval {
		m.deliver(ev.Source, m.withoutCodes(mirrorText(ev), ""))
		return
	}
	how := byYes
	if m.db != nil {
		if open, err := shownLately(m.db, time.Now()); err != nil || slices.ContainsFunc(open, func(p store.StoredProposal) bool { return p.ID != ev.ProposalID }) {
			how = byQuote
		}
	}
	text, cut := approvalText(ev, mirrorApprovalLimit, how)
	if text = m.withoutCodes(text, ev.ProposalID); !m.deliver(ev.Source, text) {
		text = ""
	}
	m.showed(ev, text, !cut, cut, false)
}

const (
	// What the operator was shown of an approval, by its id: an approvalShown.
	approvalShownGroup = "approval-shown"
	approvalShownFor   = 365 * 24 * time.Hour
	// Which approval a message to the operator was, by its words.
	approvalMessageGroup = "approval-message"
	// inMindFor is how long after it was shown an approval can be what a plain
	// yes means.
	inMindFor = 24 * time.Hour
)

// approvalShown is what the operator was sent of an approval's text.
type approvalShown struct {
	Code  string      `json:"code"` // of the text
	Whole bool        `json:"whole"`
	Asked bool        `json:"asked"` // they were sent its code to answer by
	At    []time.Time `json:"at,omitempty"`
}

// inMind reports whether who wrote at at can have meant it.
func (s approvalShown) inMind(at time.Time) bool {
	return slices.ContainsFunc(s.At, func(t time.Time) bool { return !t.After(at) && t.After(at.Add(-inMindFor)) })
}

// shownOf is what the operator was shown of an approval. With no record of it,
// from before there was one or because it could not be kept, nothing says that
// they saw it, so it takes its code. It may have been sent when it was raised,
// though, unless it is off the hard floor: a plain yes can have been meant for
// it, and so is to nothing else.
func shownOf(db *store.Store, p store.StoredProposal) (approvalShown, error) {
	code := approvalCode(shownEvent(p))
	kept, found, err := db.KVGet(approvalShownGroup, p.ID)
	if err != nil {
		return approvalShown{}, err
	}
	var s approvalShown
	if !found {
		if p.Floor == store.FloorOff {
			return approvalShown{Code: code}, nil
		}
		return approvalShown{Code: code, At: []time.Time{p.CreatedAt}}, nil
	}
	if json.Unmarshal([]byte(kept), &s) != nil || s.Code != code {
		return approvalShown{Code: code}, nil
	}
	return s, nil
}

// shownLately are the approvals a message written at at can be about: shown to
// the operator within the day before it, and open then.
func shownLately(db *store.Store, at time.Time) ([]store.StoredProposal, error) {
	open, err := db.OpenProposals(at, byOperatorsChat, workDecidedBy)
	if err != nil {
		return nil, err
	}
	var lately []store.StoredProposal
	for _, p := range open {
		s, err := shownOf(db, p)
		if err != nil {
			return nil, err
		}
		if s.inMind(at) {
			lately = append(lately, p)
		}
	}
	return lately, nil
}

// showed keeps what the operator was sent of an approval, "" for nothing; again,
// that it is one they were asked about before.
func (m *operatorMirror) showed(ev builtin.MirrorEvent, text string, whole, asked, again bool) {
	if m.db == nil || ev.ProposalID == "" {
		return
	}
	now := approvalShown{Code: approvalCode(ev)}
	p, err := m.db.GetProposal(ev.ProposalID)
	if err == nil && p != nil && again {
		now, err = shownOf(m.db, *p)
	}
	if text != "" {
		now.Whole, now.Asked, now.At = now.Whole || whole, asked, append(now.At, time.Now())
	}
	if err == nil {
		var kept []byte
		if kept, err = json.Marshal(now); err == nil {
			err = m.db.KVSet(approvalShownGroup, ev.ProposalID, string(kept), approvalShownFor)
		}
	}
	if err != nil {
		m.log.Warn("could not keep what was shown of an approval; a yes to it will be asked for again by code", zap.String("proposal", ev.ProposalID), zap.Error(err))
	}
	if text == "" {
		return
	}
	if err := m.db.KVSet(approvalMessageGroup, wordsKey(text), ev.ProposalID, approvalShownFor); err != nil {
		m.log.Warn("could not keep which approval a message was; a reply that quotes it needs the code", zap.String("proposal", ev.ProposalID), zap.Error(err))
	}
}

// wordsKey stands for a text's words. The marks between them change on the way
// to a chat and back.
func wordsKey(text string) string {
	sum := sha256.Sum256([]byte(strings.Join(wordsOf(text), " ")))
	return hex.EncodeToString(sum[:16])
}

func wordsOf(text string) []string { return strings.FieldsFunc(strings.ToLower(text), notInWord) }

func notInWord(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }

// answerIn is what the operator wrote in a message, and the approval whose
// message it replies to, "" for none known. Quoted text is no answer. Nothing
// is own when it can't be told where the quote ends.
func answerIn(db *store.Store, text string) (own, about string, err error) {
	own, quoted, sure := comms.OwnWords(text)
	if quoted != "" {
		if about, _, err = db.KVGet(approvalMessageGroup, wordsKey(quoted)); err != nil {
			return "", "", err
		}
	}
	if !sure && about == "" {
		own = ""
	}
	return own, about, nil
}

// withoutCodes takes the answers to other approvals out of a text that is not
// the operator's own: one that asks them to write such an answer would have
// them approve what they are not reading about. The text comes back Plain: a
// code can be hidden from this, and still be read, by what cannot be seen.
func (m *operatorMirror) withoutCodes(text, of string) string {
	if text = comms.Plain(text); m.db == nil {
		return text
	}
	waiting, err := m.db.OpenProposals(time.Now())
	if err != nil {
		m.log.Warn("could not check a message for the codes of approvals", zap.Error(err))
	}
	codes := map[string]bool{}
	for _, p := range waiting {
		if p.ID != of {
			codes[strings.ToLower(answerCode(p))] = true
		}
	}
	var b strings.Builder
	for {
		from, to, found := codeSpan(text, codes)
		if !found {
			return b.String() + text
		}
		b.WriteString(text[:from] + "(removed)")
		text = text[to:]
	}
}

// answerCode is the code a yes to a stored approval has to name.
func answerCode(p store.StoredProposal) string {
	if p.Kind == api.WorkProposal {
		c, _ := changeOf(p)
		return c.Code
	}
	return approvalCode(shownEvent(p))
}

// listAtOnce is how many approvals one message lists.
const listAtOnce = 5

// askWhich lists the approvals shown lately, each with its code, for a yes that
// could be to any of them; first is the one it was taken for.
func (m *operatorMirror) askWhich(first store.StoredProposal, open []store.StoredProposal) error {
	rows := []store.StoredProposal{first}
	for _, p := range open {
		if p.ID != first.ID && p.Status == "pending" {
			rows = append(rows, p)
		}
	}
	var b strings.Builder
	b.WriteString("A yes alone could be to more than one approval, so nothing was approved. Answer with the line under the one you mean:")
	for _, p := range rows[:min(len(rows), listAtOnce)] {
		what := strings.TrimSpace(p.ProposedAction)
		if p.Kind == api.WorkProposal {
			c, _ := changeOf(p)
			what = c.change()
		}
		whole, what := strings.TrimSpace(comms.Plain(p.Title)), strings.Join(strings.Fields(comms.Plain(what)), " ")
		title, short := clipRunes(whole, 100), clipRunes(what, 200)
		b.WriteString("\n\n• " + m.withoutCodes(title+": "+short, ""))
		if title != whole || short != what || strings.TrimSpace(p.Summary) != "" {
			b.WriteString(" (more in the app)")
		}
		b.WriteString("\nyes " + answerCode(p))
	}
	if more := len(rows) - listAtOnce; more > 0 {
		fmt.Fprintf(&b, "\n\n%d more wait in the app.", more)
	}
	if !m.deliver("proposal:which", b.String()) {
		return errNotSent
	}
	return nil
}

var errNotSent = errors.New("it could not be sent to the operator's chat")

// askByCode shows the operator an approval again, asking for its code. Once:
// it does nothing when that was done.
func (m *operatorMirror) askByCode(p store.StoredProposal) error {
	m.asking.Lock()
	defer m.asking.Unlock()
	shown, err := shownOf(m.db, p)
	if err != nil || shown.Asked {
		return err
	}
	how := byCode
	if shown.Whole {
		how = byQuote // it is only long ago
	}
	ev := shownEvent(p)
	text, _ := approvalText(ev, mirrorApprovalLimit, how)
	if text = m.withoutCodes(text, p.ID); !m.deliver(ev.Source, text) {
		return errNotSent
	}
	m.showed(ev, text, false, true, true)
	return nil
}

// shownEvent is a stored approval as it was announced: what was found out about
// its floor came after that.
func shownEvent(p store.StoredProposal) builtin.MirrorEvent {
	p.Floor = p.NamedFloor()
	return builtin.ApprovalEvent(p, "")
}

// routeNotification gives an urgent notification its attention level and
// delivers it accordingly. One that is not urgent stays in the app, as it
// always did.
func (m *operatorMirror) routeNotification(ctx context.Context, ev builtin.MirrorEvent) {
	if !m.policy.ToWhatsApp(policy.Urgent) || !(ev.Critical || ev.Urgent || m.urgent(ctx, ev)) {
		return
	}
	it := notificationItem(ev, time.Now())
	it.Title, it.Body = m.withoutCodes(it.Title, ""), m.withoutCodes(it.Body, "")
	r := m.attention.Route(it)
	if !r.Page {
		return
	}
	if m.deliver(ev.Source, it.Body) {
		m.attention.Paged(it, r.Decision)
	} else {
		m.attention.Failed(it)
	}
}

// notificationItem is an app notification as an attention item: from its
// source ("app.notification:alert" is source app.notification, type alert),
// urgent by the mark that got it here, critical when its raiser said so.
// Two notices that share a title but say different things are different
// items: the thread and the digest line carry what distinguishes them.
func notificationItem(ev builtin.MirrorEvent, now time.Time) attention.Item {
	source, typ, _ := strings.Cut(ev.Source, ":")
	title := strings.TrimSpace(ev.Title)
	sum := sha256.Sum256([]byte(ev.Source + "\x00" + title + "\x00" + ev.Body))
	line := title
	if body := strings.Join(strings.Fields(ev.Body), " "); body != "" && body != title {
		if line == "" {
			line = body
		} else {
			line += " — " + body
		}
	}
	return attention.Item{
		// The same notice within the hour is the same item.
		ID:     fmt.Sprintf("notice:%x:%s", sum[:8], now.UTC().Truncate(time.Hour).Format("2006010215")),
		Source: source, Type: typ, Title: line, Body: mirrorText(ev),
		Subjects: map[string]string{"subject": title},
		Thread:   fmt.Sprintf("notice:%s:%x", ev.Source, sum[:8]),
		// Undated: a notice is news when it is raised, and has no deadline
		// of its own.
		SourceUrgent: true, Critical: ev.Critical, NeedsYou: true,
	}
}

// deliver sends text to the operator's WhatsApp, marked in flight so its
// echo is not mirrored back. It reports whether it went.
func (m *operatorMirror) deliver(source, text string) bool {
	send := m.send
	if m.ask != nil && strings.HasPrefix(source, "proposal:") {
		send = m.ask
	}
	if send == nil {
		return false
	}
	m.mu.Lock()
	m.inFlight[text]++
	m.mu.Unlock()
	err := send(text)
	if errors.Is(err, comms.ErrDuplicateSend) && strings.HasPrefix(source, "proposal:") {
		err = nil // word for word, so they have it
	}
	m.mu.Lock()
	if m.inFlight[text]--; m.inFlight[text] <= 0 {
		delete(m.inFlight, text)
	}
	m.mu.Unlock()
	if err != nil {
		m.log.Warn("could not mirror to the operator's WhatsApp", zap.String("source", source), zap.Error(err))
		return false
	}
	return true
}

// waitsForOperator applies the operating policy to a proposal: under "ask
// first" every one is the operator's to give; under "act, then report" only
// one on the hard floor is — named so by its raiser, or placed there by Jev.
func (m *operatorMirror) waitsForOperator(ctx context.Context, ev builtin.MirrorEvent) bool {
	if strings.TrimSpace(ev.Floor) != "" {
		return true // named by its raiser, and stored so
	}
	if !m.policy.ActFirst() {
		// Every approval is the operator's under "ask first"; it is
		// classified only when there is somewhere to record the verdict, so
		// a paired phone knows which ones it may approve.
		if m.recordFloor != nil {
			if on, known := m.classifyFloor(ctx, ev); known {
				m.recordFloor(ev.ProposalID, on)
			}
		}
		return true
	}
	on, known := m.classifyFloor(ctx, ev)
	if known && m.recordFloor != nil {
		m.recordFloor(ev.ProposalID, on)
	}
	return on || !known
}

// policyNote is recorded with a proposal the policy approved: why no one was
// asked.
func (m *operatorMirror) policyNote() string {
	return "not on the hard floor (" + strings.Join(m.policy.HardFloor(), "; ") +
		"), so under the operator's policy (act, then report) it needs no approval"
}

// actOn carries out a proposal that waits for no one, through the approval
// path the operator's own yes takes. It reports true when there is nothing
// left to do: carried out, or already decided by someone else. On false the
// proposal is still pending, and waits in the app like any other.
func (m *operatorMirror) actOn(ev builtin.MirrorEvent) bool {
	if m.approve == nil || strings.TrimSpace(ev.ProposalID) == "" {
		return false
	}
	err := m.approve(ev.ProposalID, m.policyNote())
	switch {
	case err == nil:
		m.log.Info("carried out a proposal off the hard floor, under act-then-report",
			zap.String("proposal", ev.ProposalID), zap.String("source", ev.Source))
		return true
	case errors.Is(err, api.ErrAlreadyDecided):
		return true
	}
	m.log.Warn("could not carry out a proposal off the hard floor; it waits in the app",
		zap.String("proposal", ev.ProposalID), zap.Error(err))
	return false
}

// worthWhatsApp applies the operating policy to a notification.
func (m *operatorMirror) worthWhatsApp(ctx context.Context, ev builtin.MirrorEvent) bool {
	if m.policy.ToWhatsApp(policy.Notification) {
		return true
	}
	if !m.policy.ToWhatsApp(policy.Urgent) {
		return false
	}
	return ev.Urgent || m.urgent(ctx, ev)
}

// offFloorBelow is how sure Jev must be that a proposal is NOT on the hard
// floor (its "on the floor" likelihood below this) for it to be carried out
// without the operator.
const offFloorBelow = 0.3

// floorClassifyLimit bounds what the classifier is shown. A proposal longer
// than this is not classified at all (unknown, so it waits and a phone
// cannot approve it) rather than judged on a part that may leave out what
// it actually does.
const floorClassifyLimit = 32 << 10

// classifyFloor asks whether an approval that did not name a floor rule — a
// loop's proposal — is on the hard floor, and reports whether that is known:
// not when there is no classifier, it failed, or the proposal is too long to
// show whole. Unknown is treated as on it: a missed hard-floor approval
// blocks work, where a spare one costs a message.
func (m *operatorMirror) classifyFloor(ctx context.Context, ev builtin.MirrorEvent) (on, known bool) {
	if m.decide == nil {
		return true, false
	}
	action, summary := ev.Action, ev.Summary
	if action == "" && summary == "" {
		action = ev.Body // a raiser that predates Action/Summary
	}
	if len(ev.Title)+len(action)+len(summary) > floorClassifyLimit {
		return true, false
	}
	state := map[string]any{
		"title":           ev.Title,
		"proposed_action": action,
		"detail":          summary,
		"raised_by":       ev.Source,
	}
	dec, err := m.decide(jevgate.For(ctx, jevgate.Approval, 0), state, loopkit.Questions{
		"floor": loopkit.Noul("An assistant acts for its operator without asking, except for these, which the operator always decides personally: "+
			strings.Join(m.policy.HardFloor(), "; ")+". Would approving this proposal let the assistant do one of them?").
			When("approving it deletes, pays for, or shares one of those things", "it is ordinary work: a message, a reply, a schedule, a change that can be undone"),
	})
	if err != nil || dec == nil {
		return true, false
	}
	// Off the floor means carried out without anyone's yes, so it takes a
	// clear no: an unsure answer leaves the proposal with the operator.
	return dec.Yes("floor", offFloorBelow), true
}

// urgencyLevels is the length of the urgency rubric below.
const urgencyLevels = 4

// urgent asks how soon the operator must see a notification. Unanswered means
// no: the item is in the app already, and noise in the operator's WhatsApp is
// the failure they named.
func (m *operatorMirror) urgent(ctx context.Context, ev builtin.MirrorEvent) bool {
	if m.decide == nil {
		return false
	}
	state := map[string]any{
		"title":  ev.Title,
		"body":   clip(ev.Body, mirrorBodyLimit),
		"source": ev.Source,
	}
	dec, err := m.decide(ctx, state, loopkit.Questions{
		"urgency": loopkit.Score("This notice is already in the operator's phone app. How soon must the operator see it?",
			"Never needs their attention; a record of routine activity",
			"Whenever they next open the app",
			"Within the hour",
			"Immediately: waiting causes harm, a missed deadline, or leaves them unable to reach their assistant"),
	})
	if err != nil || dec == nil {
		return false
	}
	score, _ := dec.Score("urgency")
	return score/float64(urgencyLevels-1) >= m.policy.Threshold()
}

// Notifier wraps the proactive WhatsApp-to-app push so the mirror's own sends are not echoed back.
func (m *operatorMirror) Notifier(push func(target, content string)) func(target, content string) {
	return func(target, content string) {
		m.mu.Lock()
		own := m.inFlight[content] > 0
		m.mu.Unlock()
		if own {
			return
		}
		push(target, content)
	}
}

func mirrorText(ev builtin.MirrorEvent) string {
	if ev.Kind == builtin.MirrorApproval {
		text, _ := approvalText(ev, mirrorApprovalLimit, byYes)
		return text
	}
	text := strings.TrimSpace(ev.Title)
	if body := strings.TrimSpace(clip(ev.Body, mirrorBodyLimit)); body != "" {
		text += "\n\n" + body
	}
	return text
}

// answerBy is how an approval is answered.
type answerBy int

const (
	byYes   answerBy = iota // nothing else waits
	byQuote                 // by a reply that quotes it, or its code
	byCode                  // by its code alone
)

const cutNote = "CUT: this is not all of it. The full text is in the app."

// approvalText asks the operator for an approval in at most limit bytes, and
// says whether anything was left out. What they need to answer it (what is
// asked, why, its id, how to say yes, that it is cut) comes first and has its
// room whatever the limit; the rest of the text is what gives way.
//
// Without all of the text in front of them a plain yes agrees to what they did
// not see, so a cut one asks for the code of the whole text whatever how is.
func approvalText(ev builtin.MirrorEvent, limit int, how answerBy) (text string, cut bool) {
	title, floor, body := strings.TrimSpace(ev.Title), clipRunes(strings.TrimSpace(ev.Floor), 120), strings.TrimSpace(ev.Body)
	keep := strings.TrimSpace(ev.Keep)
	if rest, ok := strings.CutPrefix(body, keep); ok {
		body = strings.TrimSpace(rest)
	}
	head := func(title string, cut bool) string {
		var b strings.Builder
		b.WriteString("Approval needed: " + title)
		if cut {
			b.WriteString("\n\n" + cutNote)
		}
		if keep != "" {
			b.WriteString("\n\n" + keep)
		}
		if floor != "" {
			b.WriteString("\n\nAsked because it is on your hard floor: " + floor + ".")
		}
		b.WriteString("\n\nProposal id: " + ev.ProposalID)
		switch {
		case keep != "": // it says how
		case cut:
			b.WriteString("\nRead it there. Then, to approve it, write exactly: yes " + approvalCode(ev))
		case how == byCode:
			b.WriteString("\nTo approve it, write exactly: yes " + approvalCode(ev))
		case how == byQuote:
			b.WriteString("\nTo approve it, reply to this message with yes, or write exactly: yes " + approvalCode(ev))
		default:
			b.WriteString("\nReply in this chat to approve or reject it.")
		}
		return b.String()
	}
	if whole := strings.TrimSpace(head(title, false) + "\n\n" + body); utf8.RuneCountInString(title) <= approvalTitleMost && len(whole) <= limit {
		return whole, false
	}
	if action := strings.TrimSpace(ev.Action); keep == "" && action != "" {
		// What would be done matters more than the talk around it.
		body = strings.TrimSpace(action + "\n\n" + strings.TrimSpace(ev.Summary))
	}
	text = head(clipRunes(title, approvalTitleMost), true)
	if room := limit - len(text) - len("\n\n…"); room > 0 && body != "" {
		text += "\n\n" + clip(body, room)
	}
	return text, true
}

const approvalTitleMost = 300 // letters

// approvalCode is what a yes to a proposal whose text was cut has to name. It is
// made of the whole text, so it stands for that text and no other.
func approvalCode(ev builtin.MirrorEvent) string {
	return codeOf(ev.ProposalID, ev.Title, ev.Summary, ev.Action)
}

const codeLength = 5

// codeOf is a short code for these texts, easy to read and to type.
func codeOf(parts ...string) string {
	const letters = "23456789ABCDEFGHJKLMNPQRSTUVWXYZ"
	h := sha256.New()
	for _, p := range parts {
		fmt.Fprintf(h, "%d:%s", len(p), p)
	}
	b := h.Sum(nil)[:codeLength]
	for i := range b {
		b[i] = letters[int(b[i])%len(letters)]
	}
	return string(b)
}

// clip cuts s to n bytes, and never inside a letter.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

// installOperatorMirror wires the mirror and re-registers the proactive notifier behind its guard.
func (rt *KarmaxRuntime) installOperatorMirror(s *store.Store, agentID string, send func(string) error) {
	m := newOperatorMirror(rt.log.Named("opmirror"), send, rt.decide, rt.policy)
	m.attention, m.db, m.ask = rt.attention, s, rt.reportOperator
	rt.mirror = m
	// A proposal the policy clears goes through the operator's own approval
	// path: decided once (whoever is first), carried out as a turn of the
	// agent, its outcome recorded on the proposal, its sends reported.
	if rt.api != nil {
		m.approve = func(id, note string) error { return rt.api.DecideProposal(id, "approve", note, api.ByPolicy) }
	}
	m.recordFloor = func(id string, onFloor bool) {
		if id == "" {
			return
		}
		verdict := store.FloorOff
		if onFloor {
			verdict = store.FloorClassified
		}
		if err := s.SetProposalFloor(id, verdict); err != nil {
			m.log.Warn("could not record a proposal's floor verdict", zap.String("proposal", id), zap.Error(err))
		}
	}
	builtin.SetMirrorHook(m.Hook)
	rt.comms.SetProactiveNotifier(m.Notifier(func(target, content string) {
		builtin.PushAppNotificationQuiet(s, agentID, "update", "Sent to "+target, clip(content, 240))
	}))
}
