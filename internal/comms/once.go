package comms

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/MelloB1989/karmax/internal/withheld"
	"net"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/switches"
	"go.uber.org/zap"
)

// Sending once. Manager.send has long refused a message just said to the same
// person, but only what passed through it; a Gmail reply, a Google Chat post or
// a GitHub comment went straight to its provider. Begin is the same guard for
// every path, and it writes the send down before the provider is called, so a
// crash, a retry, a re-run turn or two agents doing one step cannot deliver a
// message twice. After the identical-message window a person may send the same
// words again on purpose.

// SendOnce reports whether every send goes through the one guard
// (KARMAX_COMMS_SEND_ONCE=1). Off, Begin lets every send through untouched.
func SendOnce() bool {
	return switches.On("KARMAX_COMMS_SEND_ONCE")
}

// Outgoing is one send, in words every path shares.
type Outgoing struct {
	Service  string // the provider: "whatsapp", "gmail", "gchat", "slack", "github", …
	Account  string // the login or channel it is sent as
	Target   string // the chat, address, thread or issue it goes to
	Thread   string // the thread within Target, when there is one
	Hidden   string // who gets a hidden copy: not in Target, which others see
	Text     string // what the person reads; for a file, its name
	Producer string // who in KARMAX sends it (ProducerStatus, ProducerNotice, …)
	// Key, when set, is what makes this send itself beyond its words: a
	// file's content hash, a reminder's id. Two sends with different keys are
	// two messages, and the near-duplicate check is skipped.
	Key string
	// Check, when set, asks the provider whether this message went out since
	// a moment: how an unknown outcome is settled instead of resent blindly.
	Check func(ctx context.Context, since time.Time) (delivered bool, err error)
	// Repeat is a send asked for again on purpose (the person asked for it
	// once more): one sent before within the window goes out again, and
	// so does one whose outcome is unknown. WithRepeat sets it for a path.
	Repeat bool
	// call: a call (Door). The same one through another line is the double too,
	// so the ledger's key does not hold which line it was (Service).
	call bool
}

// howToRepeat ends the refusal of a repeat: what to do when it is wanted.
const howToRepeat = "; if the person asked for it again, send it once more marked as a repeat (repeat: true)"

// howToRingAgain is howToRepeat for a call: that one was placed does not say
// that anybody picked up.
const howToRingAgain = "; if nobody picked up, or the person asked for it again, call once more marked as a repeat (repeat: true)"

// SendState is what became of a send written down in the ledger.
type SendState string

const (
	SendPending SendState = "pending" // written down; the provider has not answered
	SendSent    SendState = "sent"
	SendUnknown SendState = "unknown" // the provider may or may not have it
)

// SendRecord is one send in the ledger.
type SendRecord struct {
	Service, Account, Target, Thread, Text string
	// Key is the send's key (a reply's quoted message, a file, a send key):
	// what tells it apart from another with the same words.
	Key string `json:",omitempty"`
	// Hidden is who gets a hidden copy.
	Hidden string `json:",omitempty"`
	Turn   string
	State  SendState
	At     time.Time
	// Repeat is who asked for an identical message again and why, and Before
	// what had become of the one this took the place of.
	Repeat string    `json:",omitempty"`
	Before SendState `json:",omitempty"`
	// Owner is the run that claimed the send, and Claim the claim itself:
	// only its holder changes or drops the entry.
	Owner string `json:",omitempty"`
	Claim string `json:",omitempty"`
	// Wire is set just before the provider is called: a claim left without
	// it never reached the provider.
	Wire bool `json:",omitempty"`
	// WireAt is when the provider was called.
	WireAt time.Time `json:",omitempty"`
	// Told is set once the operator has been told this send's outcome is
	// unknown; NoticeAt is when a notice of it was last tried whose own
	// outcome is unknown.
	Told     bool      `json:",omitempty"`
	NoticeAt time.Time `json:",omitempty"`
	// No is the number the operator knows a send of unknown outcome by, Asked
	// when it was given, and Released when they had it sent again (release.go).
	No       int       `json:",omitempty"`
	Asked    time.Time `json:",omitempty"`
	Released time.Time `json:",omitempty"`
	// Again is the number this send itself was released by: that reply is used.
	Again int `json:",omitempty"`
	// Replied is when that reply was last read once more: by its turn run
	// again, or because the operator said it twice.
	Replied time.Time `json:",omitempty"`
}

// wireLimit is how long a call to a provider may still deliver after it was
// made: the longest any path waits for its provider, with a margin. Until it
// has passed, a send left at the provider is unknown, never free, whatever
// the provider says it has.
const wireLimit = 15 * time.Minute

// wireAt is when a send was handed to its provider.
func (r SendRecord) wireAt() time.Time {
	if !r.WireAt.IsZero() {
		return r.WireAt
	}
	return r.At
}

// sendsGroup holds the ledger. A sent entry lives as long as an identical
// message counts as a repeat; a pending or unknown one for unsettledKept, and
// the store's purge removes it after.
const sendsGroup = "comms.sends"

// unsettledKept is how long a send whose outcome is not known is kept: an
// identical send is refused all that time unless the provider can tell.
const unsettledKept = 30 * 24 * time.Hour

type sendKeyKey struct{}

// WithSendKey gives every send under ctx a key of its own (see
// Outgoing.Key): a reminder or a scheduled post that repeats its words on
// purpose names each occurrence, so it is not refused as a repeat.
func WithSendKey(ctx context.Context, key string) context.Context {
	return context.WithValue(ctx, sendKeyKey{}, key)
}

// SendKeyOf is the key WithSendKey set; "".
func SendKeyOf(ctx context.Context) string {
	k, _ := ctx.Value(sendKeyKey{}).(string)
	return k
}

type turnKey struct{}

// WithTurn marks ctx as the turn turnID's, so every send under it is written
// down with that id.
func WithTurn(ctx context.Context, turnID string) context.Context {
	return context.WithValue(ctx, turnKey{}, turnID)
}

// TurnOf is the turn ctx belongs to; "" outside a turn.
func TurnOf(ctx context.Context) string {
	id, _ := ctx.Value(turnKey{}).(string)
	return id
}

// Pending is a send written down and waiting for its outcome. Sending must
// be called just before the provider, and Done once with its answer; a run
// that dies between the two leaves an unknown outcome.
type Pending struct {
	m      *Manager
	key    string // the ledger's key; "" when the send is not written down
	hold   string // the in-flight reservation to release; "" when none
	record SendRecord
	marked time.Time // when Sending marked the send, with the monotonic clock
	check  func(ctx context.Context, since time.Time) (bool, error)
}

// Sending marks the send as at the provider, in the one statement that
// checks the claim is still this run's: a run that slept, or whose clock
// jumped, while another took its claim over is refused. The mark carries a
// claim of its own, so nobody who read the claim before it can take it. When
// it cannot be written down, or the claim is gone, the send is not made.
func (p *Pending) Sending() error {
	if p == nil || p.m == nil || p.key == "" || p.m.store == nil {
		return nil
	}
	next := p.record
	next.State, next.Wire, next.WireAt, next.Claim = SendPending, true, time.Now(), newID()
	raw, _ := json.Marshal(next)
	ok, err := p.m.store.KVReplaceIf(sendsGroup, p.key, p.record.Claim, string(raw), unsettledKept)
	if err != nil {
		p.drop()
		return NotSent(fmt.Errorf("the send could not be written down, so it was not made: %w", err))
	}
	if !ok {
		return fmt.Errorf("%w: another run took this send over; not sent", ErrDuplicateSend)
	}
	p.record, p.marked = next, time.Now()
	return nil
}

// wireFresh is how long after Sending the claim is taken as still held
// without asking the ledger; lostTime how far the wall clock may run ahead of
// the monotonic one (which stops while the machine sleeps) before the run
// counts as having lost time.
var (
	wireFresh = 2 * time.Second
	lostTime  = time.Second
)

// sinceMarked is the time since t by the monotonic clock and by the wall
// clock.
var sinceMarked = func(t time.Time) (mono, wall time.Duration) {
	return time.Since(t), time.Now().Round(0).Sub(t.Round(0))
}

type wireKey struct{}

// Wire is ctx carrying this send, so that AtWire under it checks the claim.
func (p *Pending) Wire(ctx context.Context) context.Context {
	if p == nil || p.key == "" {
		return ctx
	}
	return context.WithValue(ctx, wireKey{}, p)
}

// AtWire is called immediately before the provider is called: a send made
// under Pending.Wire goes ahead only while its claim is still this run's.
// Anything else goes ahead.
func AtWire(ctx context.Context) error {
	p, _ := ctx.Value(wireKey{}).(*Pending)
	return p.atWire()
}

// atWire checks the claim again when time has passed since Sending. A run
// that paused (a slow pace, a stopped process, a machine asleep) claims the
// send again, in one statement that holds only while the claim is still its
// own; one that lost time past wireLimit gives up, because by then another
// run may have judged the send and told the operator.
func (p *Pending) atWire() error {
	if p == nil || p.m == nil || p.key == "" || p.m.store == nil || p.marked.IsZero() {
		return nil
	}
	mono, wall := sinceMarked(p.marked)
	if mono < wireFresh && wall-mono < lostTime && wall >= 0 {
		return nil
	}
	if wall >= wireLimit || mono >= wireLimit {
		return fmt.Errorf("%w: this run lost %s before calling the provider; not sent",
			errAbandoned, humanAge(max(wall, mono)))
	}
	now, ok := p.m.ledger(p.key)
	if !ok || now.Claim != p.record.Claim || now.State != SendPending {
		return fmt.Errorf("%w: another run took this send over; not sent", ErrDuplicateSend)
	}
	next := p.record
	next.WireAt, next.Claim = time.Now(), newID()
	raw, _ := json.Marshal(next)
	won, err := p.m.store.KVReplaceIf(sendsGroup, p.key, p.record.Claim, string(raw), unsettledKept)
	if err != nil {
		return fmt.Errorf("%w: the send could not be written down again, so it was not made: %v", errAbandoned, err)
	}
	if !won {
		return fmt.Errorf("%w: another run took this send over; not sent", ErrDuplicateSend)
	}
	p.record, p.marked = next, time.Now()
	return nil
}

// errAbandoned is a send given up before the provider was called: nothing
// went out, and it may be sent again.
var errAbandoned = errors.New("send abandoned")

// Done records what became of the send (outcomeOf): nil is sent; one that
// never reached the provider, or that it clearly refused, is cleared and may
// be sent again; any other error leaves the outcome unknown.
func (p *Pending) Done(err error) {
	if p == nil || p.m == nil {
		return
	}
	if p.hold != "" {
		defer p.m.guard.release(p.hold)
	}
	if p.key == "" || p.m.store == nil {
		return
	}
	state := outcomeOf(err)
	if state == SendUnknown && p.check != nil {
		p.m.keepCheck(p.key, p.check)
	}
	if state == "" {
		p.drop()
		return
	}
	_ = p.replace(state)
}

// keptCheck is how to ask a provider about a send of unknown outcome.
type keptCheck struct {
	ask func(ctx context.Context, since time.Time) (bool, error)
	at  time.Time
}

// keepCheck keeps a send's own lookup for the sweep. It is a function, so a
// restart loses it: the operator is then told instead.
func (m *Manager) keepCheck(key string, ask func(ctx context.Context, since time.Time) (bool, error)) {
	m.checksMu.Lock()
	defer m.checksMu.Unlock()
	if m.checks == nil {
		m.checks = map[string]keptCheck{}
	}
	for k, c := range m.checks {
		if time.Since(c.at) > 24*time.Hour {
			delete(m.checks, k)
		}
	}
	m.checks[key] = keptCheck{ask: ask, at: time.Now()}
}

func (m *Manager) checkFor(key string) func(ctx context.Context, since time.Time) (bool, error) {
	m.checksMu.Lock()
	defer m.checksMu.Unlock()
	return m.checks[key].ask
}

// replace writes the entry as state, only while this claim still holds it.
func (p *Pending) replace(state SendState) error {
	p.record.State = state
	raw, _ := json.Marshal(p.record)
	ttl := unsettledKept
	if state == SendSent {
		ttl = identicalWindow
		if p.record.Again != 0 {
			ttl = numberKept // for as long as its reply counts
		}
	}
	ok, err := retryLedger(func() (bool, error) {
		return p.m.store.KVReplaceIf(sendsGroup, p.key, p.record.Claim, string(raw), ttl)
	})
	if err != nil {
		p.m.log.Warn("could not write a send to the ledger; it is kept here and written by the sweep",
			zap.String("state", string(state)), zap.Error(err))
		p.m.keepUnsettled(p.key, unsettled{record: p.record, ttl: ttl})
		return err
	}
	if !ok {
		p.m.log.Warn("a send's claim was taken over before it was settled", zap.String("state", string(state)))
	}
	return nil
}

// drop clears this claim, only while it still holds the entry.
func (p *Pending) drop() {
	if _, err := retryLedger(func() (bool, error) { return p.m.store.KVDeleteIf(sendsGroup, p.key, p.record.Claim) }); err != nil {
		p.m.log.Warn("could not clear a failed send from the ledger; it is kept here and cleared by the sweep", zap.Error(err))
		p.m.keepUnsettled(p.key, unsettled{record: p.record, clear: true})
	}
}

// ledgerTries is how often, and how far apart, a send's outcome is written
// before it is left to the sweep.
var ledgerTries = []time.Duration{0, 100 * time.Millisecond, 500 * time.Millisecond}

func retryLedger(write func() (bool, error)) (ok bool, err error) {
	for _, wait := range ledgerTries {
		time.Sleep(wait)
		if ok, err = write(); err == nil {
			return ok, nil
		}
	}
	return false, err
}

// unsettled is a send's outcome the ledger would not take: kept in memory and
// in a file a restart reads (spool.go), written again by every sweep, and told
// from here when it is unknown.
type unsettled struct {
	record SendRecord
	ttl    time.Duration
	clear  bool // nothing went out: the entry is to be removed
}

func (m *Manager) keepUnsettled(key string, u unsettled) {
	m.unsettledMu.Lock()
	defer m.unsettledMu.Unlock()
	if m.unsettled == nil {
		m.unsettled = map[string]unsettled{}
	}
	m.unsettled[key] = u
	m.spoolUnsettled()
}

// writeUnsettled writes again what the ledger would not take, and returns
// what it still would not.
func (m *Manager) writeUnsettled() map[string]unsettled {
	m.unsettledMu.Lock()
	defer m.unsettledMu.Unlock()
	before := len(m.unsettled)
	for key, u := range m.unsettled {
		var err error
		if u.clear {
			_, err = m.store.KVDeleteIf(sendsGroup, key, u.record.Claim)
		} else {
			raw, _ := json.Marshal(u.record)
			_, err = m.store.KVReplaceIf(sendsGroup, key, u.record.Claim, string(raw), u.ttl)
		}
		if err == nil {
			delete(m.unsettled, key)
		}
	}
	if len(m.unsettled) != before {
		m.spoolUnsettled()
	}
	left := make(map[string]unsettled, len(m.unsettled))
	for key, u := range m.unsettled {
		left[key] = u
	}
	return left
}

// timedOut reports a network timeout: the request may have reached the
// provider, so whether it was sent is unknown.
func timedOut(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// defaultManager is the manager Begin uses: the process's one, set when it is
// made.
var defaultManager atomic.Pointer[Manager]

// Begin is Manager.Begin on the process's manager, for a path that does not
// hold one. With none, every send goes through.
func Begin(ctx context.Context, o Outgoing) (*Pending, error) {
	return defaultManager.Load().Begin(ctx, o)
}

// Begin writes a send down before the provider is called, or refuses it:
// ErrDuplicateSend when the same message went to the same place within the
// window or is being sent right now, ErrUnknownOutcome when an earlier try may
// have gone and nothing can tell.
func (m *Manager) Begin(ctx context.Context, o Outgoing) (*Pending, error) {
	if m == nil || !SendOnce() {
		return &Pending{}, nil
	}
	if o.Key == "" {
		o.Key = SendKeyOf(ctx)
	}
	o.Repeat = o.Repeat || RepeatOf(ctx)
	words := normalizeMessage(o.Text)
	if o.Key != "" {
		words = strings.TrimSpace(o.Text)
	}
	if words == "" || strings.TrimSpace(o.Target) == "" {
		return &Pending{}, nil
	}
	service, again := strings.ToLower(o.Service), howToRepeat
	if o.call {
		service, again = "call", howToRingAgain
	}
	id := service + "\x00" + strings.ToLower(o.Account) + "\x00" +
		o.Target + "\x00" + o.Thread + "\x00" + words + "\x00" + o.Key
	if o.Hidden != "" {
		id += "\x00" + o.Hidden
	}
	sum := sha256.Sum256([]byte(id))
	key := hex.EncodeToString(sum[:16])
	if !m.guard.reserve(key, time.Now()) {
		return nil, fmt.Errorf("%w: an identical message to %s is being sent right now", ErrDuplicateSend, o.Target)
	}
	p := &Pending{m: m, key: key, hold: key, record: SendRecord{Service: o.Service, Account: o.Account,
		Target: o.Target, Hidden: o.Hidden, Thread: o.Thread, Text: o.Text, Key: o.Key, Turn: TurnOf(ctx), State: SendPending, At: time.Now()}}
	refuse := func(err error) (*Pending, error) {
		m.guard.release(key)
		return nil, err
	}
	if m.store == nil || o.Producer == ProducerStatus {
		// A status is the same words about a different message each time:
		// held only while in flight, never refused as a repeat.
		p.key = ""
		return p, nil
	}
	if o.Producer == ProducerSystem {
		// An alert to the operator, among them the notice of an unknown
		// outcome: not written down, or a failed notice would itself become
		// an unknown outcome to tell of. Plain repeats are still refused.
		p.key = ""
		if why, dup := m.recentlySaid(o.Target, o.Text, false); dup && !o.Repeat {
			return refuse(fmt.Errorf("%w: %s", ErrDuplicateSend, why))
		}
		return p, nil
	}
	p.record.Owner, p.record.Claim = m.runID(), newID()
	p.check = o.Check
	if o.Repeat {
		p.record.Repeat = repeatReason(ctx)
	}
	raw, _ := json.Marshal(p.record)
	// The claim is made in the database, so two processes sending the same
	// message cannot both pass; what an earlier claim says decides the rest.
claim:
	for try := 0; ; try++ {
		won, _, err := m.store.KVClaim(sendsGroup, key, string(raw), unsettledKept)
		if err != nil {
			return refuse(NotSent(fmt.Errorf("the send could not be written down, so it was not made: %w", err)))
		}
		if won {
			break
		}
		prev, ok := m.ledger(key)
		if !ok || try > 2 {
			if try > 2 {
				return refuse(fmt.Errorf("%w: the send ledger for %s keeps changing; not sent", ErrUnknownOutcome, o.Target))
			}
			continue // gone since the claim was tried
		}
		if (prev.State == SendPending || prev.State == SendUnknown) && !prev.Wire && !m.runAlive(prev.Owner) {
			// Its run died before calling the provider (Wire is set at the wire,
			// past the door's answer check): nothing went, whether the run left
			// it pending or its Done wrote it unknown, so it is ours to send.
			if ok, err := m.store.KVReplaceIf(sendsGroup, key, prev.Claim, string(raw), unsettledKept); err != nil {
				return refuse(NotSent(fmt.Errorf("the send could not be written down, so it was not made: %w", err)))
			} else if ok {
				break
			}
			continue
		}
		if prev.State == SendPending && prev.Wire && !m.runAlive(prev.Owner) {
			// It died while the provider was being called (Wire): the outcome is
			// unknown, settled below.
			prev.State = SendUnknown
			b, _ := json.Marshal(prev)
			_, _ = m.store.KVReplaceIf(sendsGroup, key, prev.Claim, string(b), unsettledKept)
		}
		switch prev.State {
		case SendSent:
			if o.Repeat && prev.usedReply(p.record.Turn) {
				// The turn that read the reply may run twice, and the
				// operator may say it twice.
				return refuse(fmt.Errorf("%w: the operator's \"%s\" let this message to %s go once, and it went %s ago; it is not sent once more for that reply",
					ErrDuplicateSend, AgainLine(prev.Again), o.Target, humanAge(time.Since(prev.At))))
			}
			if o.Repeat {
				// Asked for again: this send takes the earlier one's place.
				p.record.Before = prev.State
				raw, _ = json.Marshal(p.record)
				if ok, err := m.store.KVReplaceIf(sendsGroup, key, prev.Claim, string(raw), unsettledKept); err != nil {
					return refuse(NotSent(fmt.Errorf("the send could not be written down, so it was not made: %w", err)))
				} else if ok {
					break claim
				}
				continue
			}
			return refuse(fmt.Errorf("%w: an identical message went to %s %s ago%s", ErrDuplicateSend, o.Target, humanAge(time.Since(prev.At)), again))
		case SendPending:
			return refuse(fmt.Errorf("%w: an identical message to %s is being sent by another process; do not send it again yet",
				ErrUnknownOutcome, o.Target))
		}
		// The earlier try may have arrived. A repeat, too, looks first, and
		// goes out unseen only when the operator released it.
		since := time.Since(prev.wireAt())
		early := since < wireLimit
		var delivered, known bool
		released := !prev.Released.IsZero() && time.Since(prev.Released) < releaseKept
		if !early || o.Repeat || released {
			delivered, known = m.lookUp(ctx, o, prev.At)
		}
		switch {
		case known && delivered:
			prev.State = SendSent
			b, _ := json.Marshal(prev)
			_, _ = m.store.KVReplaceIf(sendsGroup, key, prev.Claim, string(b), identicalWindow)
			return refuse(fmt.Errorf("%w: an identical message reached %s at %s", ErrDuplicateSend, o.Target, prev.At.Format(time.RFC3339)))
		case released:
			p.record.Before, p.record.Again = prev.State, prev.No
			if p.record.Repeat == "" {
				p.record.Repeat = "the operator replied: " + AgainLine(prev.No)
			}
			raw, _ = json.Marshal(p.record)
		case early:
			return refuse(fmt.Errorf("%w: an identical message to %s was handed to the provider %s ago and may still arrive; "+
				"do not send it again yet", ErrUnknownOutcome, o.Target, humanAge(since)))
		case !known:
			if m.number(&prev); prev.No != 0 {
				b, _ := json.Marshal(prev)
				if ok, err := m.store.KVReplaceIf(sendsGroup, key, prev.Claim, string(b), unsettledKept); err == nil && ok {
					return refuse(fmt.Errorf("%w: an identical message to %s may already have gone at %s, and there is no way to check; "+
						"only the operator can have it sent again: ask them, ending with this line: Reply: %s",
						ErrUnknownOutcome, o.Target, prev.At.Format(time.RFC3339), AgainLine(prev.No)))
				}
			}
			return refuse(fmt.Errorf("%w: an identical message to %s may already have gone at %s, and there is no way to check; "+
				"do not send it again; the operator is told", ErrUnknownOutcome, o.Target, prev.At.Format(time.RFC3339)))
		}
		// The provider does not have it, or the operator wants it all the
		// same: this send takes the earlier one's place.
		if ok, err := m.store.KVReplaceIf(sendsGroup, key, prev.Claim, string(raw), unsettledKept); err != nil {
			return refuse(NotSent(fmt.Errorf("the send could not be written down, so it was not made: %w", err)))
		} else if ok {
			break
		}
	}
	// Near-duplicates are words to a chat; a thread post or a keyed send is
	// told apart by its thread and key alone, and a repeat asked for is sent.
	if o.Key == "" && o.Thread == "" && !o.Repeat {
		if why, dup := m.recentlySaid(o.Target, o.Text, o.Producer == ProducerNotice); dup {
			p.drop()
			return refuse(fmt.Errorf("%w: %s%s", ErrDuplicateSend, why, howToRepeat))
		}
	}
	return p, nil
}

// noticeAgain is how long after a notice whose own outcome is unknown it is
// tried again; noticeEvery how long one notice stands before the next, over
// all runs and accounts; noticeList how many sends one names.
const (
	noticeAgain = 24 * time.Hour
	noticeEvery = time.Hour
	noticeList  = 3
	noticeGroup = "comms.notices"
	noticeKey   = "unknown_sends"
	numberKey   = "send_number"
)

// SweepUnknown tells the operator of every send whose outcome is unknown, in
// at most one notice an hour: how many, the first three, those to somebody
// who waits for an answer before others, and where all are listed. A send the provider has since been seen to deliver
// is settled as sent and not reported. A send is marked told once its notice
// was delivered; a notice that failed is tried on the next sweep, and one
// whose own outcome is unknown at most daily. A send its dead run left at the
// provider counts as unknown, once the provider's limit has passed; one its
// dead run claimed and never sent is told as not sent, and may be sent again.
// An outcome the ledger would not take is written again first, and told from
// memory while it still will not.
func (m *Manager) SweepUnknown() {
	if m == nil || m.store == nil || !SendOnce() {
		return
	}
	left := m.writeUnsettled()
	if _, told, err := m.store.KVGet(noticeGroup, noticeKey); err == nil && told {
		return // the rest waits for the next notice
	}
	type owed struct {
		key    string
		r      SendRecord
		never  bool // claimed by a run that died before the provider
		memory bool // kept here: the ledger would not take it
		taken  bool // claimed for this notice in the ledger
		waits  bool // whoever it went to waits for an answer
	}
	var all []owed
	rows, err := m.store.KVList(sendsGroup)
	if err != nil {
		m.log.Warn("could not read the send ledger; only sends kept here are swept", zap.Error(err))
	}
	for _, row := range rows {
		if _, kept := left[row.Key]; kept {
			continue
		}
		var r SendRecord
		if json.Unmarshal([]byte(row.Value), &r) == nil {
			all = append(all, owed{key: row.Key, r: r})
		}
	}
	for key, u := range left {
		if !u.clear {
			all = append(all, owed{key: key, r: u.record, memory: true})
		}
	}
	var due []owed
	for _, o := range all {
		r := o.r
		if r.Told {
			continue
		}
		switch {
		case r.State == SendPending && !r.Wire:
			if time.Since(r.At) < wireLimit || m.runAlive(r.Owner) || (!r.NoticeAt.IsZero() && time.Since(r.NoticeAt) < noticeAgain) {
				continue
			}
			o.never = true
		case r.State == SendPending && m.runAlive(r.Owner):
			continue
		case r.State != SendPending && r.State != SendUnknown:
			continue
		case time.Since(r.wireAt()) < wireLimit || (!r.NoticeAt.IsZero() && time.Since(r.NoticeAt) < noticeAgain):
			continue
		default:
			out := Outgoing{Service: r.Service, Account: r.Account, Target: r.Target, Hidden: r.Hidden, Text: r.Text, Key: r.Key,
				Check: m.checkFor(o.key)}
			if delivered, known := m.lookUp(context.Background(), out, r.At); known && delivered {
				r.State = SendSent
				m.settle(o.key, r, o.memory, identicalWindow)
				continue
			}
		}
		o.waits = m.awaitsAnswer(r.Target)
		due = append(due, o)
	}
	if len(due) == 0 {
		return
	}
	// The hour is taken in the database, so two runs do not both tell. A
	// store that takes nothing must not keep the operator from being told.
	hour := newID()
	if won, _, err := m.store.KVClaim(noticeGroup, noticeKey, `{"Claim":"`+hour+`"}`, noticeEvery); err != nil {
		m.log.Warn("could not write down that a notice is being sent", zap.Error(err))
	} else if !won {
		return
	}
	release := func() { _, _ = m.store.KVDeleteIf(noticeGroup, noticeKey, hour) }
	var tell []owed
	for _, o := range due {
		// Taken for this notice first, so that a send settled or made again
		// meanwhile is not told of.
		if !o.memory {
			mine := o.r
			mine.NoticeAt, mine.Claim = time.Now(), newID()
			if !o.never {
				m.number(&mine)
			}
			raw, _ := json.Marshal(mine)
			if won, err := m.store.KVReplaceIf(sendsGroup, o.key, o.r.Claim, string(raw), unsettledKept); err != nil || !won {
				continue
			}
			mine.NoticeAt = o.r.NoticeAt
			o.r = mine
			o.taken = true
		}
		tell = append(tell, o)
	}
	if len(tell) == 0 {
		release()
		return
	}
	sort.SliceStable(tell, func(i, j int) bool {
		if tell[i].waits != tell[j].waits {
			return tell[i].waits
		}
		return tell[i].r.At.Before(tell[j].r.At)
	})
	never := 0
	for _, o := range tell {
		if o.never {
			never++
		}
	}
	unknown := len(tell) - never
	var b strings.Builder
	switch {
	case unknown == 1:
		b.WriteString("A message may or may not have been sent, and it could not be checked. " +
			"It is sent again only if you say so within a day.")
	case unknown > 1:
		fmt.Fprintf(&b, "%d messages may or may not have been sent, and they could not be checked. "+
			"Each is sent again only if you say so within a day.", unknown)
	}
	if unknown > 0 && never > 0 {
		b.WriteString("\n")
	}
	switch {
	case never == 1:
		b.WriteString("A message was about to be sent when KARMAX stopped. It was not sent; it is sent if asked for again.")
	case never > 1:
		fmt.Fprintf(&b, "%d messages were about to be sent when KARMAX stopped. They were not sent; each is sent if asked for again.", never)
	}
	first := 0 // the number the reply shows
	for i, o := range tell {
		if i == noticeList {
			fmt.Fprintf(&b, "\n… and %d more. All of them: karmax sends", len(tell)-i)
			break
		}
		mark := ""
		if o.never && unknown > 0 {
			mark = " (not sent)"
		}
		name := ""
		if o.r.No != 0 {
			name = fmt.Sprintf("%d: ", o.r.No)
			if first == 0 {
				first = o.r.No
			}
		}
		if o.r.Hidden != "" {
			mark = " (hidden copy to " + o.r.Hidden + ")" + mark
		}
		fmt.Fprintf(&b, "\n- %sto %s on %s at %s%s: %q", name, o.r.Target, o.r.Service, o.r.At.Format(time.RFC3339), mark, clipText(o.r.Text, 200))
	}
	if first != 0 {
		b.WriteString("\nReply: " + AgainLine(first))
	}
	// Told on an account of theirs where the operator can be reached.
	account := tell[0].r.Account
	for _, o := range tell {
		if m.alertTargetFor(o.r.Account) != "" {
			account = o.r.Account
			break
		}
	}
	err = m.RequestEscalation("", account, b.String())
	lost := errors.Is(err, ErrUnknownOutcome) || timedOut(err) || errors.Is(err, context.DeadlineExceeded)
	if err != nil && !lost {
		m.log.Warn("could not tell the operator about sends of unknown outcome; trying again on the next sweep", zap.Error(err))
		for _, o := range tell {
			if o.taken {
				m.settle(o.key, o.r, false, unsettledKept) // let go for the next sweep
			}
		}
		release()
		return
	}
	if lost {
		m.log.Warn("a notice of sends of unknown outcome may not have arrived; it is tried again in a day", zap.Error(err))
	}
	for _, o := range tell {
		r := o.r
		if !o.never {
			r.State = SendUnknown
		}
		if lost {
			r.NoticeAt = time.Now()
		} else {
			r.Told = true
		}
		m.settle(o.key, r, o.memory, unsettledKept)
	}
}

// awaitsAnswer reports whether the last thing said in a chat was said to us.
func (m *Manager) awaitsAnswer(chat string) bool {
	last, err := m.store.ListChannelMessages(chat, 1)
	return err == nil && len(last) == 1 && last[0].Direction == string(Inbound)
}

// UnsettledSends is every send in a store's ledger that may not have arrived,
// oldest first, whether or not the operator was told: those whose outcome is
// unknown, and those a stopped run left before (never) or at the provider.
func UnsettledSends(s *store.Store) ([]SendRecord, error) {
	rows, err := s.KVList(sendsGroup)
	if err != nil {
		return nil, err
	}
	var out []SendRecord
	for _, row := range rows {
		var r SendRecord
		if json.Unmarshal([]byte(row.Value), &r) != nil {
			continue
		}
		if r.State == SendUnknown || r.State == SendPending && time.Since(r.wireAt()) >= wireLimit {
			out = append(out, r)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	return out, nil
}

// settle writes what the sweep learnt of a send, to the ledger or, for one
// the ledger would not take, here, where the next sweep writes it again.
func (m *Manager) settle(key string, r SendRecord, memory bool, ttl time.Duration) {
	if memory {
		m.keepUnsettled(key, unsettled{record: r, ttl: ttl})
		_ = m.writeUnsettled()
		return
	}
	raw, _ := json.Marshal(r)
	if _, err := m.store.KVReplaceIf(sendsGroup, key, r.Claim, string(raw), ttl); err != nil {
		m.log.Warn("could not mark a send's operator notice", zap.Error(err))
	}
}

func clipText(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// ledger reads one send.
func (m *Manager) ledger(key string) (SendRecord, bool) {
	raw, found, err := m.store.KVGet(sendsGroup, key)
	if err != nil || !found {
		return SendRecord{}, false
	}
	var r SendRecord
	if json.Unmarshal([]byte(raw), &r) != nil {
		return SendRecord{}, false
	}
	return r, true
}

// lookUp asks the provider whether o went out since a moment shortly before
// the earlier try. known is false when nothing can tell.
func (m *Manager) lookUp(ctx context.Context, o Outgoing, at time.Time) (delivered, known bool) {
	check := o.Check
	if check == nil {
		// Words alone tell a keyed send (a reply to one message, say) from
		// another with the same words to the same chat only with its key: a
		// "yes" to one message found as a "yes" to another would be a false
		// "sent", the worst answer. Without a check that knows keys, a keyed
		// send's outcome is not known.
		if e, ok := m.getEntry(o.Account); ok {
			if c, ok := e.channel.(KeyedSentChecker); ok && o.Key != "" {
				check = func(ctx context.Context, since time.Time) (bool, error) {
					return c.SentSinceKeyed(ctx, o.Target, o.Key, o.Text, since)
				}
			} else if c, ok := e.channel.(SentChecker); ok && o.Key == "" {
				check = func(ctx context.Context, since time.Time) (bool, error) {
					return c.SentSince(ctx, o.Target, o.Text, since)
				}
			}
		}
	}
	if check == nil {
		return false, false
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	sent, err := check(ctx, at.Add(-time.Minute))
	if err != nil {
		m.log.Warn("could not ask the provider whether a send went out", zap.String("service", o.Service), zap.Error(err))
		return false, false
	}
	return sent, true
}

// Sends is every send in a store's ledger, whichever turn made it. It is empty
// while sends are not written down (SendOnce).
func Sends(s *store.Store) ([]SendRecord, error) {
	rows, err := s.KVList(sendsGroup)
	if err != nil {
		return nil, err
	}
	var out []SendRecord
	for _, row := range rows {
		var r SendRecord
		if json.Unmarshal([]byte(row.Value), &r) == nil {
			out = append(out, r)
		}
	}
	return out, nil
}

// SendsOfTurn is every send the turn wrote down, in the ledger's order.
func (m *Manager) SendsOfTurn(turnID string) []SendRecord {
	if m == nil || m.store == nil || turnID == "" {
		return nil
	}
	rows, err := m.store.KVList(sendsGroup)
	if err != nil {
		return nil
	}
	var out []SendRecord
	for _, row := range rows {
		var r SendRecord
		if json.Unmarshal([]byte(row.Value), &r) == nil && r.Turn == turnID {
			out = append(out, r)
		}
	}
	return out
}

// Guarded is Begin, send, Done in one call, for a path that sends outside the
// manager: send runs only when the guard lets it, and its error is the send's
// outcome. Off (KARMAX_COMMS_SEND_ONCE unset), send just runs.
//
// send gets ctx carrying the claim (Pending.Wire): a path that pauses before
// its provider (a paced channel) checks it again there through AtWire, and
// Guarded checks it once more immediately before calling send.
func Guarded(ctx context.Context, o Outgoing, send func(ctx context.Context) error) error {
	if err := withheld.Check(o.Text); err != nil {
		return err
	}
	p, err := Begin(ctx, o)
	if err != nil {
		return err
	}
	// Sending (the claim at the provider) is marked inside Door, past the
	// answer check; AtWire re-checks it there for a paced channel.
	err = Door(p.Wire(ctx), Exit{Way: WayTool, Service: o.Service, Account: o.Account, Target: o.Target, Thread: o.Thread, Text: o.Text, Producer: o.Producer}, writtenDown(o, send)) // door.go
	p.Done(err)
	return err
}
