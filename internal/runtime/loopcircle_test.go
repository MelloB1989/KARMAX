package runtime

import (
	"context"
	"errors"
	"testing"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

func gateOn(t *testing.T) {
	t.Helper()
	circle.SetGate(true, nil)
	t.Cleanup(func() { circle.SetGate(false, nil) })
}

// Whom a loop's run is for: the operator only when nothing outside started it.
func TestWhoseALoopsRunIs(t *testing.T) {
	gateOn(t)
	group := map[string]any{"event_kind": "comms.message", "channel_type": "slack", "karmax_channel_id": "T1", "channel_id": "C1", "audience": "group"}
	for name, c := range map[string]struct {
		trigger loopkit.Trigger
		want    circle.Kind
	}{
		"its schedule":         {loopkit.Trigger{Kind: loopkit.TriggerSchedule}, circle.Operator},
		"by hand":              {loopkit.Trigger{Kind: loopkit.TriggerManual}, circle.Operator},
		"a bare retry":         {loopkit.Trigger{Kind: "retry"}, circle.Operator},
		"a retry of a message": {loopkit.Trigger{Kind: "retry", Payload: group}, circle.Group},
		"a group's message":    {loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: group}, circle.Group},
		"an unsigned webhook":  {loopkit.Trigger{Kind: loopkit.TriggerWebhook, Payload: map[string]any{"route": "/x"}}, circle.Unknown},
		"a signed webhook":     {loopkit.Trigger{Kind: loopkit.TriggerWebhook, Payload: map[string]any{"route": "/x", bus.PayloadSenderVerified: true}}, circle.Operator},
	} {
		k := &loopKit{rt: &KarmaxRuntime{log: zap.NewNop()}, loopName: "l", trigger: c.trigger}
		got, ok := circle.From(k.whose(context.Background()))
		if !ok || got.Kind != c.want {
			t.Errorf("%s: %s, want %s", name, got.Kind, c.want)
		}
	}
}

// A task runs with a shell: only one that the operator's own turn made runs,
// and it says so in its row.
func TestATaskRunsOnlyWhenTheOperatorsWorkMadeIt(t *testing.T) {
	rt := &KarmaxRuntime{log: zap.NewNop()}
	if _, ok := rt.taskCircle(t.Context(), store.Task{}); !ok {
		t.Fatal("with people off a task is stopped")
	}
	gateOn(t)
	person := circle.Of(colleague, "dm", false)
	for name, c := range map[string]struct {
		circle string
		want   bool
	}{
		"the operator's": {circle.Stored(circle.Own(t.Context(), circle.ByApp)), true},
		"a colleague's":  {circle.Stored(circle.With(t.Context(), person)), false},
		"nobody's":       {circle.Stored(t.Context()), false},
	} {
		ctx, ok := rt.taskCircle(t.Context(), store.Task{Circle: c.circle})
		if ok != c.want {
			t.Errorf("%s: runs %v, want %v", name, ok, c.want)
		}
		if got, _ := circle.From(ctx); ok && got.Kind != circle.Operator {
			t.Errorf("%s: its rounds are %s", name, got.Kind)
		}
	}
}

// With the gate on, a session opened with no circle is refused by the harness.
func TestASessionWithoutACircleIsRefused(t *testing.T) {
	r := newCircleRig(t, fakeLogin, false)
	gateOn(t)
	if _, err := r.sender.Send(context.Background(), "agent:a", "agent", "hello"); !errors.Is(err, circle.ErrNoCircle) {
		t.Errorf("no circle: %v", err)
	}
	if _, err := r.host.sup.Send(turnOf(colleague, "dm", false), "agent:a", "agent", "hello"); !errors.Is(err, circle.ErrNotTheirs) {
		t.Errorf("a colleague in the operator's session: %v", err)
	}
	if n := len(spawnsIn(t, r.spawns)); n != 0 {
		t.Errorf("%d sessions started", n)
	}
	if turn, err := r.sender.Send(turnOf(colleague, "dm", false), "agent:a", "agent", "hello"); err != nil || turn.Text != "ok" {
		t.Errorf("a colleague in their own: %+v %v", turn, err)
	}
	if turn, err := r.sender.Send(circle.Own(t.Context(), circle.ByApp), "agent:a", "agent", "hello"); err != nil || turn.Text != "ok" {
		t.Errorf("the operator: %+v %v", turn, err)
	}
}

// A loop that asks gets an error it can tell, and does not use up the one time
// the person is told.
func TestALoopsAskIsNotTheOneTimeAPersonIsTold(t *testing.T) {
	r := newCircleRig(t, "", false)
	who := turnOf(colleague, "dm", false)
	if turn, err := r.sender.Send(circle.Asking(who), "agent:a", "agent", "q"); !errors.Is(err, circle.ErrCantNow) || turn.Text != "" {
		t.Errorf("a loop's ask: %+v %v", turn, err)
	}
	var said []string
	for range 3 {
		turn, _ := r.sender.Send(who, "agent:a", "agent", "q")
		said = append(said, turn.Text)
	}
	if said[0] != circleCantNow || said[1] != "" || said[2] != "" {
		t.Errorf("the person was told %q", said)
	}
	if turn, _ := r.sender.Send(turnOf(friend, "dm", false), "agent:a", "agent", "q"); turn.Text != circleCantNow {
		t.Error("another person was not told")
	}
}

// A request that a restart recovers says whose it is.
func TestAJournalledRequestKeepsItsCircle(t *testing.T) {
	gateOn(t)
	req := &agent.Request{ID: "r", Circle: circle.Stored(circle.Own(t.Context(), circle.ByApp))}
	back, err := agent.RequestFromJSON(req.JSON())
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := circle.Decode(back.Circle); !ok || !c.Own() {
		t.Errorf("%+v %v", c, ok)
	}
}
