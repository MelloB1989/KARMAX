package server

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/panics"
)

// The chat API's stream (fleetapi/chatstream.go): a session as it goes.

const (
	streamLook  = 250 * time.Millisecond // how often the caller's rights and the status are looked at
	streamPace  = 50 * time.Millisecond  // between two events of an answer's text
	streamPart  = 16 << 10               // bytes that a client must take within streamSlow, or it is cut
	streamSlow  = time.Second
	streamBack  = 1 << 20 // bytes before the cursor where the tools that still run began
	streamFails = 30      // reads of a transcript that may fail, a second apart
)

// streamPing is how often an open stream says that it is there.
var streamPing = 15 * time.Second

// chatGrower is a desk that waits for more of a transcript itself.
type chatGrower interface {
	TranscriptGrown(ctx context.Context, user, id string, size int64) error
}

// events writes a stream. A client that does not take what it is sent is cut.
type events struct {
	w      http.ResponseWriter
	rc     *http.ResponseController
	may    func() error // asked again while a long event is on its way
	pinged time.Time
	status fleetapi.ChatStatus
}

func newEvents(w http.ResponseWriter, may func() error) *events {
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("X-Accel-Buffering", "no")
	h.Set("Connection", "close") // the deadlines set below are the connection's
	w.WriteHeader(http.StatusOK)
	return &events{w: w, rc: http.NewResponseController(w), may: may, pinged: time.Now()}
}

// send writes one event, with an id when the stream can go on after it.
func (e *events) send(name, id string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	var out bytes.Buffer
	fmt.Fprintf(&out, "event: %s\n", name)
	if id != "" {
		fmt.Fprintf(&out, "id: %s\n", id)
	}
	fmt.Fprintf(&out, "data: %s\n\n", b)
	for first := true; out.Len() > 0; first = false {
		if !first {
			if err := e.may(); err != nil {
				return err
			}
		}
		_ = e.rc.SetWriteDeadline(time.Now().Add(streamSlow))
		if _, err := e.w.Write(out.Next(streamPart)); err != nil {
			return err
		}
	}
	return nil
}

// flush sends what was written on its way, and a ping when one is due.
func (e *events) flush() error {
	if time.Since(e.pinged) >= streamPing {
		e.pinged = time.Now()
		if err := e.send(fleetapi.EventPing, "", struct{}{}); err != nil {
			return err
		}
	}
	_ = e.rc.SetWriteDeadline(time.Now().Add(streamSlow))
	if err := e.rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	return nil
}

// is sends a status that is another than the last.
func (e *events) is(s fleetapi.ChatStatus) error {
	if was := e.status; s.Status == was.Status && s.Why == was.Why && s.Place == was.Place && samePod(s.Devpod, was.Devpod) {
		return nil
	}
	e.status = s
	return e.send(fleetapi.EventStatus, "", s)
}

// streamFrom is where a client's stream goes on.
func streamFrom(r *http.Request) string {
	return cmp.Or(r.Header.Get("Last-Event-ID"), r.URL.Query().Get("after"))
}

func badCursor(s string) error {
	return badRequest{fmt.Errorf("after %q: want a cursor or an event's id an earlier answer gave", clip(s))}
}

// chatStill is the caller's rights at this moment, for a stream that is open:
// while they cannot be read it goes on, as long as standing lets it.
func chatStill(r *http.Request) (chatRights, error) {
	if err := standingOf(r).now(); err != nil && !isUnreadable(err) {
		return chatRights{}, forbidden{err}
	}
	return chatCaller(r)
}

// agentPos is where a client is in a chat with an agent: the last message it
// has and, "~" after it, what it has of the turn after: "42~43-1~2.120.3" is
// 120 bytes of the turn's second message, and three changes of its tools.
type agentPos struct {
	after int64
	turn  string
	said  int // Live.Said
	text  int // bytes of Live.Text
	tools int // of Live.Tools
}

func parseAgentPos(s string) (p agentPos, err error) {
	if s == "" {
		return p, nil
	}
	at, rest, some := strings.Cut(s, "~")
	if p.after, err = strconv.ParseInt(at, 10, 64); err != nil || p.after < 0 {
		return p, badCursor(s)
	}
	if !some {
		return p, nil
	}
	turn, counts, _ := strings.Cut(rest, "~")
	var n [3]int
	f := strings.Split(counts, ".")
	if turn == "" || len(f) != len(n) {
		return p, badCursor(s)
	}
	for i := range n {
		if n[i], err = strconv.Atoi(f[i]); err != nil || n[i] < 0 {
			return p, badCursor(s)
		}
	}
	p.turn, p.said, p.text, p.tools = turn, n[0], n[1], n[2]
	return p, nil
}

func (p agentPos) String() string {
	s := strconv.FormatInt(p.after, 10)
	if p.turn == "" {
		return s
	}
	return fmt.Sprintf("%s~%s~%d.%d.%d", s, p.turn, p.said, p.text, p.tools)
}

// more sends what l has beyond p. An answer's id is its number among the
// chat's answers: its message's own is not known before it is filed.
func (p *agentPos) more(e *events, l agentchat.Live, answer string) error {
	if l.Turn != p.turn {
		*p = agentPos{after: p.after, turn: l.Turn}
	}
	for p.tools < len(l.Tools) {
		p.tools++
		if err := e.send(fleetapi.EventTool, p.String(), l.Tools[p.tools-1]); err != nil {
			return err
		}
	}
	if l.Text == "" || l.Said < p.said || l.Said == p.said && len(l.Text) <= p.text {
		return nil // or it is being read again, and not there yet
	}
	if l.Said > p.said {
		p.said, p.text = l.Said, 0
	}
	d := fleetapi.ChatDelta{ID: answer, Text: l.Text[p.text:], New: p.text == 0}
	p.text = len(l.Text)
	return e.send(fleetapi.EventDelta, p.String(), d)
}

func answerID(n int) string { return "answer-" + strconv.Itoa(n) }

// stream is a chat with an agent as it goes.
func (a agentChats) stream(w http.ResponseWriter, r *http.Request, m *agentchat.Manager, c *Caller, x agentchat.Chat) (any, error) {
	pos, err := parseAgentPos(streamFrom(r))
	if err != nil {
		return nil, err
	}
	most, err := streamLast(r)
	if err != nil {
		return nil, err
	}
	anew := false
	if pos.after > 0 {
		there, err := m.HasMessage(x.ID, pos.after)
		if err != nil {
			return nil, err
		}
		if !there {
			anew, pos = true, agentPos{}
		}
	}
	answers, err := m.Answers(x.ID, pos.after)
	if err != nil {
		return nil, err
	}
	leave, err := a.streams.enter(c.Login, "streams")
	if err != nil {
		return nil, err
	}
	defer leave()
	said, stop := m.Watch(x.ID)
	defer stop()
	pod := a.podStream(r, c, x)
	defer pod.stop()
	may := func() error {
		if _, err := chatStill(r); err != nil {
			return err
		}
		if !a.may(callerOf(r), m, x) {
			return noChat(x.ID)
		}
		return nil
	}
	e := newEvents(w, may)
	var set streamSettings
	if most > 0 && !anew {
		since, more, err := m.Messages(x.ID, pos.after)
		if err != nil {
			return streamed{}, nil
		}
		if more || len(since) > most {
			_ = e.send(fleetapi.EventAnew, "", struct{}{})
			_ = e.flush()
			return streamed{}, nil
		}
	}
	if anew && e.send(fleetapi.EventAnew, "", struct{}{}) != nil {
		return streamed{}, nil
	}
	thinks := false // as last told
	asked := ""     // the question that was told of, and is open
	look := time.NewTicker(streamLook)
	defer look.Stop()
	for {
		changed := m.Changed()
		_, grew := said()
		if may() != nil {
			return streamed{}, nil
		}
		was, _ := m.Get(x.ID)
		for more := true; more; {
			var ms []ledger.ChatMessage
			if ms, more, err = m.Messages(x.ID, pos.after); err != nil {
				chatLog("chat: stream of %s: %v", x.ID, err)
				return streamed{}, nil
			}
			for _, y := range ms {
				id := strconv.FormatInt(y.ID, 10)
				msg := fleetapi.ChatStreamMessage{ChatMessage: agentMessage(was, y), Cursor: id}
				if y.Role == fleetapi.TurnAssistant {
					answers++
					msg.ID = answerID(answers)
					pos = agentPos{}
				}
				pos.after = y.ID
				if e.send(fleetapi.EventMessage, pos.String(), msg) != nil {
					return streamed{}, nil
				}
			}
		}
		status, place, why := m.Status(x.ID)
		is, there := m.Get(x.ID)
		if !there { // it was removed
			return streamed{}, nil
		}
		if asked != "" && (is.Asking == nil || is.Asking.ID != asked || !is.Ended.IsZero()) {
			over := fleetapi.ChatQuestionOver{ID: asked, Closed: true}
			if o := is.Asked; o != nil && o.ID == asked && o.Answered {
				over = fleetapi.ChatQuestionOver{ID: asked, Answered: true, By: chatBy(o.By), Answer: o.Answer}
			}
			if asked = ""; e.send(fleetapi.EventQuestion, "", over) != nil {
				return streamed{}, nil
			}
		}
		if q := openQuestion(is); q != nil && q.ID != asked {
			if asked = q.ID; e.send(fleetapi.EventQuestion, "", q) != nil {
				return streamed{}, nil
			}
		}
		if e.is(fleetapi.ChatStatus{Status: status, Since: is.StatusSince(status), Why: why, Place: place, Devpod: m.PodState(x.ID)}) != nil || pod.tell(e, is) != nil {
			return streamed{}, nil
		}
		if set.now = a.settings(callerOf(r), m, is); set.now != nil && set.tell(e, set.now.May) != nil {
			return streamed{}, nil
		}
		// The words are those of the answer after the last one sent: of a turn that is there before and after the messages were read.
		l, _ := said()
		its := l.Turn != "" && l.Turn == was.TurnID() && l.Turn == is.TurnID()
		if its && pos.more(e, l, answerID(answers+1)) != nil {
			return streamed{}, nil
		}
		if now := its && l.Thinks; now != thinks {
			if thinks = now; e.send(fleetapi.EventThinking, "", fleetapi.ChatThinking{On: now}) != nil {
				return streamed{}, nil
			}
		}
		if e.flush() != nil {
			return streamed{}, nil
		}
		select {
		case <-changed:
		case <-pod.more:
		case <-grew:
			select {
			case <-time.After(streamPace):
			case <-r.Context().Done():
				return streamed{}, nil
			}
		case <-look.C:
		case <-r.Context().Done():
			return streamed{}, nil
		}
	}
}

// deskPos is where a client is in a session's transcript: "<Claude Code
// session>.<byte>" as in /messages, and ".<n>" after it when it has the first
// n events of the line that begins there. The byte is written with a 0 before
// it since what Claude Code writes in a person's place is no message any more:
// a client with a place from before that may have kept such a one (gaveWrong).
type deskPos struct {
	claude string
	at     int64
	had    int
	marked bool // read with that 0
}

func parseDeskPos(s string) (p deskPos, err error) {
	if s == "" {
		return p, nil
	}
	f := strings.Split(s, ".")
	if len(f) != 2 && len(f) != 3 {
		return p, badCursor(s)
	}
	p.claude = f[0]
	if p.at, err = strconv.ParseInt(f[1], 10, 64); err != nil || p.at < 0 {
		return p, badCursor(s)
	}
	p.marked = f[1][0] == '0'
	if len(f) == 3 {
		if p.had, err = strconv.Atoi(f[2]); err != nil || p.had < 0 {
			return p, badCursor(s)
		}
	}
	return p, nil
}

func (p deskPos) String() string {
	s := p.claude + "."
	if p.at > 0 {
		s += "0"
	}
	s += strconv.FormatInt(p.at, 10)
	if p.had > 0 {
		s += "." + strconv.Itoa(p.had)
	}
	return s
}

// deskEvent is one event of a transcript: a message, a tool's or a question's end.
type deskEvent struct {
	pos  deskPos // after it
	msg  *fleetapi.ChatMessage
	tool *fleetapi.ChatTool
	over *fleetapi.ChatQuestionOver
}

// events are what the whole lines of b say, b being what comes at p, which is
// moved behind them. tools are those that run, by Claude Code's own ids.
func (p *deskPos) events(b []byte, tools map[string]fleetapi.ChatTool, seen chatReader) (out []deskEvent) {
	for {
		end := bytes.IndexByte(b, '\n')
		if end < 0 {
			return out
		}
		line := b[:end+1]
		b = b[end+1:]
		evs := deskLine(line, p.at, tools, seen)
		next := deskPos{claude: p.claude, at: p.at + int64(len(line))}
		for i := range evs {
			if evs[i].pos = next; i < len(evs)-1 {
				evs[i].pos = deskPos{claude: p.claude, at: p.at, had: i + 1}
			}
		}
		out = append(out, evs[min(p.had, len(evs)):]...)
		*p = next
	}
}

// after are the messages of ms, read from p on, that p does not have: b begins with its line.
func (p deskPos) after(b []byte, ms []fleetapi.ChatMessage) []fleetapi.ChatMessage {
	if p.had == 0 {
		return ms
	}
	line, _, _ := bytes.Cut(b, []byte{'\n'})
	first, _ := chatMessages(append(bytes.Clone(line), '\n'), p.at, nil)
	return ms[min(p.had, len(first), len(ms)):]
}

func deskLine(line []byte, at int64, tools map[string]fleetapi.ChatTool, seen chatReader) (out []deskEvent) {
	var blocks []struct {
		Type, ID string
		Of       string `json:"tool_use_id"`
		Failed   bool   `json:"is_error"`
	}
	var l chatLine
	if json.Unmarshal(line, &l) == nil && l.Message != nil {
		_ = json.Unmarshal(l.Message.Content, &blocks)
	}
	ms, _ := chatMessagesAs(line, at, seen)
	for _, m := range ms {
		if m.Role != fleetapi.TurnTool {
			out = append(out, deskEvent{msg: &m})
			continue
		}
		t := fleetapi.ChatTool{ID: m.ID, Tool: m.Tool, Text: m.Text, State: fleetapi.ToolRunning, Call: m.Call}
		out = append(out, deskEvent{tool: &t})
		if n, err := strconv.Atoi(m.ID[strings.LastIndexByte(m.ID, '-')+1:]); err == nil && n < len(blocks) && blocks[n].ID != "" {
			tools[blocks[n].ID] = t
		}
	}
	if l.Side {
		return out
	}
	for _, bl := range blocks {
		if t, ok := tools[bl.Of]; ok && bl.Type == "tool_result" {
			delete(tools, bl.Of)
			t.State = fleetapi.ToolDone
			if t.Call != nil {
				c := agentchat.EndCall(*t.Call, bl.Failed, l.Timestamp)
				t.Call = &c
			}
			out = append(out, deskEvent{tool: &t})
			if t.Tool == "AskUserQuestion" {
				out = append(out, deskEvent{over: questionOver(line, bl.Of)})
			}
		}
	}
	return out
}

// manyShown is how many messages evs are, a tool counted once.
func manyShown(evs []deskEvent) (n int) {
	for _, v := range evs {
		if v.msg != nil || v.tool != nil && v.tool.State == fleetapi.ToolRunning {
			n++
		}
	}
	return n
}

// deskRead is what a transcript has from a byte on, once that is more than have bytes; nothing after a while.
// cut: that byte is no place in it any more (isPlace).
func deskRead(ctx context.Context, d ChatDesk, user, claude string, from int64, have int) (b []byte, cut bool, err error) {
	before := min(from, 1) // the end of the line before is read too: it is there as long as the place is
	for range 40 {
		b, err := d.TranscriptFrom(ctx, user, claude, from-before, chatPiece+int(before))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, false, err
		}
		if ctx.Err() != nil {
			return nil, false, nil
		}
		if err == nil && before > 0 {
			if len(b) == 0 {
				return nil, true, nil
			}
			if b[0] != '\n' { // else only in a line longer than a piece
				good, err := isPlace(transcriptOf(ctx, d, fleetapi.DeskSession{User: user, Claude: claude}), from)
				if err != nil && !errors.Is(err, os.ErrNotExist) {
					return nil, false, err
				}
				if err == nil && !good {
					return nil, true, nil
				}
			}
			b = b[1:]
		}
		if len(b) > have {
			return b, false, nil
		}
		if g, ok := d.(chatGrower); ok {
			if err := g.TranscriptGrown(ctx, user, claude, from+int64(len(b))); err != nil {
				return nil, false, err
			}
			continue
		}
		select {
		case <-ctx.Done():
		case <-time.After(200 * time.Millisecond):
		}
	}
	return nil, false, nil
}

type deskPiece struct {
	b   []byte
	cut bool // the transcript is no longer the one it was
	err error
}

// chatStream is a session on fleetd's machine as it goes.
func chatStream(w http.ResponseWriter, r *http.Request, d ChatDesk, c chatRights, open *held, last *lastSaid) (any, error) {
	pos, err := parseDeskPos(streamFrom(r))
	if err != nil {
		return nil, err
	}
	most, err := streamLast(r)
	if err != nil {
		return nil, err
	}
	still := c // the caller's rights, as find last had them
	find := func() (s fleetapi.DeskSession, err error) {
		if still, err = chatStill(r); err != nil {
			return s, err
		}
		return chatFind(r, d, still, custom.ChatView)
	}
	s, err := find()
	if err != nil {
		return nil, err
	}
	leave, err := open.enter(c.login, "streams")
	if err != nil {
		return nil, err
	}
	defer leave()
	tools := map[string]fleetapi.ChatTool{}
	moved := false // the cursor is of a transcript that was cut, or written anew
	if pos.at > 0 && pos.claude == s.Claude {
		good, err := isPlace(transcriptOf(r.Context(), d, s), pos.at)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if moved = err == nil && !good; err == nil && good {
			if moved, err = gaveWrong(r.Context(), d, s, pos); err != nil {
				return nil, err
			}
		}
	}
	if pos.at > 0 && pos.claude == s.Claude && !moved { // what began before the cursor may end after it
		back := deskPos{claude: pos.claude, at: max(0, pos.at-streamBack)}
		b, err := d.TranscriptFrom(r.Context(), s.User, s.Claude, back.at, int(pos.at-back.at))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		back.events(b, tools, deskSeen(r.Context(), d, s))
	}
	e := newEvents(w, func() error { _, err := find(); return err })
	ctx, stop := context.WithCancel(r.Context())
	defer stop()
	look := time.NewTicker(streamLook)
	defer look.Stop()
	var reading chan deskPiece
	var got *deskPiece
	have, fails := 0, 0
	var q streamAsks
	var names streamNames
	var set streamSettings
	var forgot uint64
	queue, waiting := queueIn(r.Context()), streamQueue{}
	for first := true; ; first = false {
		if !first {
			was := s
			if s, err = find(); err != nil {
				waiting.over(e, queue, was, c)
				return streamed{}, nil
			}
		}
		if s.Claude != "" && (s.Claude != pos.claude || moved) { // a new one, or a /clear: from its beginning; what still reads the old one ends by itself
			if pos.claude != "" && e.send(fleetapi.EventAnew, "", struct{}{}) != nil {
				return streamed{}, nil
			}
			moved, most = false, 0
			if q.tell(e, true) != nil {
				return streamed{}, nil
			}
			q, set, names = streamAsks{}, streamSettings{}, streamNames{}
			pos, have, reading, got = deskPos{claude: s.Claude}, 0, nil, nil
			clear(tools)
		}
		if got != nil && got.err == nil {
			fails = 0
			at := pos.at
			evs := pos.events(got.b, tools, deskSeen(ctx, d, s))
			if len(got.b) > 0 {
				q.stale = true
				have = len(got.b) - int(pos.at-at)
			}
			if have == chatPiece { // one line longer than a piece (an image): passed over
				pos.at, have = pos.at+chatPiece, 0
			}
			if len(got.b) > 0 {
				if most > 0 && (len(got.b) == chatPiece || manyShown(evs) > most) {
					_ = e.send(fleetapi.EventAnew, "", struct{}{})
					_ = e.flush()
					return streamed{}, nil
				}
				most = 0
			}
			for _, v := range evs {
				switch {
				case v.tool != nil:
					err = e.send(fleetapi.EventTool, v.pos.String(), v.tool)
				case v.over != nil:
					q.ended(v.over.ID)
					names.over(queue, s, v.over)
					err = e.send(fleetapi.EventQuestion, v.pos.String(), v.over)
				default:
					err = e.send(fleetapi.EventMessage, v.pos.String(), fleetapi.ChatStreamMessage{ChatMessage: *v.msg, Cursor: v.pos.String()})
				}
				if err != nil {
					return streamed{}, nil
				}
			}
		}
		now := fleetapi.ChatStatus{Status: chatStatus(s)}
		switch {
		case now.Status == fleetapi.ChatAsking:
			now.Since = s.AskedAt
		case first && now.Status == fleetapi.ChatIdle && s.Note != nil && s.Note.Kind == fleetapi.NoteDone:
			now.Since = s.Note.At
		case !first && e.status.Status != now.Status:
			now.Since = time.Now().UTC()
		}
		moves := queue.moves()
		if waiting.tell(e, queue, s, c) != nil {
			return streamed{}, nil
		}
		if names.tell(e, queue, s) != nil {
			return streamed{}, nil
		}
		q.look(r.Context(), d, s)
		n := last.forgot.Load() // somebody switched a session over the API
		set.look(r.Context(), d, s, n != forgot || got != nil && len(got.b) > 0 || e.status.Status != now.Status)
		forgot = n
		if e.is(now) != nil || q.tell(e, now.Status == fleetapi.ChatEnded) != nil || set.tell(e, still.maySet(d, s)) != nil || e.flush() != nil {
			return streamed{}, nil
		}
		if reading == nil && s.Claude != "" {
			reading = make(chan deskPiece, 1)
			go func(ctx context.Context, to chan<- deskPiece, user string, p deskPos, have int, wait bool) {
				var b []byte
				var cut bool
				err := panics.Caught("chat: reading "+p.claude, chatLog, func() (err error) {
					if wait {
						select {
						case <-ctx.Done():
							return ctx.Err()
						case <-time.After(time.Second):
						}
					}
					b, cut, err = deskRead(ctx, d, user, p.claude, p.at, have)
					return err
				})
				to <- deskPiece{b, cut, err}
			}(ctx, reading, s.User, pos, have, fails > 0)
		}
		got = nil
		select {
		case p := <-reading:
			got, reading, moved = &p, nil, p.cut
			if p.err != nil {
				if fails++; fails == 1 {
					chatLog("chat: stream of %s: %v", s.Name, p.err)
				}
				if fails > streamFails {
					return streamed{}, nil
				}
			}
		case <-look.C:
		case <-moves:
		case <-r.Context().Done():
			return streamed{}, nil
		}
	}
}

// can is what a caller may do with a session now, never nil. One nobody could
// look at has not ended: a client asks once, and would keep the answer.
func (c chatRights) can(s fleetapi.DeskSession) []string {
	out, open := []string{}, s.Running || s.Unseen
	if open && c.may(custom.ChatSend, s) == nil {
		out = append(out, fleetapi.CanSend)
		if chatStatus(s) == fleetapi.ChatWorking {
			out = append(out, fleetapi.CanStop)
		}
	}
	if open && c.may(chatAnswer, s) == nil {
		out = append(out, fleetapi.CanAnswer)
	}
	if c.may(custom.ChatDelete, s) == nil {
		out = append(out, fleetapi.CanEnd)
	}
	return out
}

func lastWords(m fleetapi.ChatMessage) *fleetapi.ChatLast {
	t := []rune(strings.Join(strings.Fields(cmp.Or(strings.TrimSpace(m.Text), fileNames(m.Files))), " "))
	if len(t) > 160 {
		t = append(t[:159], '…')
	}
	return &fleetapi.ChatLast{Role: m.Role, Text: string(t), Time: m.Time}
}

// agentMessage is a message of a chat with an agent as the API gives it.
func agentMessage(x agentchat.Chat, y ledger.ChatMessage) fleetapi.ChatMessage {
	msg := fleetapi.ChatMessage{ID: strconv.FormatInt(y.ID, 10), Role: y.Role, Text: y.Text, Time: y.At, By: chatBy(y.By), Files: y.Files}
	if x.Waiting(y) {
		msg.State = fleetapi.ChatWaiting
	}
	msg.Stopped, msg.Calls, msg.Answers = stoppedOf(y.More.Stopped), y.More.Did, y.More.Answers
	if q := y.More.Asks; q != nil {
		msg.Said, msg.Question = y.More.Said, &fleetapi.ChatAsked{ChatQuestion: *q}
		if o := y.More.Over; o != nil {
			msg.Question.Answered, msg.Question.Closed, msg.Question.By, msg.Question.Answer = o.Answered, !o.Answered, chatBy(o.By), o.Answer
		} else {
			msg.Question.Closed = !x.Ended.IsZero()
		}
	}
	return msg
}
