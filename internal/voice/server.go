package voice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"go.uber.org/zap"
)

// The conversation server: one WebSocket per call, text both ways.
//
// An integration connects when a call goes live, sends start, then one
// utterance per settled thing the caller said; it is told what to say back.
// Utterances carry an id and replies say which id they answer, so a reply to
// something the caller has already moved past is recognisable as stale on
// both sides. A reply with no id is the brain speaking of its own accord.
// The protocol is deliberately small — anything a future integration needs
// beyond this earns its way in as a field, not a second socket.

const (
	readLimit = 1 << 20
	// An outbound call sends start only once answered, so this must outlast the ring.
	handshakeTimeout = 2 * time.Minute
	// maxCall bounds one conversation. A call nobody hangs up costs money for
	// as long as it runs.
	maxCall = 10 * time.Minute
)

// Message is one message of the conversation standard, in either direction:
// what an integration and the brain say to each other about a call, in text.
//
// From the integration: "start" (once, first), "hearing" (words so far in a
// turn still being spoken), "utterance" (a turn it takes as finished) and
// "settled" (a provisional utterance's words are confirmed) and "unheard" (the
// reply to an utterance was cut off or never played). From the brain:
// "hello", "ack", "verdict", "ignore", "say", "flush" and "hangup". An
// integration that does its own turn-taking sends only "start" and
// "utterance" and reads only "say", "flush" and "hangup".
type Message struct {
	Type        string `json:"type"`
	CallID      string `json:"call_id,omitempty"`
	Peer        string `json:"peer,omitempty"`
	PeerName    string `json:"peer_name,omitempty"`
	Language    string `json:"language,omitempty"`
	Direction   string `json:"direction,omitempty"`
	Text        string `json:"text,omitempty"`
	Reason      string `json:"reason,omitempty"`
	ID          int64  `json:"id,omitempty"`
	For         int64  `json:"for,omitempty"`
	Interrupted bool   `json:"interrupted,omitempty"`
	// TTSTags on start says the voice performs inline audio tags.
	TTSTags bool `json:"tts_tags,omitempty"`
	// More marks a say that joins the reply's speech stream rather than starting it.
	More bool `json:"more,omitempty"`
	// Brief is what an outbound call is for, sent on start.
	Brief string `json:"brief,omitempty"`
	// VoiceName on start is what the voice is called.
	VoiceName string `json:"voice_name,omitempty"`
	// Seq numbers a hearing and names the one a verdict judges; Speaking says the assistant was
	// mid-reply, on a hearing when its words were heard and on an utterance when it was taken as finished.
	Seq      int64 `json:"seq,omitempty"`
	Speaking bool  `json:"speaking,omitempty"`
	// Screens on hello says this brain judges hearings; Stop on a verdict says to stop talking.
	Screens bool `json:"screens,omitempty"`
	// Steady on hello asks that the reply be left at full volume until a verdict stops it.
	Steady bool `json:"steady,omitempty"`
	Stop   bool `json:"stop,omitempty"`
	// Tail marks an utterance of late-transcribed words ending the previous one.
	Tail bool `json:"tail,omitempty"`
	// Provisional marks an utterance taken before its transcript caught up; its reply is held until
	// a "settled" for it, late words that change nothing, or settleWait.
	Provisional bool `json:"provisional,omitempty"`
	// Provider on start names the integration the call came through, and
	// Unverified says it cannot vouch for Peer (a telephone caller ID can be
	// forged): such a caller is never taken for the operator.
	Provider   string `json:"provider,omitempty"`
	Unverified bool   `json:"unverified,omitempty"`
	// Speaker on an utterance or hearing names who said it, on a line several people share (a
	// meeting); the integration also writes it in front of Text, so a brain that ignores it still knows.
	Speaker string `json:"speaker,omitempty"`
	// Participants on an utterance or hearing is how many are on the line, the assistant included,
	// when the integration can tell (a meeting's people count); 0 when it cannot.
	Participants int `json:"participants,omitempty"`

	overheard []string
}

// wire is Message under the name this package grew up with.
type wire = Message

// Line is one call as its integration presents it: the standard's messages in
// and out, however they travel. wacli's is a websocket carrying them as JSON;
// an integration with its own transport (a telephony provider's socket, an
// HTTP request per turn) translates to and from them in its own Line.
type Line interface {
	// Read is the next message from the integration. ErrMalformed is one that
	// could not be understood, and the conversation goes on; any other error
	// ends it.
	Read(ctx context.Context) (Message, error)
	// Write sends one message to the integration. Serve never calls it from
	// two goroutines at once.
	Write(ctx context.Context, m Message) error
	// Close ends the line. Serve always calls it.
	Close()
}

// ErrMalformed is a message a Line received and could not understand.
var ErrMalformed = errors.New("voice: malformed message")

// WebSocketLine is a Line over a websocket that carries the standard's
// messages as JSON text frames.
func WebSocketLine(conn *websocket.Conn) Line {
	conn.SetReadLimit(readLimit)
	return wsLine{conn}
}

type wsLine struct{ conn *websocket.Conn }

func (l wsLine) Read(ctx context.Context) (Message, error) {
	for {
		kind, data, err := l.conn.Read(ctx)
		if err != nil {
			return Message{}, err
		}
		if kind != websocket.MessageText {
			continue
		}
		var m Message
		if err := json.Unmarshal(data, &m); err != nil {
			return Message{}, fmt.Errorf("%w: %v", ErrMalformed, err)
		}
		return m, nil
	}
}

func (l wsLine) Write(ctx context.Context, m Message) error {
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return l.conn.Write(ctx, websocket.MessageText, data)
}

func (l wsLine) Close() { l.conn.CloseNow() }

// ServeConversation runs one call's conversation over a websocket that speaks
// the standard. It always closes conn.
func ServeConversation(ctx context.Context, conn *websocket.Conn, factory Factory, log *zap.Logger) {
	Serve(ctx, WebSocketLine(conn), factory, log)
}

// Serve runs one call's conversation to completion over line, whatever
// carries it. It always closes line.
func Serve(ctx context.Context, line Line, factory Factory, log *zap.Logger) {
	if log == nil {
		log = zap.NewNop()
	}
	defer line.Close()
	if factory == nil {
		log.Error("voice: no brain factory; refusing the call")
		return
	}
	start, err := readStart(ctx, line)
	if err != nil {
		log.Warn("voice: handshake failed", zap.Error(err))
		return
	}
	ctx, cancel := context.WithTimeout(ctx, MaxCallFor(start.Provider))
	defer cancel()
	brain := factory(Call{
		CallID: start.CallID, Peer: start.Peer, PeerName: start.PeerName,
		Direction: start.Direction, Language: start.Language, Brief: start.Brief, Tags: start.TTSTags,
		VoiceName: start.VoiceName, Provider: start.Provider, Unverified: start.Unverified,
	})
	if e, ok := brain.(Ender); ok {
		defer e.End()
	}
	log.Info("voice: conversation started",
		zap.String("call_id", start.CallID), zap.String("peer_name", start.PeerName), zap.String("voice_name", start.VoiceName),
		zap.String("direction", start.Direction))

	var writeMu sync.Mutex
	write := func(m wire) {
		writeMu.Lock()
		defer writeMu.Unlock()
		if err := line.Write(ctx, m); err != nil && ctx.Err() == nil {
			log.Warn("voice: could not write to the integration", zap.Error(err))
		}
	}
	say := func(text string, answering int64) {
		if text = strings.TrimSpace(text); text != "" {
			write(wire{Type: "say", Text: text, For: answering})
		}
	}
	// stream is one turn's speech, sentence by sentence. The first goes out
	// to be generated at once; later ones join its stream, and finish closes it.
	var latest atomic.Int64
	stream := func(answering int64) *turnStream {
		return &turnStream{ctx: ctx, answering: answering, latest: &latest, write: write}
	}
	scr, screens := brain.(Screener)
	steady := false
	if s, ok := brain.(Steady); ok && screens {
		steady = s.Steady()
	}
	if screens {
		write(wire{Type: "hello", Screens: true, Steady: steady})
	}
	greet := stream(0)
	greet.say(brain.Greeting(WithSay(ctx, greet.say), start.Peer))
	greet.finish()

	// The reader runs on its own so the newest utterance is known even while
	// an answer is being composed: latest is what makes a reply stale.
	msgs := make(chan wire, 16)
	gone := make(chan struct{})
	// cancelTurn stops the answer being composed once a newer utterance makes it moot.
	var turnMu sync.Mutex
	var cancelTurn context.CancelFunc
	// promote makes an utterance the one being answered.
	promote := func(m wire) {
		if m.ID > latest.Load() {
			latest.Store(m.ID)
			turnMu.Lock()
			if cancelTurn != nil {
				cancelTurn()
			}
			turnMu.Unlock()
		}
		select {
		case msgs <- m:
		case <-ctx.Done():
		}
	}
	settle := &settling{streams: map[int64]*turnStream{}, settled: map[int64]bool{}}
	var heard chan wire
	var judge *screening
	if screens {
		heard = make(chan wire, 16)
		judge = newScreening(ctx, scr, write, log)
		judge.steady = steady
		judge.settled = settle.settle
		go judge.screenTurns(heard, func(m wire, over []string) {
			if m.ID != 0 && m.ID <= latest.Load() {
				return
			}
			write(wire{Type: "ack", For: m.ID})
			m.overheard = over
			promote(m)
		})
	}
	go func() {
		defer close(gone)
		if heard != nil {
			defer close(heard)
		}
		for {
			m, err := line.Read(ctx)
			if errors.Is(err, ErrMalformed) {
				log.Warn("voice: bad message from the integration", zap.Error(err))
				continue
			}
			if err != nil {
				return
			}
			if rs, ok := brain.(RoomSizer); ok && m.Participants > 0 && (m.Type == "hearing" || m.Type == "utterance") {
				rs.SetParticipants(m.Participants)
			}
			switch {
			case m.Type == "hearing":
				if judge != nil {
					judge.hear(heardMsg{seq: m.Seq, text: m.Text, speaking: m.Speaking})
				}
			case m.Type == "settled":
				settle.settle(m.For)
			case m.Type == "unheard":
				// The reply to m.For was not heard; only the latest reply's
				// fate changes what the brain believes was said.
				if l, ok := brain.(Listener); ok && m.For >= latest.Load() {
					l.ReplyUnheard()
				}
			case m.Type == "utterance" && judge != nil:
				select {
				case heard <- m:
				case <-ctx.Done():
					return
				}
			case m.Type == "utterance":
				promote(m)
			default:
				select {
				case msgs <- m:
				case <-ctx.Done():
					return
				}
			}
		}
	}()

	var notices <-chan Reply
	if n, ok := brain.(Notifier); ok {
		notices = n.Notices()
	}

	for {
		select {
		case <-ctx.Done():
			return
		case notice, ok := <-notices:
			if !ok {
				notices = nil
				continue
			}
			log.Info("voice: speaking unprompted", zap.String("reply", notice.Text))
			say(notice.Text, 0)
			if notice.Hangup {
				write(wire{Type: "hangup"})
				return
			}
		case <-gone:
			return
		case m := <-msgs:
			switch m.Type {
			case "utterance":
				text := strings.TrimSpace(m.Text)
				if text == "" {
					continue
				}
				log.Info("voice: heard the caller", zap.String("said", text), zap.Bool("interrupted", m.Interrupted))
				started := time.Now()
				turn := stream(m.ID)
				if m.Provisional {
					settle.open(m.ID, turn)
				}
				tctx, cancel := context.WithCancel(ctx)
				turnMu.Lock()
				cancelTurn = cancel
				turnMu.Unlock()
				if m.ID != 0 && latest.Load() > m.ID {
					cancel()
				}
				reply, err := brain.Answer(WithSay(tctx, turn.say), Utterance{
					CallID: start.CallID, Peer: start.Peer, PeerName: start.PeerName,
					Language: start.Language, Text: text, Interrupted: m.Interrupted, Overheard: m.overheard,
					Speaker: m.Speaker,
				})
				turnMu.Lock()
				cancelTurn = nil
				turnMu.Unlock()
				superseded := tctx.Err() != nil && ctx.Err() == nil
				cancel()
				if superseded {
					log.Info("voice: answer abandoned for a newer utterance",
						zap.Int64("for", m.ID), zap.Int64("latest", latest.Load()),
						zap.Duration("after", time.Since(started).Round(time.Millisecond)))
					continue
				}
				if err != nil {
					log.Warn("voice: the brain could not answer", zap.Error(err))
					// Said out loud rather than swallowed: silence on a phone
					// reads as a dropped line, and the caller talks over the
					// recovery.
					reply = Reply{Text: "Sorry, something went wrong on my side."}
				}
				// The caller spoke again while this was being composed. What
				// they said next is already queued, and it supersedes this: a
				// conversation that answers what the caller has moved past
				// falls one turn behind and stays there.
				if m.ID != 0 && latest.Load() > m.ID {
					log.Info("voice: reply superseded before it was spoken",
						zap.Int64("for", m.ID), zap.Int64("latest", latest.Load()))
					continue
				}
				log.Info("voice: replying",
					zap.Duration("took", time.Since(started).Round(time.Millisecond)),
					zap.String("reply", reply.Text))
				turn.say(reply.Text)
				turn.finish()
				if reply.Hangup {
					// The goodbye may still be held; the hangup must not overtake it.
					turn.waitReleased(settleWait)
					write(wire{Type: "hangup"})
					return
				}
			case "ended":
				log.Info("voice: conversation ended", zap.String("reason", m.Reason))
				return
			}
		}
	}
}

var (
	maxCallMu sync.RWMutex
	maxCalls  = map[string]time.Duration{}
)

// SetMaxCall bounds the conversations of one integration (the provider its start names) to d
// instead of the default ten minutes: a meeting runs as long as a meeting, a phone call should not.
func SetMaxCall(provider string, d time.Duration) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	if provider == "" || d <= 0 {
		return
	}
	maxCallMu.Lock()
	defer maxCallMu.Unlock()
	maxCalls[provider] = d
}

// MaxCallFor is how long a conversation through provider may run.
func MaxCallFor(provider string) time.Duration {
	maxCallMu.RLock()
	defer maxCallMu.RUnlock()
	if d, ok := maxCalls[strings.ToLower(strings.TrimSpace(provider))]; ok {
		return d
	}
	return maxCall
}

// readStart waits for the opening frame.
func readStart(ctx context.Context, line Line) (wire, error) {
	hctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	for {
		m, err := line.Read(hctx)
		if errors.Is(err, ErrMalformed) {
			continue
		}
		if err != nil {
			return wire{}, err
		}
		if m.Type == "start" {
			return m, nil
		}
	}
}

// settleWait bounds how long a reply to a provisional utterance is held for its words to be confirmed.
const settleWait = 1500 * time.Millisecond

// settling holds replies to provisional utterances until their words are confirmed.
type settling struct {
	mu      sync.Mutex
	streams map[int64]*turnStream
	settled map[int64]bool
}

func (s *settling) open(id int64, t *turnStream) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.settled[id] {
		return
	}
	t.hold()
	s.streams[id] = t
	time.AfterFunc(settleWait, func() { s.settle(id) })
}

func (s *settling) settle(id int64) {
	s.mu.Lock()
	s.settled[id] = true
	t := s.streams[id]
	delete(s.streams, id)
	s.mu.Unlock()
	if t != nil {
		t.release()
	}
}

// turnStream writes one reply's says, and stops once the reply is stale.
type turnStream struct {
	ctx       context.Context
	answering int64
	latest    *atomic.Int64
	write     func(wire)
	mu        sync.Mutex
	sent      int
	// held keeps says while the utterance is provisional; ended records a finish that came meanwhile.
	held     []wire
	released chan struct{}
	ended    bool
}

func (t *turnStream) hold() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.released == nil {
		t.released = make(chan struct{})
	}
}

// release sends what was held, unless the reply went stale meanwhile.
func (t *turnStream) release() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.released == nil || t.gateOpen() {
		return
	}
	close(t.released)
	if !t.stale() {
		for _, m := range t.held {
			t.write(m)
		}
		if t.ended && t.sent > 1 {
			t.write(wire{Type: "flush", For: t.answering})
		}
	}
	t.held = nil
}

// gateOpen is whether says go straight out; mu must be held.
func (t *turnStream) gateOpen() bool {
	if t.released == nil {
		return true
	}
	select {
	case <-t.released:
		return true
	default:
		return false
	}
}

func (t *turnStream) waitReleased(d time.Duration) {
	t.mu.Lock()
	ch := t.released
	t.mu.Unlock()
	if ch == nil {
		return
	}
	select {
	case <-ch:
	case <-time.After(d):
	}
}

func (t *turnStream) stale() bool {
	return t.ctx.Err() != nil || (t.answering != 0 && t.latest.Load() > t.answering)
}

// say sends one sentence; false means the reply is no longer wanted.
func (t *turnStream) say(text string) bool {
	text = strings.TrimSpace(text)
	if t.stale() {
		return false
	}
	if text == "" {
		return true
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	m := wire{Type: "say", Text: text, For: t.answering, More: t.sent > 0}
	t.sent++
	if !t.gateOpen() {
		t.held = append(t.held, m)
		return true
	}
	t.write(m)
	return true
}

// finish tells the integration the reply is complete, so it generates what it still holds.
func (t *turnStream) finish() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.gateOpen() {
		t.ended = true
		return
	}
	if t.sent > 1 && !t.stale() {
		t.write(wire{Type: "flush", For: t.answering})
	}
}
