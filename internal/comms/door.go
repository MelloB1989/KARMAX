package comms

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"go.uber.org/zap"
)

// The door: every message, file, thread post and call that leaves KARMAX
// leaves through Door, immediately before its provider is called, with the
// context of the turn that makes it. A scan test (door_test.go) lists every
// function that reaches a connector and fails on one outside the door.
//
// At the door a send that answers events (AnsweringFor) reserves them with
// the work record (SetAnswerCheck): it goes only when at least one is free or
// already its own speaker's; then the record is told what became of it
// (WhenSettled): sent, failed (nothing went: the event is free again) or
// unknown (the once-only rules decide: look first, never blindly twice).

// Way is how a send leaves.
type Way string

const (
	WayMessage Way = "message"
	WayFile    Way = "file"
	WayThread  Way = "thread"
	WayCall    Way = "call"
	WayTool    Way = "tool" // an integration's own send (Guarded): mail, calendar, a review
)

// Exit is one send at the door.
type Exit struct {
	Way                                    Way
	Service, Account, Target, Thread, Text string
	// Producer: a status notice (ProducerStatus, ProducerNotice) answers
	// nothing, whichever turn is open on its chat.
	Producer string
}

// Outcome is what became of a send.
type Outcome int

const (
	Sent Outcome = iota
	Failed
	Unknown
)

func (o Outcome) String() string {
	switch o {
	case Sent:
		return "sent"
	case Failed:
		return "failed"
	}
	return "unknown"
}

// OutcomeOf reads a provider's answer as the once-only ledger does (Done).
func OutcomeOf(err error) Outcome {
	switch {
	case err == nil:
		return Sent
	case errors.Is(err, ErrUnknownOutcome) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || timedOut(err):
		return Unknown
	}
	return Failed
}

// ErrNoEvent: a send made while a turn that answers events is open for its
// chat, but whose context names none. Refused in tests; live it is logged and
// checked as the open turn's.
var ErrNoEvent = errors.New("comms: a send in a turn that answers an event carries no event")

// Door lets one send out: send is the provider call, made with ctx.
//
// A call is written down in the once-only ledger here, for no path of its own
// does it: nobody is rung twice for the same words, through whichever line, and
// what a turn did (SendsOfTurn) names its calls too.
func Door(ctx context.Context, e Exit, send func(context.Context) error) error {
	if e.Way != WayCall {
		return throughDoor(ctx, e, send)
	}
	// A key of its own keeps it apart from a message with the same words.
	p, err := Begin(ctx, Outgoing{Service: e.Service, Account: e.Account, Target: e.Target, Thread: e.Thread,
		Text: e.Text, Producer: e.Producer, Key: "call:" + SendKeyOf(ctx), call: true})
	if err != nil {
		return err
	}
	err = throughDoor(p.Wire(ctx), e, send)
	p.Done(err)
	return err
}

func throughDoor(ctx context.Context, e Exit, send func(context.Context) error) error {
	ctx, slot, err := doorIn(ctx, e)
	if err != nil {
		return err
	}
	// The once-only ledger marks the claim as at the provider (Sending) only
	// now, past the answer check: a run that dies in the check never called the
	// provider, so its claim is still read as not reached and sent again.
	if p, _ := ctx.Value(wireKey{}).(*Pending); p != nil {
		if err := p.Sending(); err != nil {
			slot.settle(ctx, OutcomeOf(err))
			return err
		}
	}
	err = send(ctx)
	slot.settle(ctx, OutcomeOf(err))
	return err
}

type slotKey struct{}
type alongKey struct{}

// settleSlot gathers what the check wants told of the send's outcome.
type settleSlot struct {
	mu     sync.Mutex
	ledger string
	then   []func(context.Context, Outcome)
}

func (s *settleSlot) settle(ctx context.Context, o Outcome) {
	if s == nil {
		return
	}
	s.mu.Lock()
	then := s.then
	s.then = nil
	s.mu.Unlock()
	for _, f := range then {
		f(context.WithoutCancel(ctx), o)
	}
}

// WhenSettled, called by an AnswerCheck that reserved, has f told what
// became of the send. Outside the door it does nothing.
func WhenSettled(ctx context.Context, f func(context.Context, Outcome)) {
	if s, _ := ctx.Value(slotKey{}).(*settleSlot); s != nil {
		s.mu.Lock()
		s.then = append(s.then, f)
		s.mu.Unlock()
	}
}

// LedgerKeyOf is the once-only ledger's key of the send being checked; ""
// when the ledger is off or the send is not written down.
func LedgerKeyOf(ctx context.Context) string {
	if s, _ := ctx.Value(slotKey{}).(*settleSlot); s != nil {
		return s.ledger
	}
	return ""
}

// Along: the send answers several events, at least one of them the
// speaker's; the check may take along one that nobody has answered yet, since
// the person reads one answer to them all (the turn names which).
func Along(ctx context.Context) bool { v, _ := ctx.Value(alongKey{}).(bool); return v }

// carried are the turns that answer events, by the chat they answer in, for
// a send that lost its turn's context on the way (Carry).
var carried = struct {
	sync.Mutex
	by map[string][]Answering
}{by: map[string][]Answering{}}

// Carry records, until release, that ctx's turn answers its events in the
// chats targets: a send to one of them that names no event is that turn's.
func Carry(ctx context.Context, targets ...string) (release func()) {
	a, ok := AnsweringOf(ctx)
	if !ok {
		return func() {}
	}
	if a.Turn == "" {
		a.Turn = TurnOf(ctx)
	}
	var keys []string
	carried.Lock()
	for _, t := range targets {
		if t = strings.TrimSpace(t); t != "" {
			carried.by[t] = append(carried.by[t], a)
			keys = append(keys, t)
		}
	}
	carried.Unlock()
	return func() {
		carried.Lock()
		defer carried.Unlock()
		for _, t := range keys {
			list := carried.by[t]
			for i := range list {
				if list[i].Turn == a.Turn && slicesEqual(list[i].Events, a.Events) {
					list = append(list[:i], list[i+1:]...)
					break
				}
			}
			if len(list) == 0 {
				delete(carried.by, t)
			} else {
				carried.by[t] = list
			}
		}
	}
}

func slicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func carriedFor(e Exit) (Answering, bool) {
	carried.Lock()
	defer carried.Unlock()
	for chat, list := range carried.by {
		if len(list) > 0 && SameChat(chat, e) {
			return list[len(list)-1], true
		}
	}
	return Answering{}, false
}

// strictDoor refuses what is only logged live; on under go test.
var strictDoor = testing.Testing()

func doorLog() *zap.Logger {
	if m := defaultManager.Load(); m != nil && m.log != nil {
		return m.log
	}
	return zap.NewNop()
}

// doorIn reserves what the send answers; the slot settles it.
func doorIn(ctx context.Context, e Exit) (context.Context, *settleSlot, error) {
	f := answerCheck.Load()
	if f == nil {
		return ctx, nil, nil
	}
	ctx = context.WithValue(ctx, exitKey{}, e)
	a, ok := AnsweringOf(ctx)
	// Who speaks comes from the sender. Only the agent's own reply (no
	// producer) can be a turn's that lost its context on the way; a task's
	// result, a loop's post or a notice is never the open turn's.
	if !ok && e.Producer == "" {
		if c, open := carriedFor(e); open {
			if strictDoor {
				return ctx, nil, fmt.Errorf("%w (%s to %s; the turn %s answers %s)", ErrNoEvent, e.Way, e.Target, c.Turn, strings.Join(c.Events, ", "))
			}
			doorLog().Warn("a send in a turn that answers an event names none; it is checked as that turn's",
				zap.String("way", string(e.Way)), zap.String("turn", c.Turn), zap.Strings("events", c.Events))
			a, ok = c, true
		}
	}
	if !ok {
		// It answers nothing: the check is still asked, with no event, so
		// that nothing leaves unseen.
		may, by, _, err := (*f)(ctx, "", "", e.Text)
		if err != nil {
			return ctx, nil, err
		}
		if !may {
			return ctx, nil, fmt.Errorf("%w: held back by %s", ErrAnswered, by)
		}
		return ctx, nil, nil
	}
	turn := a.Turn
	if turn == "" {
		turn = TurnOf(ctx)
	}
	who := a.Who
	if turn != "" {
		who += "#" + turn // the speaker and its turn (workclaim.Speak)
	}
	slot := &settleSlot{}
	if p, _ := ctx.Value(wireKey{}).(*Pending); p != nil {
		slot.ledger = p.key
	}
	cctx := context.WithValue(ctx, slotKey{}, slot)
	var lost []error
	var rest []string
	won := 0
	for _, ev := range a.Events {
		may, by, said, err := (*f)(cctx, ev, who, e.Text)
		switch {
		case err != nil:
			lost = append(lost, err)
		case may:
			won++
		default:
			rest = append(rest, ev)
			lost = append(lost, fmt.Errorf("%w: %s was answered by %s: %q. Send nothing about it", ErrAnswered, ev, by, said))
		}
	}
	if won == 0 {
		slot.settle(ctx, Failed) // nothing was reserved, but a check may have begun to
		return ctx, nil, errors.Join(lost...)
	}
	along := context.WithValue(cctx, alongKey{}, true)
	for _, ev := range rest {
		_, _, _, _ = (*f)(along, ev, who, e.Text)
	}
	return ctx, slot, nil
}

// SendContext is Send with the turn's context, which says what the message
// answers (AnsweringFor) and which turn sends it.
func (m *Manager) SendContext(ctx context.Context, channelID, target, content string) error {
	return m.sendFrom(ctx, "", channelID, target, content)
}

// SendFromContext is SendFrom with the turn's context.
func (m *Manager) SendFromContext(ctx context.Context, producer, channelID, target, content string) error {
	return m.sendFrom(ctx, producer, channelID, target, content)
}

// SendConversationContext is SendConversation with the turn's context.
func (m *Manager) SendConversationContext(ctx context.Context, producer, channelID, target, content string) error {
	return m.sendFrom(context.WithValue(ctx, conversationalKey{}, true), producer, channelID, target, content)
}

// AtDoor: ctx is a send's at the door, which settles what the check reserves
// (WhenSettled). A check asked anywhere else is answered at once.
func AtDoor(ctx context.Context) bool { s, _ := ctx.Value(slotKey{}).(*settleSlot); return s != nil }

// WireLimit is how long a claim may wait at the wire before it is taken as
// never sent (once.go).
const WireLimit = wireLimit

// LookAgain is what became of the send keyed key whose run stopped before
// it was settled, looked up as the ledger's sweep does: the ledger first,
// then the provider (SentChecker). known is false while its run still runs
// or when nothing can tell; then it is never sent again blindly. A send the
// provider does not have is cleared from the ledger, so that the operator is
// not told of it as unknown.
func LookAgain(ctx context.Context, key string) (sent, known bool) {
	m := defaultManager.Load()
	if m == nil || key == "" || m.store == nil || !SendOnce() {
		return false, false
	}
	r, found := m.ledger(key)
	switch {
	case !found:
		return false, true // a failed send is dropped from the ledger
	case r.State == SendSent:
		return true, true
	case r.State == SendPending && m.runAlive(r.Owner):
		return false, false
	}
	delivered, known := m.lookUp(ctx, Outgoing{Service: r.Service, Account: r.Account, Target: r.Target, Text: r.Text, Key: r.Key}, r.At)
	switch {
	case !known:
		return false, false
	case delivered:
		r.State = SendSent
		m.settle(key, r, false, identicalWindow)
	default:
		_, _ = m.store.KVDeleteIf(sendsGroup, key, r.Claim)
	}
	return delivered, true
}

// Stopped ends this manager's run as a stopped process's ends: its claims
// are no longer held by a live run. For a process that stops, and for tests
// of one that dies.
func (m *Manager) Stopped() {
	if m == nil || m.store == nil || m.run.id == "" {
		return
	}
	localRuns.Delete(m.run.id)
	_ = m.store.KVDelete(runsGroup, m.run.id)
}
