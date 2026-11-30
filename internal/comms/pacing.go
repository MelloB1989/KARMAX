package comms

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Pacing is how a chat channel delivers conversational text to a person who is
// not the operator, so that it reads as a person on the operator's team
// writing it rather than a program: a beat before it starts, "typing…" for a
// time that fits what is sent, a long reply as the few messages a person would
// send. It changes how a message is delivered, never what it says.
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
//   - MaxParts bounds how many messages a long reply becomes, so a wall of text
//     is never turned into a flood of twenty.
type Pacing struct {
	Enabled    bool
	ColdPause  time.Duration // before the first words of a message with no conversation going
	WarmPause  time.Duration // before words in a conversation that is flowing, and between parts
	WarmWindow time.Duration // how recently the person wrote for the conversation to count as flowing
	TypingCPS  float64       // characters typed per second
	MinTyping  time.Duration
	MaxTyping  time.Duration
	MaxParts   int // a longer reply is cut into this many; the rest goes in the last
}

// DefaultPacing is on, and tuned to a person typing on a phone who is not in a
// hurry: 2s to pick the conversation up cold, 0.8s when it is flowing (the
// person wrote within the last minute), 7 characters a second, never typing for
// less than 0.8s or more than 8s, and at most 4 messages per reply.
func DefaultPacing() Pacing {
	return Pacing{
		Enabled:    true,
		ColdPause:  2 * time.Second,
		WarmPause:  800 * time.Millisecond,
		WarmWindow: time.Minute,
		TypingCPS:  7,
		MinTyping:  800 * time.Millisecond,
		MaxTyping:  8 * time.Second,
		MaxParts:   4,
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
	if p.MaxParts <= 0 {
		p.MaxParts = d.MaxParts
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

// Delivery is one message to hand to a chat.
type Delivery struct {
	Chat   string // the chat's key: what orders deliveries and what inbound is noted under
	Target string // where typing is shown; Chat when empty
	Text   string
	Paced  bool            // false for a file, a notice, or the operator's own chat: sent at once, but still in order
	Typing TypingIndicator // optional
	// Send puts one part on the wire. It is called once per part, in order.
	Send func(ctx context.Context, part string) error
}

// pause is the wait before a part starts. The first part of a reply waits
// ColdPause unless the person wrote recently; every later part is a person
// already mid-reply and waits WarmPause.
func (p *Pacer) pause(chat string, first bool) time.Duration {
	d := p.cfg.WarmPause
	if first && !p.flowing(chat) {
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

func (d Delivery) target() string {
	if d.Target != "" {
		return d.Target
	}
	return d.Chat
}

// Deliver hands d.Text to the chat. Deliveries to one chat run one at a time,
// in the order they got their turn, so two overlapping sends never interleave.
//
// A paced delivery is cut into parts (SplitParts), and before each part waits
// its pause, shows typing for as long as the part would take to type, sends it,
// and clears typing — on success, on a failed send, and when ctx ends. If ctx
// ends before a part is sent, that part and the rest are not sent and the error
// says how many went: a part is sent whole or not at all.
func (p *Pacer) Deliver(ctx context.Context, d Delivery) error {
	release, err := p.acquire(ctx, d.Chat)
	if err != nil {
		return err
	}
	defer release()

	if !d.Paced || !p.cfg.Enabled || ctx.Value(unpacedKey{}) != nil {
		return d.Send(ctx, d.Text)
	}

	parts := SplitParts(d.Text, p.cfg.MaxParts)
	for i, part := range parts {
		if err := p.deliverPart(ctx, d, part, i == 0); err != nil {
			if ctx.Err() != nil {
				return fmt.Errorf("stopped after %d of %d parts: %w", i, len(parts), err)
			}
			return err
		}
	}
	return nil
}

func (p *Pacer) deliverPart(ctx context.Context, d Delivery, part string, first bool) error {
	if err := p.Sleep(ctx, p.pause(d.Chat, first)); err != nil {
		return err
	}
	if d.Typing != nil {
		// Presence is cosmetic: failing to show it never fails or delays a send.
		_ = d.Typing.SetTyping(ctx, d.target(), true)
		// Cleared on every way out, with a context of its own: ctx may be the
		// very thing that ended.
		defer func() {
			clearCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer cancel()
			_ = d.Typing.SetTyping(clearCtx, d.target(), false)
		}()
	}
	if err := p.Sleep(ctx, p.TypingFor(part)); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return d.Send(ctx, part)
}

// SplitParts cuts a reply into the messages a person would send. It splits at
// paragraph boundaries; a single long paragraph is split at sentence
// boundaries. A code block, a list (with the line that introduces it) and a
// URL are never cut. More than max parts: the first max-1 stay and the rest
// goes as one. Joining the parts with a blank line gives back the text.
func SplitParts(text string, max int) []string {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	if max < 1 {
		max = 1
	}
	blocks := paragraphBlocks(text)
	if len(blocks) == 1 && !blocks[0].atomic && utf8.RuneCountInString(blocks[0].text) > sentenceSplitMin {
		parts := sentenceParts(blocks[0].text)
		blocks = blocks[:0]
		for _, s := range parts {
			blocks = append(blocks, block{text: s})
		}
	}
	parts := make([]string, 0, len(blocks))
	for _, b := range blocks {
		parts = append(parts, b.text)
	}
	if len(parts) > max {
		tail := strings.Join(parts[max-1:], "\n\n")
		parts = append(parts[:max-1:max-1], tail)
	}
	return parts
}

const (
	// A paragraph shorter than this is one message however many sentences it has.
	sentenceSplitMin = 280
	// A part made of sentences is cut once it has this many characters, and a
	// tail shorter than sentenceTailMin joins the part before it.
	sentenceTarget  = 160
	sentenceTailMin = 60
)

type block struct {
	text   string
	atomic bool // a code block or list: never cut further
}

// paragraphBlocks groups text into blocks at blank lines, keeping together
// what must not be cut: a fenced code block (blank lines inside it included),
// the items of a list, and a line ending in a colon with what follows it.
func paragraphBlocks(text string) []block {
	var blocks []block
	var cur []string
	curList, inFence := false, false
	flush := func() {
		if len(cur) == 0 {
			return
		}
		blocks = append(blocks, block{text: strings.TrimRight(strings.Join(cur, "\n"), "\n"), atomic: curList})
		cur, curList = nil, false
	}
	var pendingBlank bool
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if inFence {
			cur = append(cur, line)
			if strings.HasPrefix(trimmed, "```") {
				inFence = false
			}
			continue
		}
		if trimmed == "" {
			pendingBlank = true
			continue
		}
		fence := strings.HasPrefix(trimmed, "```")
		item := isListItem(trimmed)
		if pendingBlank && len(cur) > 0 {
			// A blank line ends a paragraph — unless the next line is another
			// item of the same list, or the paragraph only introduces what follows.
			continuesList := curList && item
			introduces := strings.HasSuffix(strings.TrimSpace(cur[len(cur)-1]), ":")
			if continuesList {
				cur = append(cur, "")
			} else if introduces {
				cur = append(cur, "")
			} else {
				flush()
			}
		}
		pendingBlank = false
		if item || fence {
			curList = true
		}
		if fence {
			inFence = true
		}
		cur = append(cur, line)
	}
	flush()
	return blocks
}

func isListItem(trimmed string) bool {
	if len(trimmed) >= 2 && strings.ContainsRune("-*•", rune(trimmed[0])) && trimmed[1] == ' ' {
		return true
	}
	if strings.HasPrefix(trimmed, "• ") {
		return true
	}
	i := 0
	for i < len(trimmed) && trimmed[i] >= '0' && trimmed[i] <= '9' {
		i++
	}
	return i > 0 && i < 4 && i+1 < len(trimmed) && (trimmed[i] == '.' || trimmed[i] == ')') && trimmed[i+1] == ' '
}

var abbreviations = map[string]bool{
	"e.g.": true, "i.e.": true, "etc.": true, "vs.": true, "mr.": true, "mrs.": true,
	"ms.": true, "dr.": true, "no.": true, "approx.": true,
}

// sentenceParts cuts one paragraph at sentence ends: a ".", "!" or "?" followed
// by whitespace, outside an inline code span and not after a common
// abbreviation. Because it cuts only at whitespace, it never cuts inside a URL.
func sentenceParts(s string) []string {
	var sentences []string
	start, inCode := 0, false
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '`':
			inCode = !inCode
		case '.', '!', '?':
			if inCode || i+1 >= len(s) {
				continue
			}
			// Closing quotes and brackets stay with their sentence.
			j := i + 1
			for j < len(s) && strings.ContainsRune(`"')]*_`, rune(s[j])) {
				j++
			}
			if j >= len(s) || (s[j] != ' ' && s[j] != '\n') {
				continue
			}
			word := s[start : i+1]
			if k := strings.LastIndexAny(word, " \n"); k >= 0 {
				word = word[k+1:]
			}
			if abbreviations[strings.ToLower(word)] {
				continue
			}
			sentences = append(sentences, strings.TrimSpace(s[start:j]))
			start = j
			i = j - 1
		}
	}
	if rest := strings.TrimSpace(s[start:]); rest != "" {
		sentences = append(sentences, rest)
	}

	var parts []string
	var cur string
	for _, sent := range sentences {
		if cur == "" {
			cur = sent
		} else {
			cur += " " + sent
		}
		if utf8.RuneCountInString(cur) >= sentenceTarget {
			parts = append(parts, cur)
			cur = ""
		}
	}
	if cur != "" {
		if n := len(parts); n > 0 && utf8.RuneCountInString(cur) < sentenceTailMin {
			parts[n-1] += " " + cur
		} else {
			parts = append(parts, cur)
		}
	}
	return parts
}
