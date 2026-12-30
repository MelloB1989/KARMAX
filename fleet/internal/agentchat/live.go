package agentchat

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/panics"
)

// Tailer is a Host that can say what a turn writes while it runs.
type Tailer interface {
	// Tail writes the container's own keys to w, a line each, then an empty
	// line, then what the turn has written and writes, until the turn is over.
	Tail(ctx context.Context, chat, turn string, w io.Writer) error
}

const (
	liveLine  = 4 << 20   // bytes of one line of a turn's output; a longer one is passed over
	liveText  = maxAnswer // bytes of an answer shown before it is whole
	liveTools = 1000      // changes of tools shown of one turn
	toolRunes = 2000      // of a tool's input
	liveAgain = time.Second
)

// Live is what a turn has said so far, and nothing of it is stored. For the
// same turn it only grows, also when it is read anew from its start.
type Live struct {
	Turn string // "" while none is followed
	// Text is the words of the turn's latest message, whose number Said is:
	// an answer is the last of them, those before come between its tools.
	// It ends before the words that may be the beginning of a key.
	Text string
	Said int
	// Tools are the changes of its tools, one after the other.
	Tools []fleetapi.ChatTool
	// Thinks says that the model has all it asked for and writes nothing yet. What it thinks is not shown.
	Thinks bool
}

// ahead says a is not behind b, of the same turn.
func (a Live) ahead(b Live) bool {
	return len(a.Tools) >= len(b.Tools) && (a.Said > b.Said || a.Said == b.Said && len(a.Text) >= len(b.Text))
}

// live is one chat's turn as it is followed, for all who watch it.
type live struct {
	watchers int // Manager.mu
	stop     context.CancelFunc

	mu   sync.Mutex
	now  Live
	grew chan struct{}
}

func (l *live) set(n Live) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.now.Turn == n.Turn && !n.ahead(l.now) { // read again from its start
		return
	}
	l.now = n
	close(l.grew)
	l.grew = make(chan struct{})
}

// Watch follows what a chat's turns say until stop is called: one reader in
// the container, however many watch. now is what there is, and a channel that
// is closed when there is more.
func (m *Manager) Watch(chat string) (now func() (Live, <-chan struct{}), stop func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	l := m.lives[chat]
	if l == nil {
		ctx, cancel := context.WithCancel(context.Background())
		l = &live{stop: cancel, grew: make(chan struct{})}
		if m.lives == nil {
			m.lives = map[string]*live{}
		}
		m.lives[chat] = l
		go func() {
			_ = panics.Caught("chat "+chat+": following its turn", m.Log, func() error { m.tail(ctx, chat, l); return nil })
		}()
	}
	l.watchers++
	return func() (Live, <-chan struct{}) {
			l.mu.Lock()
			defer l.mu.Unlock()
			return l.now, l.grew
		}, sync.OnceFunc(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if l.watchers--; l.watchers == 0 {
				l.stop()
				delete(m.lives, chat)
			}
		})
}

// tail reads each turn of a chat until ctx ends.
func (m *Manager) tail(ctx context.Context, chat string, l *live) {
	read := "" // the turn that was read to its end
	for ctx.Err() == nil {
		changed := m.Changed()
		c, _ := m.Get(chat)
		var again <-chan time.Time
		if t := c.Turn; t != nil && t.Live && t.ID != read {
			if h, ok := m.Host(t.Agent).(Tailer); ok {
				tctx, cancel := context.WithCancel(ctx)
				go func() { // the turn may go while its container does not answer
					_ = panics.Caught("chat "+chat+": its turn's end", m.Log, func() error { m.turnOver(tctx, chat, t.ID); return nil })
					cancel()
				}()
				r := &reader{turn: t.ID, tell: l.set, end: cancel, lent: func() keys { return m.keysOf(chat) }, mask: m.masker()}
				err := h.Tail(tctx, chat, t.ID, r)
				cancel()
				if err == nil || r.leak {
					read = t.ID
				} else {
					again = time.After(liveAgain)
				}
			}
		}
		select {
		case <-changed:
		case <-again:
		case <-ctx.Done():
		}
	}
}

// turnOver waits until a turn of a chat's is no longer its.
func (m *Manager) turnOver(ctx context.Context, chat, turn string) {
	for {
		changed := m.Changed()
		if c, _ := m.Get(chat); c.Turn == nil || c.Turn.ID != turn {
			return
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return
		}
	}
}

var errKey = errors.New("a key of the container's is in what the turn says")

// reader reads what Tail writes. A key of the container's ends it: nothing
// after is shown, and the words are held back by as much as the longest key
// is long, so that no part of one is out before the rest is seen.
type reader struct {
	turn string
	tell func(Live)
	end  func() // ends the reading
	// lent are the secrets the turn was lent so far. They are given while it runs, and are gone with it: had keeps them.
	lent func() keys
	had  keys

	buf  []byte
	skip bool // in a line that is too long
	head bool // the keys are read
	keys []string
	hold int // the longest key's length

	leak bool
	now  Live
	text string   // the latest message's, all of it
	gone []string // the words of those before it
	past string   // the end of all words, as long as the longest key, over the messages' borders
	from string   // past, as the latest message began
	open map[string]fleetapi.ChatTool

	keep  bool                // calls are kept whole
	mask  func(string) string // takes secrets out of a call, agentwatch.Blank when nil
	calls []fleetapi.ToolCallWhole
	asks  []askCall // to ask the person, for a chat whose model cannot reach fleetd
}

func (r *reader) Write(p []byte) (int, error) {
	for rest := p; len(rest) > 0; {
		line, after, whole := bytes.Cut(rest, []byte{'\n'})
		if rest = after; !r.skip {
			if r.buf = append(r.buf, line...); len(r.buf) > liveLine {
				r.buf, r.skip = nil, true
			}
		}
		if !whole {
			break
		}
		if !r.skip {
			r.line(r.buf)
		}
		r.buf, r.skip = r.buf[:0], false
		if r.leak {
			r.end()
			return 0, errKey
		}
	}
	return len(p), nil
}

func (r *reader) line(b []byte) {
	if !r.head {
		if len(b) == 0 {
			r.head = true
			return
		}
		r.keys, r.hold = append(r.keys, string(b)), max(r.hold, len(b))
		return
	}
	if r.leak = r.hasKey(string(b)); r.leak {
		return
	}
	var l struct {
		Type   string    `json:"type"`
		At     time.Time `json:"timestamp"`
		Parent *string   `json:"parent_tool_use_id"`
		Event  struct {
			Type  string `json:"type"`
			Block struct {
				Type string `json:"type"`
			} `json:"content_block"`
			Delta struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"delta"`
		} `json:"event"`
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(b, &l) != nil || l.Parent != nil {
		return
	}
	switch l.Type {
	case "stream_event":
		switch {
		case l.Event.Type == "message_start":
			r.now.Said++
			if strings.TrimSpace(r.text) != "" {
				r.gone = append(r.gone, r.text)
			}
			r.text, r.now.Text, r.from = "", "", r.past
		case l.Event.Type == "content_block_start":
			r.thinks(l.Event.Block.Type == "thinking" || l.Event.Block.Type == "redacted_thinking")
		case l.Event.Type == "content_block_delta" && l.Event.Delta.Type == "text_delta":
			r.thinks(false)
			r.say(l.Event.Delta.Text)
		}
	case "assistant", "user":
		var blocks []struct {
			Type, ID, Name string
			Of             string `json:"tool_use_id"`
			Input          json.RawMessage
			Content        json.RawMessage
			Failed         bool `json:"is_error"`
		}
		if json.Unmarshal(l.Message.Content, &blocks) != nil {
			return
		}
		for _, bl := range blocks {
			switch was, known := r.open[cmp.Or(bl.Of, bl.ID)]; {
			case bl.Type == "tool_use" && !known:
				r.tool(fleetapi.ChatTool{ID: bl.ID, Tool: bl.Name, Text: toolSays(bl.Name, bl.Input, r.blank), State: fleetapi.ToolRunning, Call: r.begins(bl.ID, bl.Name, bl.Input, l.At)})
			case bl.Type == "tool_result" && known && was.State == fleetapi.ToolRunning:
				was.State, was.Call = fleetapi.ToolDone, r.ends(was.Call, bl.Failed, bl.Content, l.At)
				r.tool(was)
				// Some models say that they think only once they have, or not at all.
				r.thinks(!slices.ContainsFunc(slices.Collect(maps.Values(r.open)), func(t fleetapi.ChatTool) bool { return t.State == fleetapi.ToolRunning }))
			}
		}
	}
}

func (r *reader) thinks(now bool) {
	if r.now.Thinks != now {
		r.now.Thinks = now
		r.told()
	}
}

func (r *reader) hasKey(s string) bool {
	if k := r.lent(); len(k) > len(r.had) {
		r.had = k
	}
	if r.had.in(s) {
		return true
	}
	for _, k := range r.keys {
		if strings.Contains(s, k) {
			return true
		}
	}
	return false
}

func (r *reader) say(s string) {
	all := r.past + s
	if r.leak = r.hasKey(all); r.leak || len(r.text) >= liveText {
		return
	}
	longest := r.hold
	for _, k := range r.had {
		longest = max(longest, len(k))
	}
	r.past = all[max(0, len(all)-longest):]
	r.text += s
	end := max(0, min(len(r.text)-r.hold, r.had.safe(r.from+r.text)-len(r.from)))
	for end > 0 && end < len(r.text) && !utf8.RuneStart(r.text[end]) {
		end--
	}
	if end > len(r.now.Text) {
		r.now.Text = r.text[:end]
		r.told()
	}
}

func (r *reader) tool(t fleetapi.ChatTool) {
	if len(r.now.Tools) >= liveTools {
		return
	}
	if r.open == nil {
		r.open = map[string]fleetapi.ChatTool{}
	}
	r.open[t.ID] = t
	r.now.Tools = append(r.now.Tools, t)
	r.told()
}

func (r *reader) told() {
	r.now.Turn = r.turn
	r.tell(r.now)
}

// ToolText is a tool's input, without its secrets, as a chat shows it.
func ToolText(in string) string {
	if r := []rune(in); len(r) > toolRunes {
		return string(r[:toolRunes]) + "…"
	}
	return in
}

// TurnID is the turn a chat is in, "" for none.
func (c Chat) TurnID() string {
	if c.Turn == nil {
		return ""
	}
	return c.Turn.ID
}

// StatusSince is since when a chat has its status, as Status gives it.
func (c Chat) StatusSince(status string) time.Time {
	switch {
	case status == fleetapi.ChatEnded:
		return c.Ended
	case status == fleetapi.ChatAsleep:
		return c.Asleep
	case c.Turn != nil:
		return c.First
	case c.Since.IsZero():
		return c.Created
	}
	return c.Since
}

// Answers is how many answers a chat has up to a message, that one too.
func (m *Manager) Answers(id string, upto int64) (int, error) { return m.DB.ChatAnswers(id, upto) }

// LastMessage is a chat's last; its Role is "" when there is none.
func (m *Manager) LastMessage(id string) (ledger.ChatMessage, error) { return m.DB.LastChatMessage(id) }
