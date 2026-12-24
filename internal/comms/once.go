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
	// Told is set once the operator has been told that this send's outcome
	// is unknown and its entry ran out.
	Told bool `json:",omitempty"`
}

// sendsGroup holds the ledger. A sent entry lives as long as an identical
// message counts as a repeat; a pending or unknown one for unknownKeep.
const sendsGroup = "comms.sends"

// unsettledGroup holds every send whose outcome is not known yet: pending at
// the provider, or unknown. Its entries do not expire, so a send of unknown
// outcome never becomes free to resend by time alone; one the operator was
// told of is cleared after unsettledKept.
const unsettledGroup = "comms.sends.unsettled"

const (
	// unknownKeep is how long a send whose outcome is unknown is refused
	// quietly; after it the operator is told, once.
	unknownKeep = 6 * time.Hour
	// unsettledKept is how long an unsettled send the operator was told of
	// is kept before it is cleared.
	unsettledKept = 30 * 24 * time.Hour
	// inFlight is how long a pending send is taken to be at the provider
	// still, in this process or another, before it counts as unknown.
	inFlight = 5 * time.Minute
)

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

// Pending is a send written down and waiting for its outcome. Done must be
// called once with the provider's answer; a process that dies first leaves it
// pending, which counts as unknown afterwards.
type Pending struct {
	m      *Manager
	key    string // the ledger's key; "" when the send is not written down
	hold   string // the in-flight reservation to release; "" when none
	record SendRecord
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
		p.write(SendSent)
		p.settle()
	case errors.Is(err, ErrUnknownOutcome) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
		timedOut(err):
		p.write(SendUnknown)
	default:
		if derr := p.m.store.KVDelete(sendsGroup, p.key); derr != nil {
			p.m.log.Warn("could not clear a failed send from the ledger", zap.Error(derr))
		}
		p.settle()
	}
}

// settle takes the send off the unsettled list: its outcome is known.
func (p *Pending) settle() {
	if err := p.m.store.KVDelete(unsettledGroup, p.key); err != nil {
		p.m.log.Warn("could not settle a send in the ledger", zap.Error(err))
	}
}

// timedOut reports a network timeout: the request may have reached the
// provider, so whether it was sent is unknown.
func timedOut(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func (p *Pending) write(state SendState) {
	p.record.State = state
	raw, _ := json.Marshal(p.record)
	if err := p.m.store.KVSet(sendsGroup, p.key, string(raw), identicalWindow); err != nil {
		p.m.log.Warn("could not write a send to the ledger", zap.String("state", string(state)), zap.Error(err))
	}
	if state != SendSent {
		if err := p.m.store.KVSet(unsettledGroup, p.key, string(raw), 0); err != nil {
			p.m.log.Warn("could not write an unsettled send to the ledger", zap.Error(err))
		}
	}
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
	m.clearSettled()
	// A send whose outcome is not known yet holds its key until it is.
	if raw, found, _ := m.store.KVGet(unsettledGroup, key); found {
		var prev SendRecord
		if json.Unmarshal([]byte(raw), &prev) == nil {
			if prev.State == SendPending && time.Since(prev.At) < inFlight {
				// Another process is at the provider with it, or one
				// stopped there: either way this one does not send it.
				return refuse(fmt.Errorf("%w: an identical message to %s is being sent by another process, or was when one stopped, "+
					"at %s; do not send it again yet", ErrUnknownOutcome, o.Target, prev.At.Format(time.RFC3339)))
			}
			delivered, known := m.lookUp(ctx, o, prev.At)
			switch {
			case known && delivered:
				p.write(SendSent)
				p.settle()
				return refuse(fmt.Errorf("%w: an identical message reached %s at %s", ErrDuplicateSend, o.Target, prev.At.Format(time.RFC3339)))
			case known:
				// The provider does not have it: settled as not sent.
				p.settle()
				_ = m.store.KVDelete(sendsGroup, key)
			default:
				if time.Since(prev.At) > unknownKeep && !prev.Told {
					prev.Told = true
					p.record = prev
					p.write(prev.State)
					m.tellUnknown(prev)
				}
				return refuse(fmt.Errorf("%w: an identical message to %s may already have gone at %s, and there is no way to check; "+
					"ask the person or tell the operator before sending it again", ErrUnknownOutcome, o.Target, prev.At.Format(time.RFC3339)))
			}
		}
	}
	// The claim is made in the database, so two processes sending the same
	// message cannot both pass.
	raw, _ := json.Marshal(p.record)
	won, _, err := m.store.KVClaim(sendsGroup, key, string(raw), identicalWindow)
	switch {
	case err != nil:
		m.log.Warn("could not claim a send in the ledger; sending as before", zap.Error(err))
	case !won:
		prev, _ := m.ledger(key)
		if prev.State == SendSent {
			return refuse(fmt.Errorf("%w: an identical message went to %s %s ago", ErrDuplicateSend, o.Target, humanAge(time.Since(prev.At))))
		}
		return refuse(fmt.Errorf("%w: an identical message to %s is being sent by another process", ErrUnknownOutcome, o.Target))
	}
	if err := m.store.KVSet(unsettledGroup, key, string(raw), 0); err != nil {
		m.log.Warn("could not write an unsettled send to the ledger", zap.Error(err))
	}
	// Near-duplicates are words to a chat; a thread post or a keyed send is
	// told apart by its thread and key alone.
	if o.Key == "" && o.Thread == "" {
		if why, dup := m.recentlySaid(o.Target, o.Text, o.Producer == ProducerNotice); dup {
			_ = m.store.KVDelete(sendsGroup, key)
			p.settle()
			return refuse(fmt.Errorf("%w: %s", ErrDuplicateSend, why))
		}
	}
	return p, nil
}

// clearSettled drops, at most hourly, unsettled sends the operator was told
// of long ago, so the ledger does not grow without end.
func (m *Manager) clearSettled() {
	now := time.Now().Unix()
	last := m.unsettledSwept.Load()
	if now-last < 3600 || !m.unsettledSwept.CompareAndSwap(last, now) {
		return
	}
	rows, err := m.store.KVList(unsettledGroup)
	if err != nil {
		return
	}
	for _, row := range rows {
		var r SendRecord
		if json.Unmarshal([]byte(row.Value), &r) == nil && r.Told && time.Since(r.At) > unsettledKept {
			_ = m.store.KVDelete(unsettledGroup, row.Key)
		}
	}
}

// tellUnknown tells the operator that a send's outcome stayed unknown, so a
// person decides whether it goes again.
func (m *Manager) tellUnknown(r SendRecord) {
	text := fmt.Sprintf("A message to %s on %s may or may not have been sent at %s, and it could not be checked: %q. "+
		"It has not been sent again; send it yourself if it is needed.", r.Target, r.Service, r.At.Format(time.RFC3339), clipText(r.Text, 200))
	m.log.Warn("a send's outcome stayed unknown; telling the operator", zap.String("service", r.Service), zap.String("target", r.Target))
	go func() {
		if err := m.RequestEscalation("", r.Account, text); err != nil {
			m.log.Warn("could not tell the operator about a send of unknown outcome", zap.Error(err))
		}
	}()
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
	err = send()
	p.Done(err)
	return err
}
