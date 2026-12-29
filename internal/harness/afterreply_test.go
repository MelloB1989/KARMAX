package harness

import (
	"bufio"
	"context"
	"encoding/json"
	"testing"
	"time"
)

type writeFunc func([]byte) (int, error)

func (f writeFunc) Write(p []byte) (int, error) { return f(p) }

// heldSession is a session without a process: the test is its reader, and hands
// it the lines. wrote hears each turn written to it, turns each background turn.
func heldSession() (s *Session, wrote chan string, turns chan Turn) {
	wrote, turns = make(chan string, 4), make(chan Turn, 4)
	s = &Session{slot: make(chan struct{}, 1), closed: make(chan struct{}), exited: make(chan struct{}), events: make(chan event, 64)}
	s.stdin = bufio.NewWriter(writeFunc(func(p []byte) (int, error) { wrote <- string(p); return len(p), nil }))
	s.onBackground = func(t Turn, _ func(Turn)) { turns <- t }
	return s, wrote, turns
}

func says(t *testing.T, s *Session, lines ...string) {
	t.Helper()
	for _, l := range lines {
		var ev event
		if err := json.Unmarshal([]byte(l), &ev); err != nil {
			t.Fatal(err)
		}
		s.dispatch(ev)
	}
}

const (
	lineBegun  = `{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"mine"}}}`
	lineText   = `{"type":"assistant","message":{"content":[{"type":"text","text":"mine"}]}}`
	lineResult = `{"type":"result","subtype":"success","result":"mine","total_cost_usd":1}`
	lineOwn    = `{"type":"assistant","message":{"content":[{"type":"text","text":"bg"},{"type":"tool_use","id":"t1","name":"Bash","input":{}}]}}`
	lineOwnEnd = `{"type":"result","subtype":"success","result":"bg","total_cost_usd":3}`
)

type sent struct {
	turn Turn
	err  error
}

// A turn the session starts by itself while a caller is about to write, after it
// found the session free, is not that caller's: it is reported as the session's
// own, and the caller writes after it and gets their own answer.
func TestATurnRightBeforeAWriteIsNotTheCallers(t *testing.T) {
	for name, over := range map[string]bool{"over before the write": true, "still running": false, "a stray result too": true} {
		t.Run(name, func(t *testing.T) {
			s, wrote, turns := heldSession()
			out, begun := make(chan sent, 1), make(chan struct{})
			go func() {
				turn, err := s.send(context.Background(), "hello", 5*time.Second, nil, nil, func() {
					says(t, s, lineOwn)
					if over {
						says(t, s, lineOwnEnd)
					}
					if name == "a stray result too" {
						says(t, s, lineOwnEnd)
					}
					close(begun)
				})
				out <- sent{turn, err}
			}()
			<-begun
			if !over {
				select {
				case <-wrote:
					t.Error("written while the session's own turn ran")
					wrote <- ""
				case <-time.After(100 * time.Millisecond):
				}
				says(t, s, lineOwnEnd)
			}
			<-wrote
			says(t, s, lineText, lineResult)
			if got := <-out; got.err != nil || got.turn.Text != "mine" || len(got.turn.ToolCalls) != 0 {
				t.Errorf("the caller got %q with %d calls (%v)", got.turn.Text, len(got.turn.ToolCalls), got.err)
			}
			select {
			case bg := <-turns:
				if bg.Text != "bg" || len(bg.ToolCalls) != 1 {
					t.Errorf("reported %q with %d calls, want bg with 1", bg.Text, len(bg.ToolCalls))
				}
			case <-time.After(time.Second):
				t.Error("the turn was not reported")
			}
		})
	}
}

// ask sends text; hold, if not nil, keeps the caller at the first text of its
// answer until it is closed, and the call returns once the caller is there.
func ask(t *testing.T, ctx context.Context, s *Session, wrote chan string, hold chan struct{}) chan sent {
	t.Helper()
	out, there := make(chan sent, 1), make(chan struct{}, 4)
	go func() {
		turn, err := s.Send(ctx, "hello", 5*time.Second, func(Event) {
			if hold != nil {
				there <- struct{}{}
				<-hold
			}
		})
		out <- sent{turn, err}
	}()
	if hold != nil {
		<-wrote
		says(t, s, lineBegun)
		<-there
	}
	return out
}

// A turn the session starts by itself right after a reply, before the caller
// has read that reply, is reported whole.
func TestATurnRightAfterAReplyIsReportedWhole(t *testing.T) {
	s, wrote, turns := heldSession()
	hold := make(chan struct{})
	first := ask(t, context.Background(), s, wrote, hold)
	says(t, s, lineText, lineResult, lineOwn, lineOwn, lineOwnEnd)
	close(hold)
	got := <-first
	if got.err != nil || got.turn.Text != "mine" || len(got.turn.ToolCalls) != 0 {
		t.Errorf("the caller got %q with %d calls (%v)", got.turn.Text, len(got.turn.ToolCalls), got.err)
	}
	select {
	case bg := <-turns:
		if got.turn.CostUSD != 1 || bg.CostUSD != 2 {
			t.Errorf("charged %v and %v, want 1 and 2 of the 3 in all", got.turn.CostUSD, bg.CostUSD)
		}
		if bg.Text != "bg" || len(bg.ToolCalls) != 2 {
			t.Errorf("reported %q with %d calls, want bg with 2", bg.Text, len(bg.ToolCalls))
		}
	case <-time.After(time.Second):
		t.Error("the turn was not reported")
	}
}

// Someone who writes right after a reply waits for the turn the session started
// meanwhile, and gets their own answer, not that turn's.
func TestWhoWritesRightAfterAReplyGetsTheirOwnAnswer(t *testing.T) {
	s, wrote, turns := heldSession()
	hold := make(chan struct{})
	first := ask(t, context.Background(), s, wrote, hold)
	says(t, s, lineText, lineResult, lineOwn)
	close(hold)
	<-first
	next := ask(t, context.Background(), s, wrote, nil)
	early := false
	select {
	case <-wrote:
		early = true
		t.Error("written while the session's own turn ran")
	case <-time.After(100 * time.Millisecond):
	}
	says(t, s, lineOwnEnd)
	if !early {
		<-wrote
	}
	says(t, s, lineText, lineResult)
	if got := <-next; got.err != nil || got.turn.Text != "mine" {
		t.Errorf("the next caller got %q (%v), want its own answer", got.turn.Text, got.err)
	}
	select {
	case bg := <-turns:
		if bg.Text != "bg" || len(bg.ToolCalls) != 1 {
			t.Errorf("reported %q with %d calls, want bg with 1", bg.Text, len(bg.ToolCalls))
		}
	case <-time.After(time.Second):
		t.Error("the turn was not reported")
	}
}

// A caller whose time runs out when its whole answer is there takes it: the
// session may be in its next turn by then, which is not the rest of this one.
func TestACallerWhoseAnswerIsThereTakesIt(t *testing.T) {
	for range 20 {
		s, wrote, turns := heldSession()
		ctx, cancel := context.WithCancel(context.Background())
		hold := make(chan struct{})
		first := ask(t, ctx, s, wrote, hold)
		says(t, s, lineText, lineResult, lineOwn)
		cancel()
		close(hold)
		if got := <-first; got.err != nil || got.turn.Text != "mine" {
			t.Fatalf("the caller got %q (%v)", got.turn.Text, got.err)
		}
		says(t, s, lineOwnEnd)
		select {
		case bg := <-turns:
			if bg.Text != "bg" || bg.Late || len(bg.ToolCalls) != 1 {
				t.Fatalf("reported %q late %v with %d calls, want bg with 1", bg.Text, bg.Late, len(bg.ToolCalls))
			}
		case <-time.After(time.Second):
			t.Fatal("the turn was not reported")
		}
	}
}

// lineIDOf is the uuid a written line carries.
func lineIDOf(t *testing.T, line string) string {
	t.Helper()
	var m struct {
		UUID string `json:"uuid"`
	}
	if err := json.Unmarshal([]byte(line), &m); err != nil || m.UUID == "" {
		t.Fatalf("the written line has no uuid: %s (%v)", line, err)
	}
	return m.UUID
}

func lifecycle(id, state string) string {
	return `{"type":"command_lifecycle","command_uuid":"` + id + `","state":"` + state + `"}`
}

// namingSession is a heldSession whose process has said, in a first turn, which
// written line it takes up, as Claude Code does for a line with a uuid.
func namingSession(t *testing.T) (*Session, chan string, chan Turn) {
	t.Helper()
	s, wrote, turns := heldSession()
	first := ask(t, context.Background(), s, wrote, nil)
	id := lineIDOf(t, <-wrote)
	says(t, s, lifecycle(id, "queued"), lifecycle(id, "started"), lineText, lineResult)
	if got := <-first; got.err != nil || got.turn.Text != "mine" {
		t.Fatalf("the first turn: %q (%v)", got.turn.Text, got.err)
	}
	return s, wrote, turns
}

// A turn the session starts by itself just after a line was written, before the
// process takes that line up, is the session's own: nobody asked for it.
func TestATurnRightAfterAWriteIsNotTheCallers(t *testing.T) {
	const ownResult = `{"type":"result","subtype":"success","result":"bg","total_cost_usd":3}`
	for name, folded := range map[string]bool{"the line gets a turn after it": false, "the line is taken up within it": true} {
		t.Run(name, func(t *testing.T) {
			s, wrote, turns := namingSession(t)
			ctx := context.WithValue(context.Background(), writeKey{}, "caller")
			answer := ask(t, ctx, s, wrote, nil)
			id := lineIDOf(t, <-wrote)
			says(t, s, `{"type":"system","subtype":"init"}`, lineOwn, lifecycle(id, "queued"))
			if c := s.turnContext(); c != nil {
				t.Error("the session's own turn runs as the caller's")
			}
			if !folded {
				says(t, s, ownResult)
			}
			says(t, s, lifecycle(id, "started"))
			if c := s.turnContext(); c == nil || c.Value(writeKey{}) != "caller" {
				t.Error("the caller's turn does not run as the caller's")
			}
			says(t, s, lineText, `{"type":"result","subtype":"success","result":"mine","total_cost_usd":4,"user_message_uuids":["`+id+`"]}`)
			got := <-answer
			if got.err != nil || got.turn.Text != "mine" || len(got.turn.ToolCalls) != 0 {
				t.Errorf("the caller got %q with %d calls (%v)", got.turn.Text, len(got.turn.ToolCalls), got.err)
			}
			select {
			case bg := <-turns:
				if bg.Text != "bg" || len(bg.ToolCalls) != 1 || bg.Late {
					t.Errorf("reported %q with %d calls, late %v; want bg with 1", bg.Text, len(bg.ToolCalls), bg.Late)
				}
			case <-time.After(time.Second):
				t.Error("the session's own turn was not reported")
			}
		})
	}
}

type writeKey struct{}

// A caller who leaves while the session's own turn runs before theirs still
// hears their own answer, late, and the next caller waits for it.
func TestWhoLeavesBeforeTheirLineIsTakenHearsTheirAnswerLate(t *testing.T) {
	s, wrote, turns := namingSession(t)
	late := make(chan Turn, 2)
	s.onBackground = func(t Turn, claim func(Turn)) { // as the supervisor does
		if claim != nil {
			claim(t)
			return
		}
		turns <- t
	}
	ctx, leave := context.WithCancel(context.WithValue(context.Background(), writeKey{}, "caller"))
	left := make(chan error, 1)
	go func() {
		_, err := s.send(ctx, "hello", 5*time.Second, nil, func(t Turn) { late <- t }, nil)
		left <- err
	}()
	id := lineIDOf(t, <-wrote)
	says(t, s, lineOwn)
	leave()
	if err := <-left; err == nil {
		t.Fatal("the caller did not leave")
	}
	next := ask(t, context.Background(), s, wrote, nil)
	says(t, s, lineOwnEnd)
	if own := <-turns; own.Text != "bg" || own.Late {
		t.Errorf("own turn reported as %q, late %v", own.Text, own.Late)
	}
	select {
	case <-wrote:
		t.Fatal("the next line was written before the late answer")
	case <-time.After(50 * time.Millisecond):
	}
	says(t, s, lifecycle(id, "started"))
	if c := s.turnContext(); c == nil || c.Value(writeKey{}) != "caller" {
		t.Error("the late turn does not run as its caller's")
	}
	says(t, s, lineText, lineResult)
	select {
	case l := <-late:
		if l.Text != "mine" || !l.Late {
			t.Errorf("late answer %q, late %v", l.Text, l.Late)
		}
	case <-time.After(time.Second):
		t.Error("the late answer was lost")
	}
	id = lineIDOf(t, <-wrote)
	says(t, s, lifecycle(id, "started"), lineText, lineResult)
	if got := <-next; got.err != nil || got.turn.Text != "mine" {
		t.Errorf("the next caller got %q (%v)", got.turn.Text, got.err)
	}
}

// A caller has the whole time limit for their own turn, also when the session
// ran one of its own first, and also with a context that is never cancelled.
func TestTheTimeLimitStartsWhenTheLineIsTaken(t *testing.T) {
	cancelable, cancel := context.WithCancel(context.Background())
	defer cancel()
	for name, ctx := range map[string]context.Context{"can be cancelled": cancelable, "never cancelled": context.Background()} {
		t.Run(name, func(t *testing.T) {
			const limit = time.Second
			s, wrote, _ := namingSession(t)
			answer := make(chan sent, 1)
			go func() {
				turn, err := s.Send(ctx, "hello", limit, nil)
				answer <- sent{turn, err}
			}()
			id := lineIDOf(t, <-wrote)
			says(t, s, lineOwn)
			time.Sleep(limit * 6 / 10)
			says(t, s, lineOwnEnd, lifecycle(id, "started"))
			time.Sleep(limit * 6 / 10)
			says(t, s, lineText, lineResult)
			if got := <-answer; got.err != nil || got.turn.Text != "mine" {
				t.Errorf("got %q (%v)", got.turn.Text, got.err)
			}
		})
	}
}

// A process that never says which line it takes up is read as before.
func TestAProcessThatNamesNoLineAnswersAsBefore(t *testing.T) {
	s, wrote, _ := heldSession()
	for range 2 {
		answer := ask(t, context.Background(), s, wrote, nil)
		<-wrote
		says(t, s, lineText, lineResult)
		if got := <-answer; got.err != nil || got.turn.Text != "mine" {
			t.Fatalf("got %q (%v)", got.turn.Text, got.err)
		}
	}
}
