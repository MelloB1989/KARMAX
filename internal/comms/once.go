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
}

// sendsGroup holds the ledger; an entry lives as long as an identical message
// counts as a repeat.
const sendsGroup = "comms.sends"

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
	case errors.Is(err, ErrUnknownOutcome) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
		timedOut(err):
		p.write(SendUnknown)
	default:
		if derr := p.m.store.KVDelete(sendsGroup, p.key); derr != nil {
			p.m.log.Warn("could not clear a failed send from the ledger", zap.Error(derr))
		}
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
	norm := normalizeMessage(o.Text)
	if norm == "" || strings.TrimSpace(o.Target) == "" {
		return &Pending{}, nil
	}
	sum := sha256.Sum256([]byte(strings.ToLower(o.Service) + "\x00" + strings.ToLower(o.Account) + "\x00" +
		o.Target + "\x00" + o.Thread + "\x00" + norm))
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
	if prev, ok := m.ledger(key); ok {
		switch prev.State {
		case SendSent:
			return refuse(fmt.Errorf("%w: an identical message went to %s %s ago", ErrDuplicateSend, o.Target, humanAge(time.Since(prev.At))))
		case SendPending, SendUnknown:
			delivered, known := m.lookUp(ctx, o, prev.At)
			switch {
			case !known:
				return refuse(fmt.Errorf("%w: an identical message to %s may already have gone at %s, and there is no way to check; "+
					"ask the person or look before sending it again", ErrUnknownOutcome, o.Target, prev.At.Format(time.RFC3339)))
			case delivered:
				p.write(SendSent)
				return refuse(fmt.Errorf("%w: an identical message reached %s at %s", ErrDuplicateSend, o.Target, prev.At.Format(time.RFC3339)))
			}
		}
	}
	if why, dup := m.recentlySaid(o.Target, o.Text, o.Producer == ProducerNotice); dup {
		return refuse(fmt.Errorf("%w: %s", ErrDuplicateSend, why))
	}
	p.write(SendPending)
	return p, nil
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
