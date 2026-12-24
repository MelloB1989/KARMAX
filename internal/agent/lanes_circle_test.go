package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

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
	r := laneAgent(t, "0s", withCircles(&heard{}))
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
			for _, w := range q.events {
				if w.folded != nil {
					counted += w.folded.N
					if len(w.folded.From) != 1 {
						t.Errorf("counted in %s: news from %v", w.lane, w.folded.From)
					}
				}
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
	l.mu.Lock()
	l.queues = map[string]*laneQueue{}
	l.mu.Unlock()
}

// The bound holds again once what waited is screened.
func TestNewsIsFoldedOnceScreened(t *testing.T) {
	t.Setenv("KARMAX_COALESCE_MAX_LANE", "5")
	r := laneAgent(t, "0s", (&heard{}).listen)
	if err := r.a.Pause(); err != nil {
		t.Fatal(err)
	}
	urgent := posted("room", "the roof is on fire")
	urgent.Meta = map[string]string{bus.MetaReflexAction: "handle", bus.MetaReflexUrgency: "1"}
	r.send(urgent)
	for i := range 20 {
		r.send(posted("room", fmt.Sprintf("news %d.", i)))
	}
	l := r.a.laneSet()
	l.mu.Lock()
	for _, q := range l.queues {
		if len(q.events) != 21 {
			t.Errorf("%d wait, want all 21 until they are screened", len(q.events))
		}
	}
	l.mu.Unlock()
	if err := r.a.Resume(); err != nil {
		t.Fatal(err)
	}
	r.waitIdle()
	if all := strings.Join(r.session.turns(), "\n"); !strings.Contains(all, "the roof is on fire") || !strings.Contains(all, "news 19.") {
		t.Errorf("read:\n%s", all)
	}
}

// A turn cut off before turns were kept to one circle is taken apart.
func TestATurnOfTwoCirclesIsTakenApart(t *testing.T) {
	r := laneAgent(t, "0s", withCircles(&heard{}))
	a, b := r.a.laneSet().newWaiting(posted("room", "x"), r.clock.Now()), r.a.laneSet().newWaiting(posted("hall", "y"), r.clock.Now())
	if oneCircle([]*waiting{a, b}) || !oneCircle([]*waiting{a, a}) {
		t.Error("two rooms are one circle, or one is two")
	}
}
