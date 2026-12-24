package comms

import (
	"context"
	"math/rand/v2"
	"sync"
	"time"
	"unicode/utf8"
)

// Pacing is how a chat channel delivers conversational text to a person who is
// not the operator, so that it reads as a person on the operator's team
// writing it rather than a program: a beat before it starts and "typing…" for a
// time that fits what is sent. It changes how a message is delivered, never what it says.
//
// The numbers are a person's, not a benchmark's:
//   - A cold message waits ColdPause (someone picks up the phone); one in a
//     conversation that is already flowing waits WarmPause (they are looking
//     at it).
//   - Typing lasts len(text)/TypingCPS, at least MinTyping (nobody sends a
//     word instantly after "typing…" flashes) and at most MaxTyping. The cap is
//     what makes the pacing safe: a 600-character reply that took a minute to
//     "type" would be worse than a bot, and a presence indicator the bridge set
//     once is only trusted by WhatsApp for about ten seconds.
type Pacing struct {
	Enabled    bool
	ColdPause  time.Duration // before the first words of a message with no conversation going
	WarmPause  time.Duration // before words in a conversation that is flowing
	WarmWindow time.Duration // how recently the person wrote for the conversation to count as flowing
	TypingCPS  float64       // characters typed per second
	MinTyping  time.Duration
	MaxTyping  time.Duration
}

// DefaultPacing is on, and tuned to a person typing on a phone who is not in a
// hurry: 2s to pick the conversation up cold, 0.8s when it is flowing (the
// person wrote within the last minute), 7 characters a second, never typing for
// less than 0.8s or more than 8s.
func DefaultPacing() Pacing {
	return Pacing{
		Enabled:    true,
		ColdPause:  2 * time.Second,
		WarmPause:  800 * time.Millisecond,
		WarmWindow: time.Minute,
		TypingCPS:  7,
		MinTyping:  800 * time.Millisecond,
		MaxTyping:  8 * time.Second,
	}
}

// normalized fills a zero or nonsensical field from the defaults, so a config
// that names one number still gets a working pacer.
func (p Pacing) normalized() Pacing {
	d := DefaultPacing()
	if p.ColdPause < 0 {
		p.ColdPause = d.ColdPause
	}
	if p.WarmPause < 0 {
		p.WarmPause = d.WarmPause
	}
	if p.WarmWindow <= 0 {
		p.WarmWindow = d.WarmWindow
	}
	if p.TypingCPS <= 0 {
		p.TypingCPS = d.TypingCPS
	}
	if p.MinTyping < 0 {
		p.MinTyping = d.MinTyping
	}
	if p.MaxTyping <= 0 {
		p.MaxTyping = d.MaxTyping
	}
	if p.MaxTyping < p.MinTyping {
		p.MaxTyping = p.MinTyping
	}
	return p
}

// TypingIndicator is the optional capability of a channel that can show
// "typing…" in a chat. A channel without it is paced by the pause alone.
type TypingIndicator interface {
	SetTyping(ctx context.Context, target string, typing bool) error
}

type unpacedKey struct{}

// WithoutPacing marks ctx so that a send made with it is delivered at once. For
// the rare caller that must not wait, such as a message the person is blocked on.
func WithoutPacing(ctx context.Context) context.Context {
	return context.WithValue(ctx, unpacedKey{}, true)
}

// Pacer paces and orders deliveries. Safe for concurrent use. Now, Sleep and
// Jitter are injectable so that tests never wait for real.
type Pacer struct {
	cfg Pacing

	// Now is the clock; Sleep waits d or returns ctx's error as soon as ctx
	// ends; Jitter returns a value in [0,1) used to vary pauses by ±15%, so two
	// replies are not timed identically.
	Now    func() time.Time
	Sleep  func(ctx context.Context, d time.Duration) error
	Jitter func() float64

	mu      sync.Mutex
	inbound map[string]time.Time
	lanes   map[string]*lane
}

// lane is one chat's turn-taker: a one-slot semaphore, so waiting honours a
// context, and a count of who holds or waits for it so the entry can go.
type lane struct {
	slot chan struct{}
	refs int
}

// NewPacer returns a Pacer on the real clock.
func NewPacer(cfg Pacing) *Pacer {
	return &Pacer{
		cfg:     cfg.normalized(),
		Now:     time.Now,
		Sleep:   sleepCtx,
		Jitter:  rand.Float64,
		inbound: map[string]time.Time{},
		lanes:   map[string]*lane{},
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Config is the pacing in force.
func (p *Pacer) Config() Pacing { return p.cfg }

// NoteInbound records that the person in chat has just written, which makes the
// conversation count as flowing. It never touches a delivery in progress: a
// newer message from the person while KARMAX is "typing" does not cancel what
// is being sent.
func (p *Pacer) NoteInbound(chat string) {
	now := p.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.inbound[chat] = now
	if len(p.inbound) > 1024 {
		for k, t := range p.inbound {
			if now.Sub(t) > p.cfg.WarmWindow {
				delete(p.inbound, k)
			}
		}
	}
}

// Queued is how many deliveries hold or wait for chat's turn.
func (p *Pacer) Queued(chat string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if l := p.lanes[chat]; l != nil {
		return l.refs
	}
	return 0
}

func (p *Pacer) flowing(chat string) bool {
	p.mu.Lock()
	t, ok := p.inbound[chat]
	p.mu.Unlock()
	return ok && p.Now().Sub(t) <= p.cfg.WarmWindow
}

// acquire takes chat's turn, or returns ctx's error. The returned func gives
// it back.
func (p *Pacer) acquire(ctx context.Context, chat string) (func(), error) {
	p.mu.Lock()
	l := p.lanes[chat]
	if l == nil {
		l = &lane{slot: make(chan struct{}, 1)}
		p.lanes[chat] = l
	}
	l.refs++
	p.mu.Unlock()

	release := func() {
		p.mu.Lock()
		l.refs--
		if l.refs == 0 {
			delete(p.lanes, chat)
		}
		p.mu.Unlock()
	}
	select {
	case l.slot <- struct{}{}:
		return func() { <-l.slot; release() }, nil
	case <-ctx.Done():
		release()
		return nil, ctx.Err()
	}
}

// StoppedError says a paced delivery ended during its pause or typing — the
// daemon is stopping, the caller gave up, or the chat's queue did not clear in
// time — and nothing was sent. It is not a fault of the channel or of the
// address, so it is not alerted on.
type StoppedError struct{ Cause error }

func (e *StoppedError) Error() string {
	return "delivery stopped before it was sent: " + e.Cause.Error()
}
func (e *StoppedError) Unwrap() error { return e.Cause }

// laneWait bounds how long a delivery waits for the chat's earlier ones.
const laneWait = 90 * time.Second

// MaxPacedDelay is the longest a paced delivery can hold a send before the
// message is handed to the transport: waiting for the chat's turn, the pause,
// typing, and the presence call that starts it (each presence call is cut at
// presenceCallMax). Callers that wait on a send, and the in-flight duplicate
// guard, must outlast it plus the transport's own send timeout.
func (p *Pacer) MaxPacedDelay() time.Duration {
	pause := p.cfg.ColdPause
	if p.cfg.WarmPause > pause {
		pause = p.cfg.WarmPause
	}
	pause = pause * 115 / 100 // jitter
	return laneWait + pause + presenceCallMax + p.cfg.MaxTyping
}

// presenceCallMax is the longest a single typing on/off call may take.
const presenceCallMax = 3 * time.Second

// Delivery is one message to hand to a chat.
type Delivery struct {
	Chat   string // the chat's key: what orders deliveries and what NoteInbound is told
	Target string // where typing is shown; Chat when empty
	Text   string
	Paced  bool // false for a file, a notice, or the operator's own chat: sent at once, but still in order
	// Stop, when set, ends the pause and typing of a paced delivery when it is
	// done (the daemon stopping). It never reaches an unpaced send or a message
	// already handed to the transport.
	Stop   context.Context
	Typing TypingIndicator // optional
	// Send puts the message on the wire, once, whole.
	Send func(ctx context.Context, text string) error
}

func (d Delivery) target() string {
	if d.Target != "" {
		return d.Target
	}
	return d.Chat
}

// Exclusive runs fn holding chat's turn, so something that is not text — a file,
// a quoted reply — goes out in order with the text around it.
func (p *Pacer) Exclusive(ctx context.Context, chat string, fn func(ctx context.Context) error) error {
	release, err := p.acquire(ctx, chat)
	if err != nil {
		return err
	}
	defer release()
	return fn(ctx)
}

// Deliver hands d.Text to the chat, exactly as given. Deliveries to one chat
// run one at a time, in the order they got their turn, so two overlapping
// sends never interleave.
//
// pause is the wait before a message starts: ColdPause, or WarmPause when the
// person wrote recently.
func (p *Pacer) pause(chat string) time.Duration {
	d := p.cfg.WarmPause
	if !p.flowing(chat) {
		d = p.cfg.ColdPause
	}
	return p.jittered(d)
}

// TypingFor is how long "typing…" shows for text, within [MinTyping, MaxTyping].
func (p *Pacer) TypingFor(text string) time.Duration {
	n := utf8.RuneCountInString(text)
	d := time.Duration(float64(n) / p.cfg.TypingCPS * float64(time.Second))
	d = p.jittered(d)
	if d < p.cfg.MinTyping {
		d = p.cfg.MinTyping
	}
	if d > p.cfg.MaxTyping {
		d = p.cfg.MaxTyping
	}
	return d
}

func (p *Pacer) jittered(d time.Duration) time.Duration {
	if p.Jitter == nil || d <= 0 {
		return d
	}
	return time.Duration(float64(d) * (1 + (p.Jitter()-0.5)*0.3))
}

// A paced delivery first waits its pause, shows typing for as long as the text
// would take to type, sends, and clears typing — on success, on a failed send,
// and when it is stopped. If it is stopped before the message is handed over,
// nothing is sent and the error is a *StoppedError. Once handed over the send
// runs to completion on a context that no longer follows the caller or Stop.
func (p *Pacer) Deliver(ctx context.Context, d Delivery) error {
	if !d.Paced || !p.cfg.Enabled || ctx.Value(unpacedKey{}) != nil {
		release, err := p.acquire(ctx, d.Chat)
		if err != nil {
			return err
		}
		defer release()
		if err := AtWire(ctx); err != nil {
			return err
		}
		return d.Send(ctx, d.Text)
	}

	// Already stopped: decided here, not left to the timing of the cancel
	// propagating below.
	if d.Stop != nil && d.Stop.Err() != nil {
		return &StoppedError{Cause: d.Stop.Err()}
	}
	pctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if d.Stop != nil {
		defer context.AfterFunc(d.Stop, cancel)()
	}
	waitCtx, cancelWait := context.WithTimeout(pctx, laneWait)
	release, err := p.acquire(waitCtx, d.Chat)
	cancelWait()
	if err != nil {
		return &StoppedError{Cause: err}
	}
	defer release()

	if err := p.Sleep(pctx, p.pause(d.Chat)); err != nil {
		return &StoppedError{Cause: err}
	}
	if d.Typing != nil {
		// Presence is cosmetic: failing to show it never fails or delays a send
		// beyond presenceCallMax.
		_ = d.Typing.SetTyping(pctx, d.target(), true)
		// Cleared on every way out, with a context of its own: pctx may be the
		// very thing that ended.
		defer func() {
			clearCtx, c := context.WithTimeout(context.WithoutCancel(ctx), presenceCallMax)
			defer c()
			_ = d.Typing.SetTyping(clearCtx, d.target(), false)
		}()
	}
	if err := p.Sleep(pctx, p.TypingFor(d.Text)); err != nil {
		return &StoppedError{Cause: err}
	}
	if err := pctx.Err(); err != nil {
		return &StoppedError{Cause: err}
	}
	if err := AtWire(ctx); err != nil {
		return err
	}
	return d.Send(context.WithoutCancel(ctx), d.Text)
}
