package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

// Lanes together with the sessions of other circles (KARMAX_PEOPLE=on).

// withCircles is a rig's agent with circles on, and what listens to it.
func withCircles(h *heard) func(*Agent) {
	return func(a *Agent) { h.listen(a); a.SetCircles(true) }
}

// circleTurns is a harness that notes whose session each turn went to.
type circleTurns struct {
	mu    sync.Mutex
	seen  []circleTurn
	reply func(ctx context.Context, c circle.Circle, p string) (HarnessTurn, error)
}

func (s *circleTurns) Send(ctx context.Context, _, _, p string) (HarnessTurn, error) {
	if p == laneProbePrompt {
		return HarnessTurn{Available: true, Text: "OK"}, nil
	}
	c, _ := circle.From(ctx)
	s.mu.Lock()
	s.seen = append(s.seen, circleTurn{c, p})
	reply := s.reply
	s.mu.Unlock()
	if reply != nil {
		return reply(ctx, c, p)
	}
	return HarnessTurn{Available: true, Text: "ok"}, nil
}

func (s *circleTurns) all() []circleTurn {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]circleTurn(nil), s.seen...)
}

func TestAPartyIsOfOneCircle(t *testing.T) {
	r := laneAgent(t, "0s", nil)
	ours := hook("one", "build done")
	nobodys := bus.NewEvent(bus.EventWebhookFired, "a", map[string]any{"route": "fleet", "source": "slack", "body": `{"task":"one"}`})
	if r.a.partyOf(ours) != r.a.partyOf(nobodys) {
		t.Fatal("with circles off the party of an event changed")
	}
	r.a.SetCircles(true)
	if r.a.partyOf(ours) == r.a.partyOf(nobodys) {
		t.Error("what KARMAX began and what nobody can be named for share a turn")
	}
}

// A burst of another circle, its retries in parts, and what they are shown stay
// in that circle's session; what is open is the operator's to hear of.
func TestABurstOfAnotherCircleStaysInItsSession(t *testing.T) {
	var h heard
	r := laneAgent(t, "0s", withCircles(&h))
	s := &circleTurns{}
	gate := make(chan struct{})
	failed := false
	s.reply = func(_ context.Context, c circle.Circle, p string) (HarnessTurn, error) {
		if strings.Contains(p, "holding") {
			<-gate
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if strings.Contains(p, "first of all") && !failed {
			failed = true
			return HarnessTurn{NoFallback: true}, errors.New("one bad moment")
		}
		return HarnessTurn{Available: true, Text: "ok"}, nil
	}
	r.a.SetHarnessBrain(withFallback(s))
	// Something is open, which only the operator may hear of.
	l := r.a.laneSet()
	l.leaveOpen(&turnBatch{id: "12345678-open"}, &turnDid{At: r.clock.Now(), About: []string{"SECRET-OPEN"}}, []string{"SECRET-OPEN"})

	r.send(posted("room", "holding"))
	eventually(t, "the room's turn", func() bool { return len(s.all()) == 1 })
	r.send(posted("room", "first of all"), posted("room", "then this"), posted("room", "and never mind"))
	r.waitScreened(3)
	r.send(says(operatorChat, "what is open?"))
	eventually(t, "the operator's turn beside it", func() bool {
		for _, turn := range s.all() {
			if strings.Contains(turn.text, "what is open?") {
				return true
			}
		}
		return false
	})
	close(gate)
	r.waitIdle()

	parts := 0
	for _, turn := range s.all() {
		if strings.Contains(turn.text, "what is open?") {
			if !turn.c.Own() || !strings.Contains(turn.text, "SECRET-OPEN") {
				t.Errorf("the operator's turn, for %q:\n%s", turn.c.Kind, turn.text)
			}
			continue
		}
		if turn.c.Own() || !strings.Contains(turn.c.Conversation, "room") {
			t.Errorf("a turn of the room went to %+v", turn.c)
		}
		if strings.Contains(turn.text, "SECRET-OPEN") || strings.Contains(turn.text, "left.close") {
			t.Errorf("the room is told what is open:\n%s", turn.text)
		}
		if strings.Contains(turn.text, "## What came after") {
			parts++
		}
	}
	if !failed || parts == 0 {
		t.Errorf("failed %v, %d turns were shown what came after", failed, parts)
	}
}

// A turn of another circle that may only read still goes to its own session,
// where the tools that act are refused it by what its token says; a refusal is
// not something it did.
func TestAReadingTurnOfAnotherCircleIsRefusedInItsSession(t *testing.T) {
	var h heard
	r := laneAgent(t, "0s", withCircles(&h))
	send := &lookTool{name: "comms.send"}
	r.a.mu.Lock()
	r.a.allTools = []tools.Tool{send}
	r.a.mu.Unlock()
	fallback := 0
	only := 0
	s := &circleTurns{}
	s.reply = func(ctx context.Context, _ circle.Circle, p string) (HarnessTurn, error) {
		res, _ := r.a.ExecuteTool(FromSession(context.Background(), ctx), "comms.send", map[string]any{})
		s.mu.Lock()
		defer s.mu.Unlock()
		if reads := strings.Contains(p, "## Only read this"); reads != res.IsError {
			t.Errorf("only reading %v, refused %v (%s)", reads, res.IsError, res.Error)
		} else if reads {
			only++
		}
		return HarnessTurn{Available: true, Text: "ok"}, nil
	}
	r.a.SetHarnessBrain(NewHarnessBrain(s, "k", "agent", &brainFunc{f: func(string) (string, []karmahelper.ToolCallRecord, error) {
		fallback++
		return "", nil, nil
	}}))
	if err := r.a.Pause(); err != nil {
		t.Fatal(err)
	}
	var evs []bus.Event
	for i := range 160 {
		evs = append(evs, posted("room", fmt.Sprintf("part %03d ", i)+strings.Repeat("words ", 320)))
	}
	r.send(evs...)
	if err := r.a.Resume(); err != nil {
		t.Fatal(err)
	}
	r.waitIdle()
	if only == 0 || fallback != 0 {
		t.Errorf("%d turns only read, and %d went to the operator's session", only, fallback)
	}
}

func TestARefusedCallIsNotActing(t *testing.T) {
	bad := func(name string) karmahelper.ToolCallRecord {
		return karmahelper.ToolCallRecord{Name: name, Error: errors.New("tool call failed")}
	}
	b := &turnBatch{of: "a"}
	r := laneAgent(t, "0s", nil)
	ctx := FromSession(context.Background(), r.a.laneContext(context.Background(), b))
	NoteRefused(ctx, "comms.send")
	NoteRefused(context.Background(), "gmail.send")
	calls := []karmahelper.ToolCallRecord{bad("mcp__karmax__comms_send"), bad("mcp__karmax__comms_send"), bad("mcp__karmax__gmail_send"), {Name: "comms.send"}}
	if got := b.refusals.without(calls); len(got) != 3 || got[1].Name != "mcp__karmax__gmail_send" {
		t.Errorf("left %+v", got)
	}
	for n, want := range map[int]bool{1: false, 2: true} { // the second failed, and nothing says it was refused
		if _, acted := r.a.laneSet().whatItDid(b, r.clock.Now(), nil, &turnFailure{calls: calls[:n], err: errors.New("cut off")}); acted != want {
			t.Errorf("%d call(s): acted %v", n, acted)
		}
	}
}

// News that is not screened yet waits for that, however much waits: one of it
// may be urgent. One circle's news is never counted in another's.
func TestOnlyScreenedNewsOfOneCircleIsFolded(t *testing.T) {
	r := laneAgent(t, "0s", func(a *Agent) {
		withCircles(&heard{})(a)
		a.SetScreener(func(_ context.Context, e bus.Event) (bus.Event, bool) { return e, true })
	})
	l := r.a.laneSet()
	l.cfg.MostInLane, l.cfg.MostInAll = 100, 4
	news := func(n int, screened bool, rooms ...string) {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.queues = map[string]*laneQueue{}
		for i := range n {
			w := l.newWaiting(posted(rooms[i%len(rooms)], fmt.Sprintf("n%d", i)), r.clock.Now())
			w.pos, w.screened = l.nextPos(), screened
			q := l.queues[w.lane]
			if q == nil {
				q = &laneQueue{key: w.lane, held: true}
				l.queues[w.lane] = q
			}
			q.insert(w)
		}
	}
	left := func() (n, counted int) {
		l.mu.Lock()
		defer l.mu.Unlock()
		for _, q := range l.queues {
			n += len(q.events)
			own := len(q.events)
			for _, w := range q.events {
				if w.folded != nil {
					counted += w.folded.N
					own += w.folded.N
				}
			}
			if own != 5 && own != 10 { // as many as it was sent
				t.Errorf("%s answers for %d", q.key, own)
			}
		}
		return n, counted
	}
	news(10, false, "room")
	l.bound("")
	if n, _ := left(); n != 10 {
		t.Errorf("%d of 10 not screened are left", n)
	}
	news(10, true, "room", "hall")
	l.bound("")
	if n, counted := left(); n != 4 || counted != 6 {
		t.Errorf("%d left, %d counted; want 4 and 6", n, counted)
	}
	// Two circles fold into two lines, so room for one line and one more is none.
	for most, want := range map[int]bool{2: false, 3: true} {
		l.cfg.MostInAll = most
		l.mu.Lock()
		w := l.newWaiting(posted("hall", "one more"), r.clock.Now())
		if got := l.hasRoom(w); got != want {
			t.Errorf("at most %d: room %v", most, got)
		}
		l.mu.Unlock()
	}
	l.mu.Lock()
	l.queues = map[string]*laneQueue{}
	l.mu.Unlock()
}

// A turn cut off before turns were kept to one circle is taken apart: what
// nobody can be named for is not answered beside the operator's own.
func TestATurnOfTwoCirclesIsTakenApart(t *testing.T) {
	r := laneAgent(t, "0s", nil)
	release := r.busyWith()
	r.send(hook("one", "build done"), bus.NewEvent(bus.EventWebhookFired, "a", map[string]any{"route": "fleet", "source": "slack", "body": `{"task":"one","text":"STRANGE-WORDS"}`}))
	r.waitScreened(2)
	release()
	open := r.session.hold()
	before := r.waitTurns(2)
	if last := before[1]; !strings.Contains(last, "build done") || !strings.Contains(last, "STRANGE-WORDS") {
		t.Fatalf("the two were not in one turn:\n%s", last)
	}
	if err := r.a.Stop(); err != nil {
		t.Fatal(err)
	}
	// Cut before it may answer: a turn that reaches its session late would
	// otherwise find both open and may finish, with nothing left to take apart.
	if !r.a.laneSet().wait(20 * time.Second) {
		t.Fatal("the stopped turn did not end")
	}
	r.a.SetCircles(true)
	open()
	r.restart()
	r.waitIdle()
	for _, p := range r.session.turns()[2:] {
		if strings.Contains(p, "STRANGE-WORDS") {
			t.Errorf("answered:\n%s", p)
		}
	}
	if all := strings.Join(r.session.turns()[2:], "\n"); !strings.Contains(all, "build done") {
		t.Errorf("what KARMAX began was lost:\n%s", all)
	}
}

// A storm takes in the lanes of its own circle only.
func TestAStormIsOfOneCircle(t *testing.T) {
	r := laneAgent(t, "0s", nil)
	l := r.a.laneSet()
	l.mu.Lock()
	defer l.mu.Unlock()
	add := func(name, whose string) *laneQueue {
		w := l.newWaiting(alarm(name, false), r.clock.Now())
		w.pos, w.screened, w.circle = l.nextPos(), true, whose
		q := &laneQueue{key: w.lane, events: []*waiting{w}}
		l.queues[w.lane] = q
		return q
	}
	head := add("cpu", "own")
	add("disk", "own")
	add("net", "group:x")
	if b := l.claim(&candidate{q: head, take: head.events, session: true}); len(b.events) != 2 || !oneCircle(b.events) {
		t.Errorf("%d alarms in the turn, want the two of its circle", len(b.events))
	}
	l.queues = map[string]*laneQueue{}
}

// With lanes off and no fallback, a session's failure goes back as next12's
// does: with what ran, in every circle.
func TestWithoutLanesAFailureGoesBackAsBefore(t *testing.T) {
	h := NewHarnessBrain(failingSend{HarnessTurn{ToolCalls: shellCalls(1)}}, "k", "agent", nil)
	room := circle.With(context.Background(), circle.Circle{Kind: circle.Group, Conversation: "room"})
	for _, ctx := range []context.Context{context.Background(), room} {
		if _, calls, err := h.ProcessMessageWithheld(ctx, "x", nil, nil); err == nil || len(calls) != 1 {
			t.Errorf("%d calls, want 1 (%v)", len(calls), err)
		}
	}
}
