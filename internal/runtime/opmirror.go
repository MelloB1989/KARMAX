package runtime

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/MelloB1989/karmax/internal/api"
	"github.com/MelloB1989/karmax/internal/approvalwords"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/jevgate"
	"github.com/MelloB1989/karmax/internal/policy"
	"github.com/MelloB1989/karmax/internal/policy/attention"
	"github.com/MelloB1989/karmax/internal/safety"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/MelloB1989/karmax/internal/withheld"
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
	// fleetAsks are the approvals that a fleetd has shown in the chat right now.
	fleetMu   sync.Mutex
	fleetAsks map[string]bool

	log  *zap.Logger
	send func(text string) error
	// post sends what is about an approval and returns the message's id. An
	// approval goes as a notice: another one's words are mostly the same, and it
	// must not be taken for a repeat of it. Nil is send.
	post   func(producer, text string) (id string, err error)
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
	// here holds the approvals this process has in hand: shown as they were
	// raised, being shown, or kept off the chat by the policy. What a start
	// or the look every nextWaitingEvery finds pending, recent and not here
	// is asked again.
	here map[string]bool
	// listedHere is set once this process sent a list of approvals.
	listedHere bool
	// now is the mirror's clock, for the waits after a failed send and the
	// count of messages in the last hour. Nil is time.Now.
	now func() time.Time
	// failedAt and failures are the chat's last failed send and how many
	// waits it has had since a send last went (see chatWaits).
	failedAt time.Time
	failures int
	// sentAt is when each message about approvals went in the last hour,
	// when there is no db to keep it in (sendsGroup).
	sentAt []time.Time
}

// askedInChat names every kind of approval the operator's chat is asked about
// as it is raised. Only these are asked again or listed by the looks, counted
// as old or dropped from the chat: any other kind (a how-to, a question to a
// role, a kind that is new) waits in the app until it is named here.
var askedInChat = map[string]bool{
	"": true, "message": true, "schedule": true, "purchase": true, "task": true, "other": true, // the propose tool's
	api.WorkProposal: true,
}

const (
	// chatWaits are the waits before the looks try the chat again after a
	// send to it failed, longer after each try that fails too. Any send that
	// goes ends them.
	chatWaitsMax = 60 * time.Minute
	// mostAnHour is how many messages about approvals the chat gets in an
	// hour at most, from every path and every process.
	mostAnHour = 10
	// sendsGroup holds one of mostAnHour slots for an hour for each message
	// about approvals that went, or may have.
	sendsGroup = "approval-sends"
)

// sendShare is a share of what may be sent about approvals in an hour: one slot
// of group for each message.
type sendShare struct {
	group string
	most  int
}

// sendFrom is what a message about an approval is counted in: a slot in every
// share, and the message goes only with all of them.
type sendFrom struct {
	shares []sendShare
	// apart is that these are not the mirror's own messages: one that fails
	// starts no wait of the looks, and voids no code.
	apart bool
}

var ofTheChat = sendFrom{shares: []sendShare{{sendsGroup, mostAnHour}}}

var (
	errNoRoom   = errors.New("the most messages of the hour were sent")
	errDidNotGo = errors.New("it was not sent")
)

var chatWaits = []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute, 15 * time.Minute, chatWaitsMax}

func (m *operatorMirror) clock() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}

// went notes a send to the chat that went, or may have: the waits end.
func (m *operatorMirror) went() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failures = 0
}

// failed notes a send to the chat that did not go: the next wait starts,
// unless one runs already.
func (m *operatorMirror) failed() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.waitingLocked() {
		return
	}
	m.failures++
	m.failedAt = m.clock()
}

// chatWaiting reports a wait after a failed send that has not run out: the
// looks leave the chat alone until it has.
func (m *operatorMirror) chatWaiting() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.waitingLocked()
}

func (m *operatorMirror) waitingLocked() bool {
	if m.failures == 0 {
		return false
	}
	return m.clock().Before(m.failedAt.Add(chatWaits[min(m.failures, len(chatWaits))-1]))
}

// roomFor reports whether n more messages about approvals keep the last hour
// within mostAnHour.
func (m *operatorMirror) roomFor(n int) bool {
	if m.db != nil {
		until, err := m.freeAt(n, ofTheChat)
		return err == nil && until.IsZero()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	hourAgo := m.clock().Add(-time.Hour)
	m.sentAt = slices.DeleteFunc(m.sentAt, func(at time.Time) bool { return !at.After(hourAgo) })
	return len(m.sentAt)+n <= mostAnHour
}

// freeAt is when n more messages have room in every share of from, zero for now.
func (m *operatorMirror) freeAt(n int, from sendFrom) (until time.Time, err error) {
	for _, share := range from.shares {
		taken, err := m.db.KVList(share.group)
		if err != nil {
			return until, err
		}
		taken = m.dropFarSlots(taken)
		over := len(taken) + min(n, share.most) - share.most
		if over <= 0 {
			continue
		}
		slices.SortFunc(taken, func(a, b store.KVEntry) int { return slotEnd(a).Compare(slotEnd(b)) })
		if at := slotEnd(taken[over-1]); at.After(until) {
			until = at
		}
	}
	return until, nil
}

func slotEnd(e store.KVEntry) time.Time {
	if e.ExpiresAt == nil {
		return time.Now().Add(time.Hour)
	}
	return *e.ExpiresAt
}

// dropFarSlots frees the slots that end more than an hour from now, as kept
// while the clock was ahead: a slot is for an hour, and one set right must
// not keep the chat quiet for longer. It gives back the rest.
func (m *operatorMirror) dropFarSlots(taken []store.KVEntry) []store.KVEntry {
	latest := time.Now().Add(time.Hour + time.Minute) // the store keeps ends to the second
	return slices.DeleteFunc(taken, func(e store.KVEntry) bool {
		if e.ExpiresAt == nil || !e.ExpiresAt.After(latest) {
			return false
		}
		var held struct{ Claim string }
		if json.Unmarshal([]byte(e.Value), &held) == nil {
			_, _ = m.db.KVDeleteIf(e.Group, e.Key, held.Claim)
		}
		return true
	})
}

// takeSlot holds one of the hour's mostAnHour messages about approvals for a
// send; free gives it back when the send did not go.
func (m *operatorMirror) takeSlot() (free func(), ok bool) {
	if m.db == nil {
		if !m.roomFor(1) {
			return nil, false
		}
		m.mu.Lock()
		m.sentAt = append(m.sentAt, m.clock())
		at := len(m.sentAt) - 1
		m.mu.Unlock()
		return func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if at < len(m.sentAt) {
				m.sentAt = slices.Delete(m.sentAt, at, at+1)
			}
		}, true
	}
	return m.takeSlotOf(ofTheChat.shares[0])
}

func (m *operatorMirror) takeSlotOf(share sendShare) (free func(), ok bool) {
	if taken, err := m.db.KVList(share.group); err == nil {
		m.dropFarSlots(taken)
	}
	claim := uuid.NewString()
	held := fmt.Sprintf(`{"Claim":%q}`, claim) // as KVDeleteIf reads it
	for i := range share.most {
		key := fmt.Sprint("slot:", i)
		if won, _, err := m.db.KVClaim(share.group, key, held, time.Hour); err == nil && won {
			return func() { _, _ = m.db.KVDeleteIf(share.group, key, claim) }, true
		}
	}
	return nil, false
}

// takeSlots is takeSlot in every share of from, or in none.
func (m *operatorMirror) takeSlots(from sendFrom) (free func(), ok bool) {
	if m.db == nil {
		return m.takeSlot() // nothing but the chat's own share is kept without a db
	}
	var held []func()
	free = func() {
		for _, f := range held {
			f()
		}
	}
	for _, share := range from.shares {
		f, ok := m.takeSlotOf(share)
		if !ok {
			free()
			return nil, false
		}
		held = append(held, f)
	}
	return free, true
}

func newOperatorMirror(log *zap.Logger, send func(string) error,
	decide func(context.Context, any, loopkit.Questions) (*loopkit.Decision, error), p policy.Policy) *operatorMirror {
	return &operatorMirror{log: log, send: send, decide: decide, policy: p, inFlight: map[string]int{}, here: map[string]bool{}}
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
		m.inHand(ev.ProposalID, true)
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
		m.showed(ev, sentApproval{}, false, false)
		return
	}
	if ev.Kind != builtin.MirrorApproval {
		m.deliver(ev.Source, comms.Plain(mirrorText(ev)))
		return
	}
	if !m.showApproval(ev, "") {
		m.inHand(ev.ProposalID, false) // asked again once the chat works
		return
	}
	if m.db != nil { // not asked again within the day, a start or not
		_ = m.db.KVSet(startShownGroup, "asked:"+ev.ProposalID, "1", askedOnce)
		// The mark holds it from here: once it ends, a look asks again what
		// still waits, such as a send that timed out and never arrived.
		m.inHand(ev.ProposalID, false)
	}
}

// inHand marks the approval id as in this process's hand, or not.
func (m *operatorMirror) inHand(id string, yes bool) {
	if id == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.here == nil {
		m.here = map[string]bool{}
	}
	if yes {
		m.here[id] = true
	} else {
		delete(m.here, id)
	}
}

// isInHand reports the approval id in this process's hand.
func (m *operatorMirror) isInHand(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.here[id]
}

// showApproval sends the operator an approval, with why under it when an answer
// to it was not accepted. It reports whether it went.
func (m *operatorMirror) showApproval(ev builtin.MirrorEvent, why string) bool {
	return m.showFrom(ofTheChat, ev, why) == nil
}

// showFrom is showApproval counted in from. It returns errNoRoom when that has
// no room for it, errDidNotGo when it did not go.
func (m *operatorMirror) showFrom(from sendFrom, ev builtin.MirrorEvent, why string) error {
	ev.Title = m.named(ev.Title)
	how := byCode
	if why == "" && m.plainYesWillDo(ev) { // a refused plain yes is shown its code
		how = byYes
	}
	if why != "" {
		why = "Not approved yet: " + why + ".\n\n"
	}
	limit := mirrorApprovalLimit - len(why)
	if approvalwords.Odd(ev.Title + "\n" + ev.Summary + "\n" + ev.Action) {
		how = byChange
	}
	text, cut := approvalText(ev, limit, how)
	if cut && how != byChange {
		return m.showLong(from, ev, why)
	}
	text = m.clean(why+text, ev.ProposalID)
	if !cut && how != byChange && !verbatim(ev, approvalCodes.Mask(text)) {
		how = byChange
		text, _ = approvalText(ev, limit, how)
		text = m.clean(why+text, ev.ProposalID)
	}
	approvalCodes.asks(ev.ProposalID, text)
	sent := sentApproval{At: time.Now(), Text: textKey(approvalCodes.Mask(text))}
	id, err := m.deliverFrom(from, comms.ProducerNotice, ev.Source, text)
	approvalCodes.sentAs(id)
	if sent.ID = id; err != nil {
		sent = sentApproval{}
	} else if how != byYes {
		approvalCodes.stands(ev.ProposalID)
	}
	m.showed(ev, sent, !cut && how != byChange, cut || how != byYes)
	return err
}

// longParts is how many messages a request too long for one may take. Its code
// stands only at the end of the last, and only once all of them went.
const longParts = 3

// showLong shows a request too long for one message whole, in up to longParts
// messages with its code at the end of the last. One longer than that, or one
// that cannot be shown word for word, has no code in the chat: it is answered
// in the app, where the whole text stands above the button. A code must not
// stand for what the operator was not shown.
func (m *operatorMirror) showLong(from sendFrom, ev builtin.MirrorEvent, why string) error {
	full, cut := approvalText(ev, math.MaxInt32, byCode)
	full = m.clean(why+full, ev.ProposalID)
	var parts []string
	if !cut && verbatim(ev, approvalCodes.Mask(full)) {
		parts = inParts(full, mirrorApprovalLimit, longParts)
	}
	if parts == nil {
		text, _ := approvalText(ev, mirrorApprovalLimit-len(why), byApp)
		text = m.clean(why+text, ev.ProposalID)
		id, err := m.deliverFrom(from, comms.ProducerNotice, ev.Source, text)
		approvalCodes.sentAs(id)
		if err == nil {
			m.showed(ev, sentApproval{At: time.Now(), ID: id, Text: textKey(approvalCodes.Mask(text)), App: true}, false, false)
		}
		return err
	}
	if !m.roomIn(from, len(parts)) {
		return errNoRoom // all of it in the next hour, or none
	}
	last := parts[len(parts)-1]
	approvalCodes.asks(ev.ProposalID, last)
	sent := sentApproval{At: time.Now()}
	for i, part := range parts {
		id, err := m.deliverFrom(from, comms.ProducerNotice, ev.Source, part)
		approvalCodes.sentAs(id)
		if err != nil {
			// A code stands for all of it or for nothing. One that did not go
			// from elsewhere stands under nothing yet, or under what the chat
			// was shown itself.
			if !from.apart {
				approvalCodes.void(ev.ProposalID)
			}
			return err
		}
		if i < len(parts)-1 {
			sent.Parts = append(sent.Parts, textKey(part))
			continue
		}
		sent.ID, sent.Text = id, textKey(approvalCodes.Mask(part))
	}
	approvalCodes.stands(ev.ProposalID)
	m.showed(ev, sent, false, true)
	return nil
}

// roomIn is roomFor in every share of from.
func (m *operatorMirror) roomIn(from sendFrom, n int) bool {
	if m.db == nil {
		return m.roomFor(n)
	}
	until, err := m.freeAt(n, from)
	return err == nil && until.IsZero()
}

// inParts is text in at most most messages of at most limit bytes each, cut
// between paragraphs, lines or words and numbered; nil when it does not fit.
// The last line, which names the code, is never cut from the last part.
func inParts(text string, limit, most int) []string {
	if len(text) <= limit {
		return []string{text}
	}
	body, lastLine := text, ""
	if i := strings.LastIndex(text, "\n\n"); i >= 0 {
		body, lastLine = text[:i], text[i:]
	}
	const mark = "(9/9)\n\n"
	room := limit - len(mark)
	var parts []string
	for rest := body; rest != ""; {
		if len(parts) == most {
			return nil
		}
		if len(rest)+len(lastLine) <= room {
			parts, rest = append(parts, rest+lastLine), ""
			lastLine = ""
			break
		}
		at := min(room, len(rest))
		cutAt := -1
		for _, sep := range []string{"\n\n", "\n", " "} {
			if i := strings.LastIndex(rest[:at], sep); i > room/2 {
				cutAt = i
				break
			}
		}
		if cutAt < 0 {
			for cutAt = at; cutAt > 0 && cutAt < len(rest) && !utf8.RuneStart(rest[cutAt]); cutAt-- {
			}
			if cutAt == 0 {
				return nil
			}
		}
		parts, rest = append(parts, rest[:cutAt]), strings.TrimLeft(rest[cutAt:], " \n")
	}
	if lastLine != "" {
		if len(parts) == most {
			return nil
		}
		parts = append(parts, strings.TrimLeft(lastLine, "\n"))
	}
	for i := range parts {
		parts[i] = fmt.Sprintf("(%d/%d)\n\n", i+1, len(parts)) + parts[i]
	}
	return parts
}

// plainYesWillDo reports an approval that is known to be off the hard floor. For
// any other a chat has to say that a yes was not forwarded, and none does so
// far, so its code is asked for at once.
func (m *operatorMirror) plainYesWillDo(ev builtin.MirrorEvent) bool {
	if m.db == nil || ev.Floor != "" {
		return false
	}
	p, err := m.db.GetProposal(ev.ProposalID)
	return err == nil && p != nil && p.Floor == store.FloorOff
}

// clean is a text about an approval as it may leave for a chat: as it is read,
// and with no password in it. A code of another approval in it is masked as it
// is sent (withheld.Out).
func (m *operatorMirror) clean(text, _ string) string {
	return approvalwords.Clean(text)
}

// verbatim reports whether text has every word of an approval byte for byte.
func verbatim(ev builtin.MirrorEvent, text string) bool {
	parts := []string{ev.Title, ev.Summary, ev.Action}
	if keep := strings.TrimSpace(ev.Keep); keep != "" {
		parts = []string{ev.Title, keep, strings.TrimPrefix(strings.TrimSpace(ev.Body), keep)}
	}
	return approvalwords.Verbatim(text, parts...)
}

const (
	// What the operator was shown of an approval, by its id: an approvalShown.
	approvalShownGroup = "approval-shown"
	approvalShownFor   = 365 * 24 * time.Hour
)

// approvalShown is what the operator was sent of an approval's text.
type approvalShown struct {
	Hash  string         `json:"hash"`  // of the text, exactly
	Whole bool           `json:"whole"` // all of it, byte for byte, was in one message
	Asked bool           `json:"asked"` // they were sent its code to answer by
	Sent  []sentApproval `json:"sent,omitempty"`
	// unrecorded is that nothing was kept about this text: it may have been
	// sent by a version that kept nothing, or something else.
	unrecorded bool
}

// sentApproval is one message that showed an approval.
type sentApproval struct {
	At   time.Time `json:"at"`
	ID   string    `json:"id,omitempty"` // on the channel
	Text string    `json:"text"`         // a textKey
	// Parts are the textKeys of the messages before this one that showed the
	// rest of a request too long for one; its code stands only while all are
	// as they went.
	Parts []string `json:"parts,omitempty"`
	// App is a request with no code in the chat, answered in the app alone.
	App bool `json:"app,omitempty"`
}

func textKey(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:16])
}

// repliedTo reports whether a message with this reply id replies to it. KARMAX
// writes an id as whatsapp:<chat>/<id>.
func (s approvalShown) repliedTo(id string) bool {
	return slices.ContainsFunc(s.Sent, func(m sentApproval) bool { return m.ID != "" && strings.HasSuffix("/"+id, "/"+m.ID) })
}

// shownOf is what the operator was shown of an approval as its text is now. With
// no record of it nothing says that they saw it, so it takes its code; and so
// does one that says something else than when it was raised.
func shownOf(db *store.Store, p store.StoredProposal) (approvalShown, error) {
	none := approvalShown{Hash: p.Hash(), unrecorded: true}
	kept, found, err := db.KVGet(approvalShownGroup, p.ID)
	if err != nil || !found {
		return none, err
	}
	var s approvalShown
	if json.Unmarshal([]byte(kept), &s) != nil || s.Hash != none.Hash {
		return none, nil
	}
	s.Whole = s.Whole && (p.RaisedHash == "" || p.RaisedHash == s.Hash)
	return s, nil
}

// showed keeps what the operator was sent of an approval; the zero sent is
// nothing.
func (m *operatorMirror) showed(ev builtin.MirrorEvent, sent sentApproval, whole, asked bool) {
	if m.db == nil || ev.ProposalID == "" {
		return
	}
	p := store.StoredProposal{ID: ev.ProposalID, Title: ev.Title, Summary: ev.Summary, ProposedAction: ev.Action}
	now, err := shownOf(m.db, p)
	if err == nil {
		if sent.Text != "" {
			now.Whole, now.Asked, now.Sent = now.Whole || whole, now.Asked || asked, append(now.Sent, sent)
		}
		var kept []byte
		if kept, err = json.Marshal(now); err == nil {
			err = m.db.KVSet(approvalShownGroup, ev.ProposalID, string(kept), approvalShownFor)
		}
	}
	if err != nil {
		m.log.Warn("could not keep what was shown of an approval; a yes to it will be asked for again by code", zap.String("proposal", ev.ProposalID), zap.Error(err))
	}
}

func wordsOf(text string) []string { return strings.FieldsFunc(strings.ToLower(text), notInWord) }

func notInWord(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }

// answerCode is the code a yes to a stored approval has to name.
func answerCode(p store.StoredProposal) string {
	return approvalCodes.codeFor(p, time.Now())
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
	if !m.showApproval(shownEvent(p), "") {
		return errNotSent
	}
	return nil
}

// refused tells the operator why their answer to an approval was not taken, and
// what to write instead: word (yes or no) and its code. One they were never
// asked for by its code is shown again whole.
func (m *operatorMirror) refused(p store.StoredProposal, word, why string) error {
	m.asking.Lock()
	defer m.asking.Unlock()
	if now, err := m.db.GetProposal(p.ID); err == nil && now != nil {
		p = *now
	}
	open := p.Status == "pending"
	// A code stands only under the whole request: a yes not taken is answered
	// with the request again, why above it and its code under it.
	if open && word == "yes" {
		if !m.showApproval(shownEvent(p), why) {
			return errNotSent
		}
		return nil
	}
	text := "Not approved: "
	switch {
	case !open:
		text = "Not done: "
	case word == "no":
		text = "Not rejected: "
	}
	text += fmt.Sprintf("%q. ", clipRunes(p.Title, 100)) + strings.ToUpper(why[:1]) + why[1:] + "."
	switch {
	case !open:
	case word == "no":
		text += "\nReply: no " + answerCode(p)
	}
	return m.tell(p, text)
}

const (
	// startShownGroup holds what was asked again after a start, and when.
	startShownGroup = "approval-start"
	// startWait is how long a start gives the operator's chat to come up.
	startWait = 20 * time.Second
	// askedWithin is how recent an approval must be for a start to ask it
	// again; an older one waits in the app.
	askedWithin = 48 * time.Hour
	// askedOnce is how long one asked again after a start is not asked again,
	// over any number of starts.
	askedOnce = 24 * time.Hour
	// oldToldKey is set once in the life of a database, when the operator is
	// told that older questions wait in the app.
	oldToldKey = "old-told"
)

// askedRecently reports an approval raised within askedWithin: one a start
// asks again, and one a plain yes may be to.
func askedRecently(p store.StoredProposal) bool { return time.Since(p.CreatedAt) <= askedWithin }

// showAgainAfterStart asks once more, with new codes, what was asked in the
// last two days and not asked again in the last day: the codes this process
// gives die with it. One is shown whole. Of several, a list without codes says
// how many, then the oldest is shown whole with its code, and each next one
// once the one before is decided, or when the operator asks for it by its
// number. Older ones wait in the app, and the operator is told so once.
func (m *operatorMirror) showAgainAfterStart(ctx context.Context) {
	if m.db == nil {
		return
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(startWait):
	}
	// It looks again every nextWaitingEvery for as long as the process runs:
	// a recent approval that could not be sent, or that came while another
	// waits for its answer, is shown once the chat works.
	for {
		m.showWaiting()
		select {
		case <-ctx.Done():
			return
		case <-time.After(nextWaitingEvery):
		}
	}
}

const (
	// startListKey holds the ids of the list sent after a start, in its order.
	startListKey = "list"
	// startListCurrent holds the one of them shown whole last.
	startListCurrent = "current"
	// nextWaitingEvery is how often it is looked whether the one shown was
	// decided, so that the next is shown.
	nextWaitingEvery = 20 * time.Second
	// startListLines is how many of the list are named in its message.
	startListLines = 30
	// startListFor is how long the list's numbers stand.
	startListFor = 7 * 24 * time.Hour
)

// showWaiting asks again what is due: pending, recent, not in this process's
// hand, and neither asked again nor listed within askedOnce. One is shown
// whole at once, whatever else waits; several are named in a list at once,
// numbered on from the list before while any of that one still waits. Then
// the list goes on. It reports whether anything is left to show: one of the
// list still waits, or what was due could not be sent.
func (m *operatorMirror) showWaiting() bool {
	if m.chatWaiting() {
		return true // tried again once the wait has run out
	}
	waiting, err := m.db.ListProposals("pending", 10000)
	if err != nil {
		return true // looked at again
	}
	slices.Reverse(waiting) // oldest first
	var due []store.StoredProposal
	old := 0
	for _, p := range waiting {
		switch {
		case !askedInChat[p.Kind]:
		case !askedRecently(p):
			old++
		case !m.isInHand(p.ID) && !m.askedAgain(p.ID) && !m.listed(p.ID):
			due = append(due, p)
		}
	}
	m.tellOld(old)
	unsent := false
	switch len(due) {
	case 0:
	case 1:
		m.asking.Lock()
		unsent = !m.askAgain(due[0]) && !m.askedAgain(due[0].ID)
		m.asking.Unlock()
	default:
		unsent = !m.listDue(due)
	}
	return m.showNextWaiting() || unsent
}

// listDue names due in a list without codes, and keeps them on the list sent
// after a start, after the ones of it that still wait. Each is claimed, so
// that two processes never list the same one. It reports whether the list
// went, or there was nothing left to list.
func (m *operatorMirror) listDue(due []store.StoredProposal) bool {
	m.asking.Lock()
	defer m.asking.Unlock()
	var mine []store.StoredProposal
	for _, p := range due {
		if now, err := m.db.GetProposal(p.ID); err != nil || now == nil || now.Status != "pending" {
			continue // decided since the look
		}
		if won, _, err := m.db.KVClaim(startShownGroup, "listed:"+p.ID, "1", askedOnce); err == nil && won {
			mine = append(mine, p)
		}
	}
	if len(mine) == 0 {
		return true
	}
	ids := m.startList()
	goesOn := slices.ContainsFunc(ids, func(id string) bool {
		p, err := m.db.GetProposal(id)
		return err == nil && p != nil && p.Status == "pending" && askedRecently(*p)
	})
	if !goesOn {
		ids = nil
	}
	at := make([]int, len(mine)) // the number of each on the list
	for i, p := range mine {
		if at[i] = slices.Index(ids, p.ID); at[i] < 0 {
			at[i], ids = len(ids), append(ids, p.ID)
		}
	}
	var b strings.Builder
	if !m.listedHere {
		b.WriteString("KARMAX restarted, and the codes it gave before are void. ")
	}
	fmt.Fprintf(&b, "%d approvals wait for your answer (asked in the last two days). Each is shown again whole with a new code, oldest first, the next once you have answered the one before. To see one now, ask for it by its number:\n", len(mine))
	for i, line := range m.listLines(mine) {
		if i < startListLines {
			fmt.Fprintf(&b, "\n%d. %s", at[i]+1, line)
		}
	}
	if len(mine) > startListLines {
		fmt.Fprintf(&b, "\n… and %d more, numbers %d to %d.", len(mine)-startListLines, at[startListLines]+1, at[len(mine)-1]+1)
	}
	if !m.deliver("proposal:list", m.clean(b.String(), "")) {
		for _, p := range mine {
			_ = m.db.KVDelete(startShownGroup, "listed:"+p.ID)
		}
		m.log.Warn("could not list the approvals that wait; they are listed again once the chat works")
		return false
	}
	m.listedHere = true
	// The one shown whole before goes on only if this process showed it: the
	// code of one shown before a start is void.
	if cur, ok, err := m.db.KVGet(startShownGroup, startListCurrent); err == nil && ok && (!goesOn || !m.isInHand(cur)) {
		_ = m.db.KVDelete(startShownGroup, startListCurrent)
	}
	for _, p := range mine {
		m.inHand(p.ID, true)
	}
	list, _ := json.Marshal(ids)
	_ = m.db.KVSet(startShownGroup, startListKey, string(list), startListFor)
	return true
}

// askedAgain reports p asked again after a start within the last askedOnce.
func (m *operatorMirror) askedAgain(id string) bool {
	_, ok, err := m.db.KVGet(startShownGroup, "asked:"+id)
	return err != nil || ok
}

// listed reports p named on a start's list within the last askedOnce: it is
// shown whole when its turn on that list comes, not asked as new.
func (m *operatorMirror) listed(id string) bool {
	_, ok, err := m.db.KVGet(startShownGroup, "listed:"+id)
	return err != nil || ok
}

// askAgain shows p whole with a new code, unless it was asked again within
// askedOnce, by this process or another; it reports whether it is shown now.
// The caller holds m.asking.
func (m *operatorMirror) askAgain(p store.StoredProposal) bool {
	key := "asked:" + p.ID
	if won, _, err := m.db.KVClaim(startShownGroup, key, "1", askedOnce); err != nil || !won {
		return false
	}
	// Decided since the look: the claim stands, so no other look asks it. A
	// decision after this read finds the message, as one after any other.
	if now, err := m.db.GetProposal(p.ID); err != nil || now == nil || now.Status != "pending" {
		return false
	}
	if !m.showApproval(shownEvent(p), "") {
		_ = m.db.KVDelete(startShownGroup, key)
		m.log.Warn("could not ask again after a start; an answer shows its own again", zap.String("proposal", p.ID))
		return false
	}
	m.inHand(p.ID, true)
	return true
}

// tellOld tells the operator, once in the life of the database, that older
// questions wait in the app, and how to close them. It keeps when they were
// old by: what that line counted is all "drop the old questions" closes.
func (m *operatorMirror) tellOld(n int) {
	if n == 0 {
		return
	}
	oldBy := time.Now().Add(-askedWithin).UTC().Format(time.RFC3339Nano)
	if won, _, err := m.db.KVClaim(startShownGroup, oldToldKey, oldBy, 0); err != nil || !won {
		return
	}
	what := fmt.Sprintf("%d older questions are in the app", n)
	if n == 1 {
		what = "1 older question is in the app"
	}
	if !m.deliver("proposal:old", what+`; say "drop the old questions" to close them.`) {
		_ = m.db.KVDelete(startShownGroup, oldToldKey)
	}
}

// dropOldWords is what the operator writes to close the old questions.
var dropOldWords = regexp.MustCompile(`(?i)^\W*drop\s+the\s+old\s+questions\W*$`)

// dropOld closes, when the operator's message says so in their own words,
// every waiting approval that was old (raised before askedWithin) when they
// wrote it, and was old when the one line about old questions was sent. It is
// expired: neither approved nor rejected. It tells them how many, and reports
// it. A forwarded message, or one whose quote has no sure end, closes nothing,
// as it answers no approval.
func (m *operatorMirror) dropOld(msg operatorAnswer) int {
	if m.db == nil || (msg.forwarded != nil && *msg.forwarded) {
		return 0
	}
	own, _, sure := comms.OwnWords(msg.text)
	if !sure || !dropOldWords.MatchString(strings.TrimSpace(own)) {
		return 0
	}
	oldBy := cmp.Or(msg.written, time.Now()).Add(-askedWithin)
	if v, ok, err := m.db.KVGet(startShownGroup, oldToldKey); err == nil && ok {
		if told, err := time.Parse(time.RFC3339Nano, v); err == nil && told.Before(oldBy) {
			oldBy = told
		}
	}
	waiting, err := m.db.ListProposals("pending", 10000)
	if err != nil {
		return 0
	}
	n := 0
	for _, p := range waiting {
		if p.CreatedAt.After(oldBy) || !askedInChat[p.Kind] {
			continue
		}
		if won, err := m.db.DecideProposalIfPending(p.ID, "expired", "closed unanswered: the operator dropped the old questions", "operator"); err == nil && won {
			n++
		}
	}
	text := fmt.Sprintf("Closed %d old questions; they are marked expired, neither approved nor rejected.", n)
	if n == 1 {
		text = "Closed 1 old question; it is marked expired, neither approved nor rejected."
	}
	m.deliver("proposal:old", text)
	return n
}

// startList is the list sent after a start, "" ids when there is none.
func (m *operatorMirror) startList() []string {
	v, ok, err := m.db.KVGet(startShownGroup, startListKey)
	var ids []string
	if err == nil && ok {
		_ = json.Unmarshal([]byte(v), &ids)
	}
	return ids
}

// showNextWaiting shows the oldest of the list sent after a start that still
// waits, once the one shown before it is decided. It reports whether any of
// the list still waits.
func (m *operatorMirror) showNextWaiting() bool {
	m.asking.Lock()
	defer m.asking.Unlock()
	if cur, ok, err := m.db.KVGet(startShownGroup, startListCurrent); err == nil && ok {
		if p, err := m.db.GetProposal(cur); err == nil && p != nil && p.Status == "pending" && askedRecently(*p) {
			return true
		}
	}
	for _, id := range m.startList() {
		p, err := m.db.GetProposal(id)
		if err != nil || p == nil || p.Status != "pending" || !askedRecently(*p) {
			continue
		}
		if !m.askAgain(*p) {
			if !m.askedAgain(id) {
				return true // not sent: tried again at the next look
			}
			continue // asked again within the day already
		}
		_ = m.db.KVSet(startShownGroup, startListCurrent, id, startListFor)
		return true
	}
	return false
}

// showNumber shows the operator, whole with its code, the approval of that
// number on the list sent after a start.
func (m *operatorMirror) showNumber(n int) error {
	ids := m.startList()
	if n < 1 || n > len(ids) {
		return fmt.Errorf("there is no number %d on the list", n)
	}
	m.asking.Lock()
	defer m.asking.Unlock()
	p, err := m.db.GetProposal(ids[n-1])
	if err != nil || p == nil {
		return fmt.Errorf("number %d is gone", n)
	}
	if p.Status != "pending" {
		return fmt.Errorf("number %d is %s already", n, p.Status)
	}
	if !m.showApproval(shownEvent(*p), "") {
		return errNotSent
	}
	return nil
}

// listLines are the titles of ps, one line each, marked where letters look
// alike; two never read the same.
func (m *operatorMirror) listLines(ps []store.StoredProposal) []string {
	full := make([]string, len(ps))
	for i, p := range ps {
		full[i] = approvalwords.MarkOdd(comms.Plain(safety.MaskCommands(m.named(p.Title))))
	}
	lines := make([]string, len(ps))
	for i := range ps {
		lines[i] = clipRunes(full[i], 60)
	}
	for i := range lines {
		for j := range lines {
			if i != j && lines[i] == lines[j] {
				lines[i] = clipRunes(full[i], approvalTitleMost)
			}
		}
	}
	for i := range lines {
		for j := range lines {
			if i != j && lines[i] == lines[j] {
				lines[i] += " (proposal " + ps[i].ID + ")"
			}
		}
	}
	return lines
}

// askWhich asks the operator which of several approvals a plain answer was
// to: a list without codes, then each whole with its code under it.
func (m *operatorMirror) askWhich(ids []string) error {
	m.asking.Lock()
	defer m.asking.Unlock()
	var asked []store.StoredProposal
	for _, id := range ids {
		p, err := m.db.GetProposal(id)
		if err != nil || p == nil || p.Status != "pending" {
			continue
		}
		asked = append(asked, *p)
	}
	if len(asked) == 0 {
		return nil
	}
	var b strings.Builder
	b.WriteString("Which one? More than one approval waits for your answer; each follows whole, with the code to write under it:\n")
	for i, line := range m.listLines(asked) {
		fmt.Fprintf(&b, "\n%d. %s", i+1, line)
	}
	if !m.deliver("proposal:which", m.clean(b.String(), "")) {
		return errNotSent
	}
	for _, p := range asked {
		if !m.showApproval(shownEvent(p), "your yes could be to this one or another, so write the code of the one you mean") {
			return errNotSent
		}
	}
	return nil
}

// sendAsking sends a text that asks for the codes of ps, and keeps that it
// asked.
func (m *operatorMirror) sendAsking(ps []store.StoredProposal, text string) error {
	text = m.clean(text, "")
	for _, p := range ps {
		approvalCodes.asks(p.ID, text)
	}
	sent := sentApproval{At: time.Now(), Text: textKey(approvalCodes.Mask(text))}
	id, ok := m.deliverAs(comms.ProducerStatus, "proposal:"+ps[0].Kind, text)
	approvalCodes.sentAs(id)
	if !ok {
		return errNotSent
	}
	sent.ID = id
	for _, p := range ps {
		m.showed(shownEvent(p), sent, false, true)
	}
	return nil
}

// tell sends the operator a line about an approval.
func (m *operatorMirror) tell(p store.StoredProposal, text string) error {
	text = m.clean(text, p.ID)
	approvalCodes.asks(p.ID, text)
	id, ok := m.deliverAs(comms.ProducerStatus, "proposal:"+p.Kind, text)
	if !ok {
		return errNotSent
	}
	approvalCodes.sentAs(id)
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
	it.Title, it.Body = comms.Plain(it.Title), comms.Plain(it.Body)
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
	_, ok := m.deliverAs("", source, text)
	return ok
}

// deliverAs is deliver for a message whose id matters; producer "" is the
// mirror's own.
func (m *operatorMirror) deliverAs(producer, source, text string) (id string, ok bool) {
	id, err := m.deliverFrom(ofTheChat, producer, source, text)
	return id, err == nil
}

// deliverFrom is deliverAs with a message about an approval counted in from.
func (m *operatorMirror) deliverFrom(from sendFrom, producer, source, text string) (id string, _ error) {
	text, _ = withheld.Out(text) // only a message that asks for a code carries it
	send := func() (string, error) { return m.post(producer, text) }
	if producer == "" || m.post == nil {
		if m.send == nil {
			return "", errDidNotGo
		}
		send = func() (string, error) { return "", m.send(text) }
	}
	approval := strings.HasPrefix(source, "proposal:")
	free := func() {}
	if approval {
		var ok bool
		if free, ok = m.takeSlots(from); !ok {
			m.log.Warn("not mirrored: the operator's chat had its most messages about approvals this hour", zap.String("source", source))
			return "", errNoRoom
		}
	}
	m.mu.Lock()
	m.inFlight[text]++
	m.mu.Unlock()
	id, err := send()
	if errors.Is(err, comms.ErrDuplicateSend) && approval {
		err = nil // word for word, so they have it
	}
	m.mu.Lock()
	if m.inFlight[text]--; m.inFlight[text] <= 0 {
		delete(m.inFlight, text)
	}
	m.mu.Unlock()
	switch comms.OutcomeOf(err) {
	case comms.Sent:
		m.went()
		return id, nil
	case comms.Unknown:
		m.went()
		if approval {
			// It may have gone: never sent again on a guess, as a second
			// copy with a new code would void the first.
			m.log.Warn("an approval message to the operator may not have gone; it is not sent again", zap.String("source", source), zap.Error(err))
			return id, nil
		}
	default:
		if !from.apart {
			m.failed()
		}
	}
	free()
	m.log.Warn("could not mirror to the operator's WhatsApp", zap.String("source", source), zap.Error(err))
	return "", errDidNotGo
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
		"title":           safety.MaskCommands(ev.Title),
		"proposed_action": safety.MaskCommands(action),
		"detail":          safety.MaskCommands(summary),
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
	byYes    answerBy = iota // by a plain yes
	byCode                   // by its code
	byChange                 // by its code, since the text is not shown as it is
	byApp                    // in the app alone: it is too long for the chat
)

const (
	cutNote    = "CUT: this is not all of it. The full text is in the app."
	changeNote = "CHANGED: something in it cannot be shown here as it is. The exact text is in the app."
)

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
	note := cutNote
	head := func(title string, cut bool) string {
		var b strings.Builder
		b.WriteString("Approval needed: " + title)
		if cut {
			b.WriteString("\n\n" + note)
		}
		if keep != "" {
			b.WriteString("\n\n" + keep)
		}
		if floor != "" {
			b.WriteString("\n\nAsked because it is on your hard floor: " + floor + ".")
		}
		b.WriteString("\n\nProposal id: " + ev.ProposalID)
		switch {
		case how == byApp:
			b.WriteString("\nIt is too long for this chat, so it has no code here: open it in the app, where the whole text stands above the button, and answer it there.")
		case cut:
			b.WriteString("\nRead it there, then answer here.")
		case how == byYes:
			b.WriteString("\nReply in this chat to approve or reject it.")
		}
		return b.String()
	}
	// The last line is what to write, word for word, wherever a plain yes will
	// not do: room is kept for it.
	last := ""
	if how != byApp {
		last = "\n\nReply: yes " + approvalCode(ev)
	}
	defer func() {
		if how != byYes || keep != "" || cut {
			text += last
		}
	}()
	limit -= len(last)
	// A change raised before codes were given by this process still has its old
	// line to write in its text: only the last line names a code.
	body, keep = withoutOldCode(body), withoutOldCode(keep)
	ev.Action, ev.Summary = withoutOldCode(ev.Action), withoutOldCode(ev.Summary)
	if how == byChange && approvalwords.Odd(ev.Title+"\n"+ev.Summary+"\n"+ev.Action) {
		title, body = approvalwords.MarkOdd(title), approvalwords.MarkOdd(body)
		ev.Action, ev.Summary = approvalwords.MarkOdd(ev.Action), approvalwords.MarkOdd(ev.Summary)
	}
	if whole := strings.TrimSpace(head(title, false) + "\n\n" + body); how != byChange && how != byApp && utf8.RuneCountInString(title) <= approvalTitleMost && len(whole) <= limit {
		return whole, false
	}
	if how == byChange {
		if note = changeNote; approvalwords.Odd(ev.Title + "\n" + ev.Summary + "\n" + ev.Action) {
			note = approvalwords.OddNote
		}
		if utf8.RuneCountInString(title) <= approvalTitleMost && len(head(title, true)+"\n\n"+body) <= limit {
			return head(title, true) + "\n\n" + body, true
		}
		note = cutNote + " " + changeNote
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

// approvalCode is what a yes to a proposal has to name when a plain one will
// not do: given by this process, for this text (approvalcodes.go).
func approvalCode(ev builtin.MirrorEvent) string {
	return approvalCodes.codeFor(store.StoredProposal{ID: ev.ProposalID, Title: ev.Title, Summary: ev.Summary, ProposedAction: ev.Action}, time.Now())
}

// clip cuts s to at most n bytes, on a letter, and says so.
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
	m.attention, m.db, m.post = rt.attention, s, rt.postOperator
	rt.mirror = m
	// A proposal the policy clears goes through the operator's own approval
	// path: decided once (whoever is first), carried out as a turn of the
	// agent, its outcome recorded on the proposal, its sends reported.
	if rt.api != nil {
		m.approve = func(id, note string) error { return rt.api.DecideProposal(id, "approve", note, api.ByPolicy) }
		rt.api.OnApprovals(func(p store.StoredProposal) {
			if err := m.refused(p, "yes", "its text changed after it was approved, and nothing was done"); err != nil {
				m.log.Error("could not ask again for an approval whose text changed", zap.String("proposal", p.ID), zap.Error(err))
			}
		}, func(p store.StoredProposal, text string) {
			_ = m.tell(p, text) // logged
			builtin.PushAppNotificationQuiet(s, agentID, "alert", "Not known whether it was done", safety.MaskCommands(text))
		})
	}
	if rt.api != nil {
		rt.api.OnFleetApprovals(func(p store.StoredProposal, code, login string) error { return m.fleetCode(p, code, login) }, func(p store.StoredProposal) bool { return onlyInApp(s, p) })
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

// chatID is a raw chat id in a text: a person's, an internal one, or a group's.
var chatID = regexp.MustCompile(`\b([0-9]{5,})@(s\.whatsapp\.net|c\.us|lid|g\.us)\b`)

// named is text with every raw chat id in it given as the person's name: the
// saved contact's, else "someone", and "a group" for a group's.
func (m *operatorMirror) named(text string) string {
	return chatID.ReplaceAllStringFunc(text, func(id string) string {
		digits, domain, _ := strings.Cut(id, "@")
		switch {
		case domain == "g.us":
			return "a group"
		case domain != "lid" && m.db != nil:
			if name := strings.TrimSuffix(m.db.LookupContactName(digits), store.DeviceNameMarker); name != "" {
				return name
			}
		}
		return "someone"
	})
}
