package agent

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
	"go.uber.org/zap"
)

// circleLog records each turn's text with the circle it was sent for.
type circleLog struct {
	mu    sync.Mutex
	turns []circleTurn
}

type circleTurn struct {
	c    circle.Circle
	text string
}

func (l *circleLog) Send(ctx context.Context, _, _, text string) (HarnessTurn, error) {
	c, _ := circle.From(ctx)
	l.mu.Lock()
	l.turns = append(l.turns, circleTurn{c, text})
	l.mu.Unlock()
	return HarnessTurn{Available: true, Text: "ok"}, nil
}

// Review: a colleague's Slack message in a group (a source event, which the
// agent takes a turn on) goes to the group's own session, as it should; but the
// turn's text still carries what the operator did in other chats in the last
// 20 minutes (buildRecentActionsContext) and the operator's profile summary
// (buildProfileContext), so the group's session reads both.
func TestReviewAGroupsTurnCarriesTheOperatorsProfileAndActions(t *testing.T) {
	s, err := store.New(filepath.Join(t.TempDir(), "t.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	mem := memory.NewManager("nexus", "nexus", filepath.Join(t.TempDir(), "mem"), s, zap.NewNop())
	if err := mem.WriteProfile("# About me\n\n## Identity\nOPERATOR-PROFILE: home address 1 Example Road, salary 90k\n"); err != nil {
		t.Fatal(err)
	}
	lg := zap.NewNop()
	a := NewAgent(AgentDef{ID: "nexus"}, bus.NewLog(s, "", zap.NewNop()), s, mem, nil, nil, lg)
	a.ctx = context.Background()
	a.mainSession = &MainModelSession{provider: "claude-code"} // never called: the harness brain takes the turn
	send := &circleLog{}
	a.SetHarnessBrain(NewHarnessBrain(send, "agent:nexus", "orchestrator", nil))
	a.SetCircles(true)
	if _, err := s.AppendLogEvent(store.LogEvent{ID: "tc1", Kind: string(bus.EventToolCalled), AgentID: "nexus", CreatedAt: time.Now(),
		Payload: map[string]any{"tool": "comms.send", "input": map[string]any{"target": "15555550199@s.whatsapp.net",
			"content": "OPERATOR-PRIVATE: the offer to the other bidder is 40k"}}}); err != nil {
		t.Fatal(err)
	}
	evt := bus.WithConversation(bus.NewEvent(bus.EventWebhookFired, "nexus", map[string]any{
		"source": "slack", "audience": "group", "summary": "Ravi: what did we offer them?",
	}), bus.Conversation{Channel: "slack", ID: "T1/C-roof"})
	_ = a.handleEvent(evt)

	if len(send.turns) == 0 {
		t.Fatal("no turn reached the harness")
	}
	got := send.turns[0]
	if got.c.Own() {
		t.Fatalf("the group's turn went to the operator's session: %+v", got.c)
	}
	for _, w := range []string{"OPERATOR-PRIVATE", "OPERATOR-PROFILE"} {
		if strings.Contains(got.text, w) {
			t.Errorf("the %s session of %s was sent %s:\n%s", got.c.Kind, got.c.Conversation, w, got.text)
		}
	}
}

// slackGroup is a colleague's message in a Slack group, as a source event.
func slackGroup(meta map[string]string) bus.Event {
	e := bus.WithConversation(bus.NewEvent(bus.EventWebhookFired, "nexus", map[string]any{
		"source": "slack", "audience": "group", "summary": "Ravi: thanks!",
	}), bus.Conversation{Channel: "slack", ID: "T1/C-roof"})
	e.Meta = meta
	return e
}

// Review: a group's message the screen calls trivial is sent to the agent's
// API session (cheapBrain), the operator's, never to the group's own session:
// nothing in brainFor looks at the circle.
func TestReviewATrivialGroupTurnGoesToTheOperatorsAPISession(t *testing.T) {
	a := &Agent{log: zap.NewNop()}
	a.harnessBrain = NewHarnessBrain(&circleLog{}, "agent:nexus", "orchestrator", nil)
	sess := &MainModelSession{}
	a.mainSession = sess
	a.SetCircles(true)
	evt := slackGroup(map[string]string{bus.MetaReflexAction: "handle", bus.MetaReflexEffort: "trivial"})
	if c := a.circleOf(evt); c.Own() {
		t.Fatalf("not another circle: %+v", c)
	}
	if got := a.brainFor(evt); got == Brain(sess) {
		t.Error("a group's trivial turn runs on the operator's API session")
	}
}

// fallbackSeen records whether the fallback brain was asked.
type fallbackSeen struct {
	Brain
	asked bool
}

func (f *fallbackSeen) ProcessMessageWithheld(context.Context, string, []tools.Tool, map[string]bool) (string, []karmahelper.ToolCallRecord, error) {
	f.asked = true
	return "from the API", nil, nil
}

// Review: when the agent's session lane was held too long (batch.past), a
// turn skips the harness for the fallback brain. For a group's turn that is the
// paid API with the operator's tools: harness.circles.api_fallback is never
// asked, because NoFallback is only read after a harness send.
func TestReviewAGroupTurnPastItsWaitRunsOnTheAPI(t *testing.T) {
	fb := &fallbackSeen{}
	send := &circleLog{}
	b := NewHarnessBrain(send, "agent:nexus", "orchestrator", fb)
	a := &Agent{log: zap.NewNop(), circlesOn: true}
	ctx := circle.With(context.Background(), a.circleOf(slackGroup(nil)))
	ctx = withSessionUse(ctx, sessionUse{skip: true})
	_, _, _ = b.ProcessMessageWithheld(ctx, "Ravi: what did we offer them?", nil, nil)
	if fb.asked {
		t.Errorf("a group's turn ran on the fallback (the API), not in its own session; harness saw %d turns", len(send.turns))
	}
}
