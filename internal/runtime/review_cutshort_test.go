package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/workclaim"
	"go.uber.org/zap"
)

// A question whose turn a restart cut after "half way" and before an answer:
// the one who asked is told once.

type saidTo struct {
	mu    sync.Mutex
	lines []string
	fail  error
}

func (s *saidTo) to(a *agent.Agent) {
	a.SetStatusSend(func(channel, target, text string) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.fail != nil {
			return s.fail
		}
		s.lines = append(s.lines, channel+"/"+target+": "+text)
		return nil
	})
}

func (s *saidTo) all() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.lines...)
}

func spokeIn(t *testing.T, rt *KarmaxRuntime, chat, text string) {
	t.Helper()
	must(t, rt.store.SaveChannelMessage(store.StoredChannelMessage{ID: "out-" + text, ChannelID: chat, ChannelType: "whatsapp", Direction: "outbound", Content: text}))
}

// reopen makes the turn's row what a kill before it was closed leaves.
func reopen(t *testing.T, rt *KarmaxRuntime, event string) {
	t.Helper()
	_, err := rt.store.DB().Exec(`UPDATE agent_turns SET status = 'running', finished_at = NULL WHERE event_id = ?`, event)
	must(t, err)
	time.Sleep(5 * time.Millisecond)
}

func TestACutQuestionIsToldOfOnce(t *testing.T) {
	t.Setenv("KARMAX_COALESCE", "")
	for _, chat := range []string{"op", "friend"} {
		t.Run(chat, func(t *testing.T) {
			rt, a := laneRuntime(t)
			var said saidTo
			said.to(a)
			cutRow(t, rt, "q", chat, "how is the report", "")
			spokeIn(t, rt, chat, "half way")
			rt.resumeInterruptedTurns()
			if got := said.all(); len(got) != 1 || !strings.HasPrefix(got[0], "wa/"+chat+": ") || strings.Contains(got[0], "\n") {
				t.Fatalf("said %q", got)
			}
			reopen(t, rt, "q") // killed again before its row was closed
			rt.resumeInterruptedTurns()
			if got := said.all(); len(got) != 1 {
				t.Errorf("a second kill says it again: %q", got)
			}
		})
	}
}

// The channel is not up yet at the start: it is told when it is, once.
func TestACutQuestionIsToldOfWhenTheChannelIsUp(t *testing.T) {
	t.Setenv("KARMAX_COALESCE", "")
	rt, a := laneRuntime(t)
	said := saidTo{fail: comms.NotSent(errors.New("not connected"))}
	said.to(a)
	cutRow(t, rt, "q", "op", "how is the report", "")
	spokeIn(t, rt, "op", "half way")
	rt.resumeInterruptedTurns()
	said.mu.Lock()
	said.fail = nil
	said.mu.Unlock()
	rt.resumeInterruptedTurns()
	rt.resumeInterruptedTurns()
	if got := said.all(); len(got) != 1 {
		t.Fatalf("said %q", got)
	}
}

// With lanes: only something said on the way is told of, never a final answer.
func TestACutLaneQuestionIsToldOfOnce(t *testing.T) {
	for _, tc := range []struct {
		name  string
		final bool
		want  int
	}{{"half way", false, 1}, {"the answer", true, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("KARMAX_COALESCE", "1ns")
			rt, a := laneRuntime(t)
			var said saidTo
			said.to(a)
			cutRow(t, rt, "q", "op", "how is the report", "comms.send")
			row, _, err := rt.store.AgentTurnByEvent("q")
			must(t, err)
			_, err = rt.store.AddLaneEvent(store.LaneEvent{EventID: "q", AgentID: "a", Lane: "op", EventJSON: row.EventJSON})
			must(t, err)
			must(t, rt.store.StartTurnBatch(store.TurnBatch{ID: "b", AgentID: "a", EventIDs: []string{"q"}, Lanes: []string{"op"}, StartedAt: time.Now().Add(-time.Minute)}))
			must(t, rt.store.MarkBatchActed("b", []string{"q"}, "comms.send"))
			must(t, rt.store.BeginTurnSend(store.TurnSend{ID: "s", BatchID: "b", ChannelID: "wa", Chat: "op", Content: tc.name, Final: tc.final}))
			must(t, rt.store.EndTurnSend("s", true))
			spokeIn(t, rt, "op", tc.name)
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			must(t, a.Start(ctx))
			for range 5 {
				time.Sleep(50 * time.Millisecond)
				rt.resumeInterruptedTurns()
			}
			if got := said.all(); len(got) != tc.want {
				t.Errorf("said %q, want %d", got, tc.want)
			}
		})
	}
}

// One actor: what an owner said on the way is no answer when it dies after it.
// Today's route takes the question up, so nobody is told to ask again.
func TestACutOwnersQuestionIsTakenUp(t *testing.T) {
	t.Setenv("KARMAX_COALESCE", "1ns")
	c := newClaims(t, "on", "1")
	rt, desk := c.rt, c.rt.workDesk()
	rt.agents = agent.NewRegistry(rt.bus, rt.store, zap.NewNop())
	a, err := rt.agents.Register(agent.AgentDef{ID: "a"}, nil, nil, nil)
	must(t, err)
	var said saidTo
	said.to(a)
	it := c.item(work.Actor{Kind: work.Orchestrator, Session: "s1"})
	row := workclaim.ActorRow{Who: workclaim.WhoOwner, Owner: "orchestrator s1", Item: it.ID, Log: "q", Ask: true, Took: true,
		Due: time.Now().Add(time.Hour).Unix(), At: time.Now().Unix()}
	raw, _ := json.Marshal(row)
	must(t, rt.store.KVSet("workactor", "q", string(raw), time.Hour))
	if ok, _, _, err := desk.Speak(t.Context(), "q", workclaim.WhoOwner+"#turn:wake", "half way"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	e := bus.NewEvent(bus.EventScheduledJob, "a", map[string]any{"job_id": "work-item", agent.WorkAnswersKey: "q"})
	e.ID = "wake"
	ev, _ := json.Marshal(e)
	_, err = rt.store.StartAgentTurn(store.AgentTurn{ID: "t", AgentID: "a", EventID: "wake", EventKind: string(e.Kind), EventJSON: string(ev), Attempt: 1, StartedAt: time.Now().Add(-time.Minute)})
	must(t, err)
	_, err = rt.store.AddLaneEvent(store.LaneEvent{EventID: "wake", AgentID: "a", Lane: "job", EventJSON: string(ev)})
	must(t, err)
	must(t, rt.store.StartTurnBatch(store.TurnBatch{ID: "b", AgentID: "a", EventIDs: []string{"wake"}, Lanes: []string{"job"}, StartedAt: time.Now().Add(-time.Minute)}))
	must(t, rt.store.MarkBatchActed("b", []string{"wake"}, "comms.send"))
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	must(t, a.Start(ctx))
	for range 5 {
		time.Sleep(50 * time.Millisecond)
		rt.resumeInterruptedTurns()
	}
	r, err := desk.Who("q")
	must(t, err)
	if r.Who != workclaim.WhoRoute || r.Spoke != "" || r.Fails != 1 {
		t.Errorf("the half-way word still counts as the answer: %+v", r)
	}
	if got := said.all(); len(got) != 0 {
		t.Errorf("told to ask again though it is taken up: %q", got)
	}
}
