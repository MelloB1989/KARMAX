package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
)

type sendFunc func(ctx context.Context) (HarnessTurn, error)

func (f sendFunc) Send(ctx context.Context, _, _, _ string) (HarnessTurn, error) { return f(ctx) }

// newCircleCutRig is a cutRig with circles on, whose session is at work until
// it is cut and then ends as end says.
func newCircleCutRig(t *testing.T, end HarnessTurn) (*cutRig, *cutOwner, chan circle.Circle) {
	r := newCutRig(t, nil)
	in := make(chan circle.Circle, 9)
	r.a.SetHarnessBrain(NewHarnessBrain(sendFunc(func(ctx context.Context) (HarnessTurn, error) {
		c, _ := circle.From(ctx)
		in <- c
		<-ctx.Done()
		return end, ctx.Err()
	}), "agent:a", "agent", nil))
	r.a.SetCircles(true)
	o := &cutOwner{}
	r.a.SetTaskOwner(o)
	r.mustStart()
	return r, o, in
}

// A turn of another circle's session follows the same rule when a stop cuts
// it: run again if it did nothing, else told of once. It never becomes a task.
func TestACutTurnOfAnotherCircle(t *testing.T) {
	t.Setenv("KARMAX_COALESCE", "") // off: the journal row and notice at the Stop are the per-message path's; with lanes the next start tells once (lanes.recover)
	for name, c := range map[string]struct {
		end   HarnessTurn
		row   string
		notes int
	}{
		"did nothing":    {HarnessTurn{}, store.TurnRunning, 0},
		"nobody can say": {HarnessTurn{Unsure: true}, store.TurnFailed, 1},
		"acted":          {HarnessTurn{ToolCalls: []HarnessToolCall{{Name: "mcp__karmax__comms_send"}}}, store.TurnFailed, 1},
	} {
		t.Run(name, func(t *testing.T) {
			c.end.NoFallback = true
			r, o, in := newCircleCutRig(t, c.end)
			e := bus.WithConversation(bus.NewEvent(bus.EventWebhookFired, "a", map[string]any{
				"source": "slack", "audience": "group", "summary": "Ravi: is it ready?",
			}), bus.Conversation{Channel: "slack", ID: "T1/C1"})
			e.ID = "cut"
			if _, err := r.st.StartAgentTurn(store.AgentTurn{ID: "turn-cut", AgentID: "a", EventID: e.ID, EventKind: string(e.Kind),
				EventJSON: "{}", Attempt: 1, StartedAt: time.Now()}); err != nil {
				t.Fatal(err)
			}
			if err := r.a.Send(e); err != nil {
				t.Fatal(err)
			}
			if who := <-in; who.Own() {
				t.Fatalf("it ran as the operator's: %+v", who)
			}
			r.stopProcess()
			if row, n := r.row("cut"), r.notices(); row != c.row || len(n) != c.notes || len(o.taken) != 0 || len(r.told()) != 0 {
				t.Errorf("row %s, notices %q, tasks %d, told %q", row, n, len(o.taken), r.told())
			}
		})
	}
}

// A workflow's question for another circle has no row and no task: cut after it
// may have acted, the operator is told; otherwise only the workflow hears.
func TestACutQuestionForAnotherCircle(t *testing.T) {
	for name, unsure := range map[string]bool{"did nothing": false, "nobody can say": true} {
		t.Run(name, func(t *testing.T) {
			r, o, in := newCircleCutRig(t, HarnessTurn{Unsure: unsure, NoFallback: true})
			ctx := circle.With(r.ctx, circle.Of(memory.Source{Channel: "slack", Conversation: "slack:T1/C1", Chat: "T1/C1"}, "group", false))
			ended := make(chan error, 1)
			go func() {
				_, _, err := r.a.ChatDetailed(ctx, "answer Ravi", nil)
				ended <- err
			}()
			if who := <-in; who.Own() {
				t.Fatalf("it ran as the operator's: %+v", who)
			}
			r.stopProcess()
			if err := <-ended; err == nil {
				t.Error("the workflow was given an answer")
			}
			n := r.notices()
			if (len(n) == 1 && strings.Contains(n[0], "answer Ravi")) != unsure || len(n) > 1 || len(o.taken) != 0 {
				t.Errorf("notices %q, tasks %d", n, len(o.taken))
			}
		})
	}
}

// stuckHarness is a coding harness that does not end when it is told to.
type stuckHarness struct{ in, release chan struct{} }

func (stuckHarness) Manifest() tools.ToolManifest {
	return tools.ToolManifest{Name: "claude_code.call", Description: "stuck"}
}
func (s stuckHarness) Validate(map[string]any) error { return nil }
func (s stuckHarness) Execute(context.Context, map[string]any) (tools.ToolResult, error) {
	s.in <- struct{}{}
	<-s.release
	return tools.ToolResult{}, nil
}

// A loop's prompt goes to its harness past the main model. One still at work
// when the process ends is not run again by the next start.
func TestAHarnessLoopThatDoesNotEndIsClosed(t *testing.T) {
	t.Setenv("KARMAX_COALESCE", "") // off: the journal row and notice at the Stop are the per-message path's; with lanes the next start tells once (lanes.stillAtWork)
	r := newCutRig(t, nil)
	h := stuckHarness{make(chan struct{}, 1), make(chan struct{})}
	defer close(h.release)
	r.a.tools = append(r.a.tools, h)
	r.mustStart()
	e := bus.NewEvent(bus.EventScheduledJob, "a", map[string]any{"payload": map[string]any{
		"harness": "claude", "loop": "digest", "prompt": "make the digest"}})
	e.ID = "cut"
	if _, err := r.st.StartAgentTurn(store.AgentTurn{ID: "turn-cut", AgentID: "a", EventID: e.ID, EventKind: string(e.Kind),
		EventJSON: "{}", Attempt: 1, StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := r.a.Send(e); err != nil {
		t.Fatal(err)
	}
	<-h.in
	r.stopProcess()
	if row, n := r.row("cut"), r.notices(); row != store.TurnFailed || len(n) != 1 {
		t.Errorf("row %s, notices %q", row, n)
	}
}
