package server

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

type sseEvent struct{ name, id, data string }

// sse is an open stream; got is closed when it ends.
type sse struct {
	t    *testing.T
	code int
	body string // of a refusal
	got  chan sseEvent
	cut  func()
}

// streamOf opens a stream over a real connection, as ip.
func streamOf(t *testing.T, h http.Handler, ip, path, last string) *sse {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr, r.Host = ip+":40000", "100.64.0.1:7878"
		h.ServeHTTP(w, r)
	}))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); srv.Close() })
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+path, nil)
	if last != "" {
		req.Header.Set("Last-Event-ID", last)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	s := &sse{t: t, code: res.StatusCode, got: make(chan sseEvent, 1000), cut: cancel}
	if res.StatusCode != 200 {
		b, _ := io.ReadAll(res.Body)
		s.body = string(b)
		close(s.got)
		return s
	}
	if ct := res.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("content type %q", ct)
	}
	go func() {
		defer close(s.got)
		defer res.Body.Close()
		var e sseEvent
		in := bufio.NewScanner(res.Body)
		in.Buffer(nil, 16<<20)
		for in.Scan() {
			switch k, v, _ := strings.Cut(in.Text(), ": "); k {
			case "event":
				e.name = v
			case "id":
				e.id = v
			case "data":
				e.data = v
			case "":
				s.got <- e
				e = sseEvent{}
			}
		}
	}()
	return s
}

// until reads on to the event that ok wants, and answers all up to it.
func (s *sse) until(what string, ok func(sseEvent) bool) (all []sseEvent) {
	s.t.Helper()
	late := time.After(10 * time.Second)
	for {
		select {
		case e, open := <-s.got:
			if !open {
				s.t.Fatalf("ended (%d %s) before %s, after %+v", s.code, s.body, what, all)
			}
			if all = append(all, e); ok(e) {
				return all
			}
		case <-late:
			s.t.Fatalf("not within 10 s: %s, after %+v", what, all)
		}
	}
}

func (s *sse) ends(within time.Duration) {
	s.t.Helper()
	at, late := time.Now(), time.After(5*time.Second)
	for {
		select {
		case e, open := <-s.got:
			if !open {
				if took := time.Since(at); took > within {
					s.t.Errorf("it ended after %s", took)
				}
				return
			}
			if e.name == fleetapi.EventMessage || e.name == fleetapi.EventDelta {
				s.t.Errorf("after the right went: %+v", e)
			}
		case <-late:
			s.t.Fatal("it goes on without the right")
		}
	}
}

func named(name, in string) func(sseEvent) bool {
	return func(e sseEvent) bool { return e.name == name && strings.Contains(e.data, in) }
}

// page is what a client that follows the contract shows: messages by id, a delta's text added to its own.
type page struct {
	order []string
	text  map[string]string
	tools []string
	id    string // the last event's
}

func (p *page) add(t *testing.T, evs ...sseEvent) {
	t.Helper()
	for _, e := range evs {
		if e.id != "" {
			p.id = e.id
		}
		var m fleetapi.ChatStreamMessage
		var d fleetapi.ChatDelta
		var l fleetapi.ChatTool
		switch e.name {
		case fleetapi.EventMessage:
			json.Unmarshal([]byte(e.data), &m)
		case fleetapi.EventDelta:
			json.Unmarshal([]byte(e.data), &d)
			if m.ID, m.Text = d.ID, d.Text; !d.New {
				m.Text = p.text[d.ID] + d.Text
			}
		case fleetapi.EventTool:
			json.Unmarshal([]byte(e.data), &l)
			p.tools = append(p.tools, l.Tool+" "+l.State)
			continue
		default:
			continue
		}
		if p.text == nil {
			p.text = map[string]string{}
		}
		if _, ok := p.text[m.ID]; !ok {
			p.order = append(p.order, m.ID)
		} else if e.name == fleetapi.EventMessage && !strings.HasPrefix(m.ID, "answer-") {
			t.Errorf("twice: %+v", e)
		}
		p.text[m.ID] = m.Text
	}
}

func (p *page) String() string {
	var out []string
	for _, id := range p.order {
		out = append(out, p.text[id])
	}
	return strings.Join(out, "|") + " " + strings.Join(p.tools, ",")
}

const streamKey = "sk-made-up-0123456789"

// sayingHost is a container whose turns say what the test has them say.
type sayingHost struct {
	goneHost
	mu    sync.Mutex
	out   string // of the turn, after the keys
	more  chan struct{}
	seen  agentchat.Seen
	tails int
}

func (h *sayingHost) Prepare(context.Context, string, int, io.Reader) error { return nil }
func (h *sayingHost) Start(context.Context, agentchat.Turn) error           { return nil }
func (h *sayingHost) End(context.Context, string) error                     { return nil }
func (h *sayingHost) Look(context.Context, string, string) (agentchat.Seen, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.seen, nil
}

func (h *sayingHost) Tail(ctx context.Context, _, _ string, w io.Writer) error {
	h.mu.Lock()
	h.tails++
	h.mu.Unlock()
	defer func() { h.mu.Lock(); h.tails--; h.mu.Unlock() }()
	if _, err := io.WriteString(w, streamKey+"\n\n"); err != nil {
		return err
	}
	for at := 0; ; {
		h.mu.Lock()
		s, more := h.out[at:], h.more
		h.mu.Unlock()
		if _, err := io.WriteString(w, s); err != nil {
			return err
		}
		at += len(s)
		select {
		case <-more:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (h *sayingHost) open() int { h.mu.Lock(); defer h.mu.Unlock(); return h.tails }

func (h *sayingHost) line(v any) {
	b, _ := json.Marshal(v)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.out += string(b) + "\n"
	close(h.more)
	h.more = make(chan struct{})
}

type obj = map[string]any

func (h *sayingHost) begin() {
	h.line(obj{"type": "stream_event", "event": obj{"type": "message_start"}})
}
func (h *sayingHost) say(s string) {
	h.line(obj{"type": "stream_event", "event": obj{"type": "content_block_delta", "delta": obj{"type": "text_delta", "text": s}}})
}
func (h *sayingHost) blocks(role string, b obj) {
	h.line(obj{"type": role, "message": obj{"content": []obj{b}}})
}

func (h *sayingHost) end(s agentchat.Seen) { h.mu.Lock(); h.seen = s; h.mu.Unlock() }

// newSayingRig is a chat of ada's whose turn runs.
func newSayingRig(t *testing.T) (*memberRig, *agentchat.Manager, *sayingHost, string) {
	m, man := newAgentChatRig(t)
	h := &sayingHost{more: make(chan struct{}), seen: agentchat.Seen{State: "running"}}
	man.Host = func(string) agentchat.Host { return h }
	s := m.chat(adaIP, `{"profile":"helpdesk","text":"question"}`)
	turn(t, man, s.ID, func(c agentchat.Chat) bool { return c.Turn != nil && c.Turn.Live })
	return m, man, h, chats + "/" + s.ID + "/stream"
}

func turn(t *testing.T, man *agentchat.Manager, id string, ok func(agentchat.Chat) bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		man.Step(t.Context(), time.Now())
		if c, _ := man.Get(id); ok(c) {
			return
		} else if time.Now().After(end) {
			t.Fatalf("its turn: %+v", c)
		}
	}
}

func TestAnAgentsAnswerAsItIsWritten(t *testing.T) {
	t.Parallel()
	m, man, h, path := newSayingRig(t)
	var p page
	id := strings.TrimSuffix(strings.TrimPrefix(path, chats+"/"), "/stream")
	s := streamOf(t, m.h, adaIP, path, "")
	p.add(t, s.until("the status", named("status", "working"))...)
	h.begin()
	h.say("I look it up first, in a file of the project.")
	h.blocks("assistant", obj{"type": "tool_use", "id": "t1", "name": "Read", "input": obj{"file_path": "x"}})
	p.add(t, s.until("the tool", named("tool", "running"))...)
	h.blocks("user", obj{"type": "tool_result", "tool_use_id": "t1"})
	h.begin()
	h.say("It is in the file that you named,")
	p.add(t, s.until("the answer's first words", named("delta", "It is in"))...)
	s.cut()

	// While nobody is there more is said, and a message comes.
	h.say(" at the top, where the settings begin.")
	if rec := m.do(adaIP, "POST", chats+"/"+id+"/messages", `{"text":"one more thing"}`); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	s = streamOf(t, m.h, adaIP, path, p.id)
	p.add(t, s.until("the rest", named("delta", "at the top"))...)
	if got := p.String(); !strings.HasPrefix(got, "question|It is in the file that you named, at the top") || !strings.HasSuffix(got, "|one more thing Read running,Read done") {
		t.Errorf("after the cut: %q", got)
	}
	// A stream without a last event begins the answer's text again.
	var other page
	o := streamOf(t, m.h, adaIP, path+"?after="+strings.Split(p.id, "~")[0], "")
	other.add(t, o.until("the text so far", named("delta", "It is in"))...)
	if got := other.String(); !strings.HasPrefix(got, "It is in the file that you named, at") {
		t.Errorf("anew: %q", got)
	}

	whole := "It is in the file that you named, at the top, where the settings begin."
	h.end(agentchat.Seen{State: "done", Text: whole})
	turn(t, man, id, func(c agentchat.Chat) bool { return c.Answered > 0 })
	p.add(t, s.until("the whole answer", named("message", "begin."))...)
	if got := p.String(); got != "question|"+whole+"|one more thing Read running,Read done" {
		t.Errorf("at the end: %q", got)
	}
	s.cut()

	// From the last event on nothing comes again; from the beginning all does, once.
	s = streamOf(t, m.h, adaIP, path, p.id)
	for _, e := range s.until("a status", named("status", "")) {
		if e.name != "status" {
			t.Errorf("again: %+v", e)
		}
	}
	var all page
	all.add(t, streamOf(t, m.h, adaIP, path, "").until("the answer", named("message", "begin."))...)
	if got := all.String(); got != "question|one more thing|"+whole+" " {
		t.Errorf("from the beginning: %q", got)
	}
	if ms, _, _ := man.Messages(id, 0); len(ms) != 3 {
		t.Errorf("stored: %+v", ms)
	}
}

// A chat that is kept goes to sleep when it is quiet: the stream says so, the list too, and a message wakes it.
func TestAChatThatSleepsInTheStream(t *testing.T) {
	t.Parallel()
	m, man, h, path := newSayingRig(t)
	m.write(strings.Replace(chatGroups, "about: Questions,", "about: Questions, keep: 30d,", 1))
	id := strings.Split(path, "/")[4]
	h.end(agentchat.Seen{State: "done", Text: "the answer"})
	turn(t, man, id, func(c agentchat.Chat) bool { return c.Answered > 0 && c.Turn == nil })
	s := streamOf(t, m.h, adaIP, path, "")
	s.until("the status", named("status", "idle"))
	h.end(agentchat.Seen{State: "running"})
	if rec := m.do(adaIP, "POST", chats+"/"+id+"/messages", `{"text":"another"}`); rec.Code != 200 { // the first turn came before keep
		t.Fatal(rec.Code, rec.Body)
	}
	turn(t, man, id, func(c agentchat.Chat) bool { return c.Turn != nil && c.Turn.Live })
	h.end(agentchat.Seen{State: "done", Text: "the next"})
	turn(t, man, id, func(c agentchat.Chat) bool { return c.Turn == nil && !c.Last.IsZero() })
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) { // a look passes over a chat whose last one is not over
		man.Step(t.Context(), time.Now().Add(25*time.Hour))
		if c, _ := man.Get(id); c.Sleeps() {
			break
		}
	}
	all := s.until("that it sleeps", named("status", `"asleep","since"`))
	if last := all[len(all)-1]; strings.Contains(last.data, "0001-") {
		t.Errorf("since when: %+v", last)
	}
	var l fleetapi.ChatList
	json.Unmarshal(m.do(adaIP, "GET", chats, "").Body.Bytes(), &l)
	if len(l.Sessions) != 1 || l.Sessions[0].Status != fleetapi.ChatAsleep || fmt.Sprint(l.Sessions[0].Can) != "[send end]" || l.Sessions[0].Last == nil {
		t.Errorf("the list: %+v", l)
	}
	if rec := m.do(adaIP, "POST", chats+"/"+id+"/messages", `{"text":"wake up"}`); rec.Code != 200 {
		t.Fatal(rec.Code, rec.Body)
	}
	said, awake := false, false // in either order
	s.until("its message, and that it is awake", func(e sseEvent) bool {
		said = said || named("message", "wake up")(e)
		if e.name == "status" {
			if awake = !strings.Contains(e.data, "asleep"); !awake {
				t.Errorf("still: %+v", e)
			}
		}
		return said && awake
	})
}

func TestAKeySplitOverTwoDeltasStaysIn(t *testing.T) {
	t.Parallel()
	m, man, h, path := newSayingRig(t)
	s := streamOf(t, m.h, adaIP, path, "")
	h.begin()
	h.say("Here is what you asked me for: " + streamKey[:10])
	all := s.until("words", named("delta", "Here"))
	h.say(streamKey[10:])
	h.say(strings.Repeat(" and so on", 20))
	h.end(agentchat.Seen{State: "done", Leak: true, Err: "a key"})
	turn(t, man, strings.Split(path, "/")[4], func(c agentchat.Chat) bool { return c.Answered > 0 })
	all = append(all, s.until("what is said instead", named("message", "could not answer"))...)
	for _, e := range all {
		if strings.Contains(e.data, "sk-") || strings.Contains(e.data, streamKey[10:]) || strings.Contains(e.data, "so on") {
			t.Errorf("out: %+v", e)
		}
	}
	var p page
	p.add(t, all...)
	if got := p.String(); strings.Contains(got, "Here") || strings.Count(got, "|") != 1 {
		t.Errorf("what was shown stays: %q", got)
	}
}

func TestAStreamEndsWithItsRight(t *testing.T) {
	t.Parallel()
	t.Run("an agent's", func(t *testing.T) {
		t.Parallel()
		m, _, h, path := newSayingRig(t)
		s := streamOf(t, m.h, adaIP, path, "")
		s.until("the status", named("status", "working"))
		m.write(strings.Replace(chatGroups, "profiles: [helpdesk]", "profiles: [other]", 1))
		s.ends(time.Second)
		for end := time.Now().Add(5 * time.Second); h.open() > 0; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("its container is still read")
			}
		}
		if r := streamOf(t, m.h, adaIP, path, ""); r.code != 404 {
			t.Errorf("once more: %d", r.code)
		}
	})
	for name, end := range map[string]func(c *chatRig){
		"a session's, no longer in the group": func(c *chatRig) { c.yaml(strings.Replace(c.groups(), "Stranger@Other.org, ", "", 1)) },
		"a session's, which cannot view":      func(c *chatRig) { c.yaml(strings.Replace(c.groups(), "[chat.view, chat.create", "[chat.create", 1)) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newChatRig(t)
			s := streamOf(t, c.h, outIP, chats+"/chat-out/stream", "")
			s.until("the status", named("status", "working"))
			end(c)
			s.ends(time.Second)
			c.f.write("claude-out", userLine("u9", "late"))
		})
	}
}

func userLine(id, text string) string {
	return fmt.Sprintf(`{"type":"user","uuid":%q,"message":{"content":%q}}`+"\n", id, text)
}

func TestASessionAsItGoes(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	path := chats + "/chat-out/stream"
	c.f.write("claude-out", userLine("u1", "fix it"))
	var p page
	s := streamOf(t, c.h, outIP, path, "")
	p.add(t, s.until("the first", named("message", "fix it"))...)

	at := time.Now()
	c.f.write("claude-out", `{"type":"assistant","uuid":"a1","message":{"content":[{"type":"text","text":"I run it."},{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"make"}}]}}`+"\n")
	first := s.until("its words", named("message", "I run it."))
	if took := time.Since(at); took > 400*time.Millisecond {
		t.Errorf("a line took %s", took)
	}
	p.add(t, first...)
	s.cut() // between two events of one line
	// Its cursor is the event's id, and good for /messages too: only the tool is left of the line.
	var last fleetapi.ChatStreamMessage
	var rest fleetapi.ChatMessages
	json.Unmarshal([]byte(first[len(first)-1].data), &last)
	json.Unmarshal(c.do(outIP, "GET", chats+"/chat-out/messages?after="+last.Cursor, "").Body.Bytes(), &rest)
	if last.Cursor != p.id || len(rest.Messages) != 1 || rest.Messages[0].Tool != "Bash" {
		t.Errorf("read on from %q (event %q): %+v", last.Cursor, p.id, rest)
	}

	c.f.write("claude-out", `{"type":"user","uuid":"r1","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}`+"\n"+`{"type":"assistant","uuid":"a2","mess`)
	s = streamOf(t, c.h, outIP, path, p.id)
	p.add(t, s.until("the tool's end", named("tool", "done"))...)
	if got := p.String(); got != "fix it|I run it. Bash running,Bash done" {
		t.Errorf("after the cut: %q", got)
	}
	s.cut()
	c.f.write("claude-out", `age":{"content":"It builds."}}`+"\n")
	s = streamOf(t, c.h, outIP, path, p.id)
	p.add(t, s.until("the end", named("message", "It builds."))...)
	if got := p.String(); got != "fix it|I run it.|It builds. Bash running,Bash done" {
		t.Errorf("a line in two parts: %q", got)
	}
	// The tool began before this cursor, and has its end all the same.
	line := strings.Index(c.f.transcript["claude-out"], `{"type":"user","uuid":"r1"`)
	var tail page
	tail.add(t, streamOf(t, c.h, outIP, path+fmt.Sprintf("?after=claude-out.%d", line), "").until("the end", named("message", "It builds."))...)
	if got := tail.String(); got != "It builds. Bash done" {
		t.Errorf("from the middle: %q", got)
	}

	c.f.mu.Lock()
	for i := range c.f.sessions {
		if c.f.sessions[i].Name == "chat-out" {
			c.f.sessions[i].Status, c.f.sessions[i].Claude = fleetapi.StatusIdle, "claude-new"
		}
	}
	c.f.mu.Unlock()
	s.until("the status", named("status", `"idle","since"`))
	c.f.write("claude-new", userLine("u1", "after a clear"))
	s.until("the new one's", named("message", "after a clear"))
	for _, bad := range []string{"x", "claude-out.-1", "claude-out.1.x", "a.1.2.3"} {
		if r := streamOf(t, c.h, outIP, path, bad); r.code != 400 {
			t.Errorf("%q: %d", bad, r.code)
		}
	}
	if r := streamOf(t, c.h, outIP, chats+"/chat-friend/stream", ""); r.code != 404 {
		t.Errorf("another's: %d %s", r.code, r.body)
	}
}

func TestStreamsAreCountedAndFreed(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	path := chats + "/chat-out/stream"
	var open []*sse
	for range fleetapi.ChatMaxHeld {
		s := streamOf(t, c.h, outIP, path, "")
		s.until("the status", named("status", ""))
		open = append(open, s)
	}
	if s := streamOf(t, c.h, outIP, path, ""); s.code != 429 {
		t.Errorf("one more: %d", s.code)
	}
	if code := c.do(outIP, "GET", chats+"/chat-out/messages", "").Code; code != 200 {
		t.Errorf("a read beside them: %d", code)
	}
	for _, s := range open {
		s.cut()
	}
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if s := streamOf(t, c.h, outIP, path, ""); s.code == 200 {
			break
		} else if time.Now().After(end) {
			t.Fatalf("places are not freed: %d", s.code)
		}
	}
}

// stuck is a client that takes nothing after the first byte.
type stuck struct {
	*httptest.ResponseRecorder
	deadline time.Time
}

func (s *stuck) SetWriteDeadline(t time.Time) error { s.deadline = t; return nil }
func (s *stuck) Write(p []byte) (int, error) {
	time.Sleep(time.Until(s.deadline))
	return 0, errors.New("i/o timeout")
}

func TestASlowClientIsCut(t *testing.T) {
	t.Parallel()
	w := &stuck{ResponseRecorder: httptest.NewRecorder()}
	e := newEvents(w, func() error { return nil })
	at := time.Now()
	if err := e.send("message", "1", strings.Repeat("x", 1<<20)); err == nil || time.Since(at) > 2*streamSlow {
		t.Errorf("%v after %s", err, time.Since(at))
	}
	// A right that goes while a long event is on its way ends it.
	n := 0
	e = newEvents(httptest.NewRecorder(), func() error { n++; return errors.New("gone") })
	if err := e.send("message", "1", strings.Repeat("x", 1<<20)); err == nil || n != 1 {
		t.Errorf("%v, asked %d times", err, n)
	}
}

func TestAStreamPings(t *testing.T) {
	was := streamPing
	streamPing = 50 * time.Millisecond
	t.Cleanup(func() { streamPing = was })
	c := newChatRig(t)
	s := streamOf(t, c.h, outIP, chats+"/chat-out/stream", "")
	s.until("a ping", named("ping", "{}"))
	s.cut()
	for range s.got {
	}
	for end := time.Now().Add(5 * time.Second); strings.Contains(stacks(), "server.chatStream("); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("it goes on without its client")
		}
	}
}

func stacks() string {
	b := make([]byte, 4<<20)
	return string(b[:runtime.Stack(b, true)])
}

func TestTheListSaysMore(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	c.f.sessions = append(c.f.sessions, fleetapi.DeskSession{Name: "chat-asks", Command: "claude", Claude: "claude-asks", Owner: "op@example.com", Running: true, Status: fleetapi.StatusWaiting},
		fleetapi.DeskSession{Name: "lead-shop", Label: "lead shop", Command: "claude", Claude: "claude-lead", Running: true, Status: fleetapi.StatusIdle})
	c.f.questions = map[string]*fleetapi.ChatQuestion{"claude-asks": {ID: "t1"}, "claude-lead": {ID: "t0"}}
	c.f.write("claude-out", userLine("u1", strings.Repeat("long ", 60))+`{"type":"assistant","uuid":"a1","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{}}]}}`+"\n")
	var l fleetapi.ChatList
	json.Unmarshal(c.do(opIP, "GET", chats, "").Body.Bytes(), &l)
	by := map[string]fleetapi.ChatSession{}
	for _, s := range l.Sessions {
		by[s.ID] = s
	}
	out, desk := by["chat-out"], by["desk-1"]
	if out.Kind != "chat" || desk.Kind != "desk" || out.Question || by["chat-friend"].Question || fmt.Sprint(out.Can) != "[send stop answer end]" {
		t.Errorf("%+v", l)
	}
	// chat-friend waits on a permission, and the lead on nothing: neither is a question.
	if lead := by["lead-shop"]; !by["chat-asks"].Question || lead.Question || lead.Kind != "lead" || lead.Project != "shop" {
		t.Errorf("%+v", l)
	}
	if out.Last == nil || out.Last.Role != "user" || len([]rune(out.Last.Text)) != 160 || desk.Last != nil {
		t.Errorf("last: %+v %+v", out.Last, desk.Last)
	}
	l = fleetapi.ChatList{}
	json.Unmarshal(c.do(ramIP, "GET", chats, "").Body.Bytes(), &l)
	if len(l.Sessions) != 1 || fmt.Sprint(l.Sessions[0].Can) != "[send answer]" {
		t.Errorf("one who may not end: %+v", l)
	}
	m, _, _, path := newSayingRig(t)
	var one fleetapi.ChatSession
	json.Unmarshal(m.do(adaIP, "GET", strings.TrimSuffix(path, "/stream"), "").Body.Bytes(), &one)
	if one.Kind != "agent" || one.Last == nil || one.Last.Text != "question" || fmt.Sprint(one.Can) != "[send end stop]" {
		t.Errorf("an agent's: %+v", one)
	}
}

func (f *chatFake) set(name string, change func(*fleetapi.DeskSession)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.sessions {
		if f.sessions[i].Name == name {
			change(&f.sessions[i])
		}
	}
}

func (f *chatFake) asks(claude string, q *fleetapi.ChatQuestion) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.questions[claude] = q
}

// A group with desk.view alone streams what its entry names, and nothing else, until the entry goes.
func TestDeskViewStreamsWhatItNames(t *testing.T) {
	t.Parallel()
	c := deskRig(t)
	for _, id := range []string{"desk-1", "chat-friend", "chat-op", "lead-sh", "lead-none"} {
		if s := streamOf(t, c.h, outIP, chats+"/"+id+"/stream", ""); s.code != 404 {
			t.Errorf("%s: %d %s", id, s.code, s.body)
		}
	}
	if s := streamOf(t, c.h, palIP, chats+"/lead-docs/stream", ""); s.code == 200 {
		t.Error("fleet.board alone streams a session")
	}
	c.f.write("claude-lead-docs", userLine("u1", "write it"))
	docs, shop := streamOf(t, c.h, outIP, chats+"/lead-docs/stream", ""), streamOf(t, c.h, outIP, chats+"/lead-shop/stream", "")
	docs.until("a message", named("message", "write it"))
	shop.until("the status", named("status", "asking"))
	b, err := os.ReadFile(c.file)
	if err != nil {
		t.Fatal(err)
	}
	c.yaml(strings.Replace(string(b), `sessions: ["lead-*"]`, `sessions: [lead-shop]`, 1))
	docs.ends(time.Second)
	c.f.write("claude-lead-shop", userLine("u1", "still here"))
	shop.until("a message", named("message", "still here"))
}

func TestAQuestionInTheStream(t *testing.T) {
	t.Parallel()
	c := deskRig(t)
	path := chats + "/lead-shop"
	const use = `{"type":"assistant","uuid":"a1","message":{"content":[{"type":"tool_use","id":"t1","name":"AskUserQuestion","input":{}}]}}` + "\n"
	c.f.write("claude-lead-shop", use)
	s := streamOf(t, c.h, outIP, path+"/stream", "")
	var p page
	p.add(t, s.until("the question", named("question", `"text":"Which?"`))...)
	s.cut()
	if rec := c.do(outIP, "POST", path+"/answer", `{"question":"t1","answers":[{"choices":["A"]}]}`); rec.Code != 403 {
		t.Errorf("a reader answers: %d", rec.Code)
	}
	s = streamOf(t, c.h, ramIP, path+"/stream", p.id)
	for _, e := range s.until("it again, for it is open", named("question", `"id":"t1"`)) {
		if e.name == "tool" {
			t.Errorf("twice: %+v", e)
		}
	}
	if rec := c.do(ramIP, "POST", path+"/answer", `{"question":"t1","answers":[{"choices":["A"]}]}`); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	// The status goes first, as it does: the transcript still says how it ended.
	c.f.set("lead-shop", func(s *fleetapi.DeskSession) { s.Status = fleetapi.StatusWorking })
	s.until("the status", named("status", "working"))
	c.f.asks("claude-lead-shop", nil)
	c.f.write("claude-lead-shop", `{"type":"user","uuid":"r1","message":{"content":[{"type":"tool_result","tool_use_id":"t1"}]},"toolUseResult":{"answers":{"Which?":"A"}}}`+"\n")
	end := s.until("its end", named("question", ""))
	if got := end[len(end)-1].data; got != `{"id":"t1","answered":true}` {
		t.Errorf("its end: %s", got)
	}
	// Who was away meanwhile hears it too.
	streamOf(t, c.h, outIP, path+"/stream", p.id).until("its end", named("question", `"answered":true`))

	// A permission is no question; one that ends without a word is closed, once.
	c.f.set("lead-shop", func(s *fleetapi.DeskSession) { s.Status = fleetapi.StatusWaiting })
	for _, e := range s.until("the status", named("status", "asking")) {
		if e.name == "question" {
			t.Errorf("a permission: %+v", e)
		}
	}
	c.f.asks("claude-lead-shop", &fleetapi.ChatQuestion{ID: "t2"})
	c.f.write("claude-lead-shop", strings.Replace(use, `"t1"`, `"t2"`, 1))
	s.until("the next", named("question", `"id":"t2"`))
	c.f.set("lead-shop", func(s *fleetapi.DeskSession) { s.Status = fleetapi.StatusIdle })
	if end = s.until("its end", named("question", "")); end[len(end)-1].data != `{"id":"t2","closed":true}` {
		t.Errorf("cancelled: %+v", end)
	}
	if o := questionOver([]byte(`{"toolUseResult":"Error: cancelled"}`), "t3"); o.Answered || !o.Closed {
		t.Errorf("cancelled, as the transcript has it: %+v", o)
	}
}

func (f *chatFake) TranscriptEnd(ctx context.Context, user, id string, limit int) ([]byte, error) {
	f.mu.Lock()
	n := len(f.transcript[id])
	f.mu.Unlock()
	return f.TranscriptFrom(ctx, user, id, int64(max(0, n-limit)), limit)
}
