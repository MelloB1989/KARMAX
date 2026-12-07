package voice

import (
	"context"
	"strings"
	"sync"
	"time"
	"unicode"

	"go.uber.org/zap"
)

// Screening: what the caller says is judged before anything acts on it.
//
// An integration whose brain screens streams the caller's words as they are transcribed
// ("hearing"). While the assistant talks, each new chunk is judged at once and the verdict says
// whether to stop for it; a finished turn is answered only if it was meant for the assistant, and
// held a moment if the speaker stopped mid-sentence. Talk near the phone that is not for the
// assistant neither cuts it off nor gets a reply.
//
//	integration → brain: {"type":"hearing", "seq", "text", "speaking"}
//	brain → integration: {"type":"hello", "screens":true, "steady"} — once, before the greeting
//	                     {"type":"verdict", "seq", "stop"}  — per judged hearing
//	                     {"type":"ack", "for"}              — this utterance is being answered
//	                     {"type":"ignore", "for"}           — this utterance gets no reply
//
// A steady brain's reply is cut by its stop verdict and nothing else: the integration leaves the
// reply at full volume while a sound is judged, and a turn that finished while the reply was still
// playing ("speaking" on the utterance) is let go unless the verdict on its words is to stop.
//
// An utterance marked "tail" is words the transcriber delivered after their turn was sent. They
// join that turn, and a turn already being answered is answered again only if they change it.

const (
	// screenSettle is how long words must stop changing before they are judged while the assistant
	// is quiet; while it talks they are judged at once, since a stop decision waits on them.
	screenSettle = 150 * time.Millisecond
	// screenWait bounds how long a finished turn waits on a judgement of the same words already running.
	screenWait = 2 * time.Second
	// screenTimeout bounds one judgement.
	screenTimeout = 3 * time.Second
	// holdUnfinished is how long a turn judged unfinished waits for the caller to carry on; each new
	// word restarts it, up to holdMax.
	holdUnfinished = 1200 * time.Millisecond
	holdMax        = 8 * time.Second
	// maxOverheard bounds the side talk carried into the next answered turn.
	maxOverheard = 4
	// keepJudged is how many recent judgements are kept for reuse.
	keepJudged = 8
)

type heardMsg struct {
	seq      int64
	text     string
	speaking bool
}

type judged struct {
	key string
	v   Verdict
}

// screening is one call's judge: it coalesces hearings so one judgement runs at a time, on the newest words.
type screening struct {
	scr   Screener
	write func(wire)
	log   *zap.Logger
	ctx   context.Context

	mu       sync.Mutex
	pending  *heardMsg
	busy     bool
	inflight string
	settle   *time.Timer
	recent   []judged
	// talkedOver is what was last judged while the assistant spoke, so the next judgement knows which words are new.
	talkedOver string
	waiters    map[string][]chan Verdict
	overheard  []string
	// settled confirms a provisional utterance's words, releasing its reply.
	settled func(id int64)
	// steady lets go of a turn that finished over the reply unless its words stop the reply.
	steady bool
	// activity is signalled on every hearing, so a held turn knows the caller is still talking.
	activity chan struct{}
}

func newScreening(ctx context.Context, scr Screener, write func(wire), log *zap.Logger) *screening {
	return &screening{scr: scr, write: write, log: log, ctx: ctx,
		waiters: map[string][]chan Verdict{}, activity: make(chan struct{}, 1)}
}

// hear takes the caller's words so far.
func (s *screening) hear(m heardMsg) {
	if strings.TrimSpace(m.text) == "" {
		return
	}
	select {
	case s.activity <- struct{}{}:
	default:
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending = &m
	if s.busy {
		return
	}
	if s.settle != nil {
		s.settle.Stop()
	}
	if m.speaking {
		s.busy = true
		go s.run()
		return
	}
	s.settle = time.AfterFunc(screenSettle, s.kick)
}

func (s *screening) kick() {
	s.mu.Lock()
	if s.busy || s.pending == nil {
		s.mu.Unlock()
		return
	}
	s.busy = true
	s.mu.Unlock()
	s.run()
}

// run judges the newest words until none are waiting; words that arrived while the assistant was quiet settle first.
func (s *screening) run() {
	first := true
	for {
		s.mu.Lock()
		h := s.pending
		if h == nil || (!first && !h.speaking) {
			s.busy = false
			if h != nil {
				s.settle = time.AfterFunc(screenSettle, s.kick)
			}
			s.mu.Unlock()
			return
		}
		first = false
		s.pending = nil
		key := normWords(h.text)
		s.inflight = key
		over := append([]string(nil), s.overheard...)
		newest := ""
		if h.speaking {
			newest = wordsSince(h.text, s.talkedOver)
			s.talkedOver = h.text
		} else {
			s.talkedOver = ""
		}
		s.mu.Unlock()

		v := s.judge(Heard{Text: h.text, Speaking: h.speaking, Newest: newest, Overheard: over})

		s.mu.Lock()
		s.inflight = ""
		s.remember(key, v)
		s.mu.Unlock()
		s.write(wire{Type: "verdict", Seq: h.seq, Stop: h.speaking && v.Stop})
	}
}

// wordsSince is what text adds to before, or "" when it does not carry on from it. The words are
// compared without case or punctuation: a transcriber revises both as a sentence grows.
func wordsSince(text, before string) string {
	had := strings.Fields(normWords(before))
	if len(had) == 0 {
		return ""
	}
	fields := strings.Fields(text)
	n := 0
	for i, f := range fields {
		if n >= len(had) {
			return strings.Join(fields[i:], " ")
		}
		for _, w := range strings.Fields(normWords(f)) {
			if n >= len(had) || w != had[n] {
				return ""
			}
			n++
		}
	}
	return ""
}

func (s *screening) judge(h Heard) Verdict {
	if s.ctx.Err() != nil {
		return Verdict{Respond: true, Done: true}
	}
	// Not cancelled with the call: a judgement cut short reads as a failure to the judge's breaker.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(s.ctx), screenTimeout)
	defer cancel()
	return s.scr.Screen(ctx, h)
}

// remember stores a judgement and wakes anything waiting on it; mu must be held.
func (s *screening) remember(key string, v Verdict) {
	s.recent = append(s.recent, judged{key, v})
	if len(s.recent) > keepJudged {
		s.recent = s.recent[len(s.recent)-keepJudged:]
	}
	for _, ch := range s.waiters[key] {
		ch <- v
	}
	delete(s.waiters, key)
}

// verdictFor judges a finished turn, reusing the judgement of the same words when it already ran.
func (s *screening) verdictFor(text string) Verdict {
	key := normWords(text)
	s.mu.Lock()
	for i := len(s.recent) - 1; i >= 0; i-- {
		if s.recent[i].key == key {
			v := s.recent[i].v
			s.mu.Unlock()
			return v
		}
	}
	if s.inflight == key {
		ch := make(chan Verdict, 1)
		s.waiters[key] = append(s.waiters[key], ch)
		s.mu.Unlock()
		select {
		case v := <-ch:
			return v
		case <-time.After(screenWait):
			return Verdict{Respond: true, Done: true}
		}
	}
	if s.pending != nil && normWords(s.pending.text) == key {
		s.pending = nil
	}
	over := append([]string(nil), s.overheard...)
	s.mu.Unlock()
	v := s.judge(Heard{Text: text, Overheard: over})
	s.mu.Lock()
	s.remember(key, v)
	s.mu.Unlock()
	return v
}

func (s *screening) addOverheard(text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Late words of side talk replace the shorter version already kept.
	if n := len(s.overheard); n > 0 && strings.HasPrefix(text, s.overheard[n-1]) {
		s.overheard = s.overheard[:n-1]
	}
	s.overheard = append(s.overheard, text)
	if len(s.overheard) > maxOverheard {
		s.overheard = s.overheard[len(s.overheard)-maxOverheard:]
	}
}

func (s *screening) takeOverheard() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.overheard
	s.overheard = nil
	return out
}

// screenTurns judges each finished turn in order and hands on the ones the assistant should answer.
func (s *screening) screenTurns(in <-chan wire, accept func(wire, []string)) {
	var carry string
	var next *wire
	// last is the previous turn and whether it was taken up, which late words are judged against.
	var last string
	var lastTaken bool
	var lastID int64
	for {
		var m wire
		if next != nil {
			m, next = *next, nil
		} else {
			select {
			case <-s.ctx.Done():
				return
			case got, ok := <-in:
				if !ok {
					return
				}
				m = got
			}
		}
		text := strings.TrimSpace(m.Text)
		if text == "" {
			continue
		}
		// A held turn the caller carried on from joins the next one, unless the integration already joined them.
		if carry != "" {
			if !strings.Contains(normWords(text), normWords(carry)) {
				text = carry + " " + text
			}
			carry = ""
		}
		if m.Tail && carry == "" && last != "" {
			whole := last + " " + text
			if lastTaken {
				if v := s.judge(Heard{Text: whole, Before: last}); !v.Amends {
					s.log.Info("voice: late words change nothing", zap.Int64("id", m.ID), zap.String("heard", whole))
					s.write(wire{Type: "ignore", For: m.ID})
					if s.settled != nil {
						s.settled(lastID)
					}
					continue
				}
			}
			text = whole
		}
		last, lastTaken = text, false
		if s.steady && m.Speaking {
			if over := s.judge(Heard{Text: text, Speaking: true}); !over.Stop {
				s.log.Info("voice: talk over the reply did not stop it", zap.Int64("id", m.ID), zap.String("heard", text))
				s.addOverheard(text)
				s.write(wire{Type: "ignore", For: m.ID})
				continue
			}
		}
		v := s.verdictFor(text)
		if !v.Respond {
			s.log.Info("voice: not answering what was heard", zap.Int64("id", m.ID), zap.String("heard", text))
			s.addOverheard(text)
			s.write(wire{Type: "ignore", For: m.ID})
			continue
		}
		if !v.Done {
			s.log.Info("voice: holding an unfinished turn", zap.Int64("id", m.ID), zap.String("heard", text))
			if nm, ok := s.hold(in); ok {
				carry, next = text, &nm
				continue
			}
		}
		m.Text = text
		lastTaken, lastID = true, m.ID
		accept(m, s.takeOverheard())
	}
}

// hold waits for the caller to carry on from an unfinished turn; true with their next turn if they did.
func (s *screening) hold(in <-chan wire) (wire, bool) {
	select {
	case <-s.activity:
	default:
	}
	limit := time.Now().Add(holdMax)
	t := time.NewTimer(holdUnfinished)
	defer t.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return wire{}, false
		case m, ok := <-in:
			if !ok {
				return wire{}, false
			}
			return m, true
		case <-s.activity:
			if time.Until(limit) > holdUnfinished {
				t.Reset(holdUnfinished)
			}
		case <-t.C:
			return wire{}, false
		}
	}
}

func normWords(s string) string {
	return strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsSpace(r) {
			return unicode.ToLower(r)
		}
		return ' '
	}, s)), " ")
}
