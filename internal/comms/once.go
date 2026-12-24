package comms

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"time"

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
	return os.Getenv("KARMAX_COMMS_SEND_ONCE") == "1"
}

// Outgoing is one send, in words every path shares.
type Outgoing struct {
	Service  string // the provider: "whatsapp", "gmail", "gchat", "slack", "github", …
	Account  string // the login or channel it is sent as
	Target   string // the chat, address, thread or issue it goes to
	Thread   string // the thread within Target, when there is one
	Text     string // what the person reads; for a file, its name
	Producer string // who in KARMAX sends it (ProducerStatus, ProducerNotice, …)
	// Key, when set, is what makes this send itself beyond its words: a
	// file's content hash, a reminder's id. Two sends with different keys are
	// two messages, and the near-duplicate check is skipped.
	Key string
	// Check, when set, asks the provider whether this message went out since
	// a moment: how an unknown outcome is settled instead of resent blindly.
	Check func(ctx context.Context, since time.Time) (delivered bool, err error)
}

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
	Turn                                   string
	State                                  SendState
	At                                     time.Time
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
		return fmt.Errorf("the send could not be written down, so it was not made: %w", err)
	}
	if !ok {
		return fmt.Errorf("%w: another run took this send over; not sent", ErrDuplicateSend)
	}
	p.record = next
	return nil
}

// Done records what became of the send: nil is sent; ErrUnknownOutcome or a
// cancelled call is unknown; any other error is a failure, and the message may
// be sent again.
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
	switch {
	case err == nil:
		_ = p.replace(SendSent)
	case errors.Is(err, ErrUnknownOutcome) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
		timedOut(err):
		_ = p.replace(SendUnknown)
	default:
		p.drop()
	}
}

// replace writes the entry as state, only while this claim still holds it.
func (p *Pending) replace(state SendState) error {
	p.record.State = state
	raw, _ := json.Marshal(p.record)
	ttl := unsettledKept
	if state == SendSent {
		ttl = identicalWindow
	}
	ok, err := p.m.store.KVReplaceIf(sendsGroup, p.key, p.record.Claim, string(raw), ttl)
	if err != nil {
		p.m.log.Warn("could not write a send to the ledger", zap.String("state", string(state)), zap.Error(err))
		return err
	}
	if !ok {
		p.m.log.Warn("a send's claim was taken over before it was settled", zap.String("state", string(state)))
	}
	return nil
}

// drop clears this claim, only while it still holds the entry.
func (p *Pending) drop() {
	if _, err := p.m.store.KVDeleteIf(sendsGroup, p.key, p.record.Claim); err != nil {
		p.m.log.Warn("could not clear a failed send from the ledger", zap.Error(err))
	}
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
	words := normalizeMessage(o.Text)
	if o.Key != "" {
		words = strings.TrimSpace(o.Text)
	}
	if words == "" || strings.TrimSpace(o.Target) == "" {
		return &Pending{}, nil
	}
	sum := sha256.Sum256([]byte(strings.ToLower(o.Service) + "\x00" + strings.ToLower(o.Account) + "\x00" +
		o.Target + "\x00" + o.Thread + "\x00" + words + "\x00" + o.Key))
	key := hex.EncodeToString(sum[:16])
	if !m.guard.reserve(key, time.Now()) {
		return nil, fmt.Errorf("%w: an identical message to %s is being sent right now", ErrDuplicateSend, o.Target)
	}
	p := &Pending{m: m, key: key, hold: key, record: SendRecord{Service: o.Service, Account: o.Account,
		Target: o.Target, Thread: o.Thread, Text: o.Text, Turn: TurnOf(ctx), State: SendPending, At: time.Now()}}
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
		if why, dup := m.recentlySaid(o.Target, o.Text, false); dup {
			return refuse(fmt.Errorf("%w: %s", ErrDuplicateSend, why))
		}
		return p, nil
	}
	p.record.Owner, p.record.Claim = m.runID(), newID()
	raw, _ := json.Marshal(p.record)
	// The claim is made in the database, so two processes sending the same
	// message cannot both pass; what an earlier claim says decides the rest.
	for try := 0; ; try++ {
		won, _, err := m.store.KVClaim(sendsGroup, key, string(raw), unsettledKept)
		if err != nil {
			return refuse(fmt.Errorf("the send could not be written down, so it was not made: %w", err))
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
		if prev.State == SendPending && !m.runAlive(prev.Owner) {
			if !prev.Wire {
				// Its run died before calling the provider: it is ours now.
				if ok, err := m.store.KVReplaceIf(sendsGroup, key, prev.Claim, string(raw), unsettledKept); err != nil {
					return refuse(fmt.Errorf("the send could not be written down, so it was not made: %w", err))
				} else if ok {
					break
				}
				continue
			}
			// It died while the provider was being called.
			prev.State = SendUnknown
			b, _ := json.Marshal(prev)
			_, _ = m.store.KVReplaceIf(sendsGroup, key, prev.Claim, string(b), unsettledKept)
		}
		switch prev.State {
		case SendSent:
			return refuse(fmt.Errorf("%w: an identical message went to %s %s ago", ErrDuplicateSend, o.Target, humanAge(time.Since(prev.At))))
		case SendPending:
			return refuse(fmt.Errorf("%w: an identical message to %s is being sent by another process; do not send it again yet",
				ErrUnknownOutcome, o.Target))
		}
		if since := time.Since(prev.wireAt()); since < wireLimit {
			return refuse(fmt.Errorf("%w: an identical message to %s was handed to the provider %s ago and may still arrive; "+
				"do not send it again yet", ErrUnknownOutcome, o.Target, humanAge(since)))
		}
		delivered, known := m.lookUp(ctx, o, prev.At)
		switch {
		case known && delivered:
			prev.State = SendSent
			b, _ := json.Marshal(prev)
			_, _ = m.store.KVReplaceIf(sendsGroup, key, prev.Claim, string(b), identicalWindow)
			return refuse(fmt.Errorf("%w: an identical message reached %s at %s", ErrDuplicateSend, o.Target, prev.At.Format(time.RFC3339)))
		case !known:
			return refuse(fmt.Errorf("%w: an identical message to %s may already have gone at %s, and there is no way to check; "+
				"the operator is told; ask the person before sending it again", ErrUnknownOutcome, o.Target, prev.At.Format(time.RFC3339)))
		}
		// The provider does not have it: the earlier try is settled as not
		// sent, and this one takes its place.
		if ok, err := m.store.KVReplaceIf(sendsGroup, key, prev.Claim, string(raw), unsettledKept); err != nil {
			return refuse(fmt.Errorf("the send could not be written down, so it was not made: %w", err))
		} else if ok {
			break
		}
	}
	// Near-duplicates are words to a chat; a thread post or a keyed send is
	// told apart by its thread and key alone.
	if o.Key == "" && o.Thread == "" {
		if why, dup := m.recentlySaid(o.Target, o.Text, o.Producer == ProducerNotice); dup {
			p.drop()
			return refuse(fmt.Errorf("%w: %s", ErrDuplicateSend, why))
		}
	}
	return p, nil
}

// noticeAgain is how long after a notice whose own outcome is unknown it is
// tried again; noticeList how many sends one notice names.
const (
	noticeAgain = 24 * time.Hour
	noticeList  = 10
)

// SweepUnknown tells the operator of every send whose outcome is unknown, in
// one notice per account. A send the provider has since been seen to deliver
// is settled as sent and not reported. A send is marked told once its notice
// was delivered; a notice that failed is tried on the next sweep, and one
// whose own outcome is unknown at most daily. A send its dead run left at the
// provider counts as unknown, once the provider's limit has passed.
func (m *Manager) SweepUnknown() {
	if m == nil || m.store == nil || !SendOnce() {
		return
	}
	rows, err := m.store.KVList(sendsGroup)
	if err != nil {
		return
	}
	type owed struct {
		key string
		r   SendRecord
	}
	byAccount := map[string][]owed{}
	var accounts []string
	for _, row := range rows {
		var r SendRecord
		if json.Unmarshal([]byte(row.Value), &r) != nil || r.Told {
			continue
		}
		if r.State == SendPending && (!r.Wire || m.runAlive(r.Owner)) {
			continue
		}
		if r.State != SendPending && r.State != SendUnknown {
			continue
		}
		if time.Since(r.wireAt()) < wireLimit || (!r.NoticeAt.IsZero() && time.Since(r.NoticeAt) < noticeAgain) {
			continue
		}
		o := Outgoing{Service: r.Service, Account: r.Account, Target: r.Target, Text: r.Text}
		if delivered, known := m.lookUp(context.Background(), o, r.At); known && delivered {
			r.State = SendSent
			b, _ := json.Marshal(r)
			_, _ = m.store.KVReplaceIf(sendsGroup, row.Key, r.Claim, string(b), identicalWindow)
			continue
		}
		if _, seen := byAccount[r.Account]; !seen {
			accounts = append(accounts, r.Account)
		}
		byAccount[r.Account] = append(byAccount[r.Account], owed{row.Key, r})
	}
	for _, account := range accounts {
		list := byAccount[account]
		var b strings.Builder
		if len(list) == 1 {
			b.WriteString("A message may or may not have been sent, and it could not be checked. " +
				"It will not be sent again; send it yourself if it is needed.")
		} else {
			fmt.Fprintf(&b, "%d messages may or may not have been sent, and they could not be checked. "+
				"They will not be sent again; send any that are needed yourself.", len(list))
		}
		for i, o := range list {
			if i == noticeList {
				fmt.Fprintf(&b, "\n… and %d more.", len(list)-noticeList)
				break
			}
			fmt.Fprintf(&b, "\n- to %s on %s at %s: %q", o.r.Target, o.r.Service, o.r.At.Format(time.RFC3339), clipText(o.r.Text, 200))
		}
		err := m.RequestEscalation("", account, b.String())
		lost := errors.Is(err, ErrUnknownOutcome) || timedOut(err) || errors.Is(err, context.DeadlineExceeded)
		if err != nil && !lost {
			m.log.Warn("could not tell the operator about sends of unknown outcome; trying again on the next sweep", zap.Error(err))
			continue
		}
		if lost {
			m.log.Warn("a notice of sends of unknown outcome may not have arrived; it is tried again in a day", zap.Error(err))
		}
		for _, o := range list {
			r := o.r
			r.State = SendUnknown
			if lost {
				r.NoticeAt = time.Now()
			} else {
				r.Told = true
			}
			raw, _ := json.Marshal(r)
			if _, err := m.store.KVReplaceIf(sendsGroup, o.key, r.Claim, string(raw), unsettledKept); err != nil {
				m.log.Warn("could not mark a send's operator notice", zap.Error(err))
			}
		}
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
		if e, ok := m.getEntry(o.Account); ok {
			if c, ok := e.channel.(SentChecker); ok {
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
func Guarded(ctx context.Context, o Outgoing, send func() error) error {
	p, err := Begin(ctx, o)
	if err != nil {
		return err
	}
	if err := p.Sending(); err != nil {
		p.Done(err)
		return err
	}
	err = send()
	p.Done(err)
	return err
}
