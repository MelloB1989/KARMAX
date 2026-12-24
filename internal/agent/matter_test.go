package agent

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
)

func matterAgent(t *testing.T) *Agent {
	t.Helper()
	s, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	a := NewAgent(AgentDef{ID: "m", Name: "M", Provider: "openai", Model: "gpt-4o"}, bus.NewLog(s, "", zap.NewNop()), s,
		memory.NewManager("m", "m", t.TempDir(), s, zap.NewNop()), nil, nil, zap.NewNop())
	a.SetOperatorChats([]string{operatorChat})
	a.SetMatterOf(func(_ context.Context, e bus.Event) string { s, _ := e.Payload["item"].(string); return s })
	return a
}

func news(item string) bus.Event {
	return bus.NewEvent(bus.EventWebhookFired, "m", map[string]any{"item": item, "route": "github"})
}

func ownerWake(item string) bus.Event {
	return bus.NewEvent(bus.EventScheduledJob, "m", map[string]any{"item": item, "job_id": "work-item", WorkAnswersKey: "b1"})
}

// A matter's turns go to its session one at a time; the operator's own talk
// and what the circle says is another's never do.
func TestAMattersTurnsGoToItsSession(t *testing.T) {
	a := matterAgent(t)
	ctx, leave := a.matterContext(t.Context(), []bus.Event{news("w1")})
	if MatterOf(ctx) != "w1" || MatterOnce(ctx) {
		t.Fatalf("matter %q", MatterOf(ctx))
	}
	second := make(chan string)
	go func() {
		c, l := a.matterContext(context.Background(), []bus.Event{news("w1")})
		second <- MatterOf(c)
		l()
	}()
	select {
	case <-second:
		t.Fatal("two turns of one matter at once")
	case <-time.After(100 * time.Millisecond):
	}
	leave()
	if got := <-second; got != "w1" {
		t.Fatalf("second turn: %q", got)
	}
	eventually(t, "the queue is dropped when idle", func() bool { return matterQueuesLive() == 0 })

	op := bus.NewEvent(bus.EventCommsMessage, "m", map[string]any{"item": "w1", "channel_id": operatorChat, "channel_type": "whatsapp", "from": "op"})
	if c, l := a.matterContext(t.Context(), []bus.Event{op}); MatterOf(c) != "" {
		t.Error("the operator's own chat went into a matter's session")
	} else {
		l()
	}
	other := bus.NewEvent(bus.EventCommsMessage, "m", map[string]any{"item": "w1", "channel_id": "120363000000000001@g.us", "channel_type": "whatsapp",
		"audience": "group", "sender_name": "dana", "chat_id": "120363000000000001@g.us"})
	if a.circleOf(other).Own() {
		t.Skip("the circle calls this chat the operator's: nothing to show")
	}
	if c, l := a.matterContext(t.Context(), []bus.Event{other}); MatterOf(c) != "" {
		t.Errorf("another circle's message went into a matter's session: circle %+v", a.circleOf(other))
	} else {
		l()
	}
	if c, l := a.matterContext(t.Context(), []bus.Event{news("w1"), news("w2")}); MatterOf(c) != "" {
		t.Error("a turn of two matters went into one's session")
	} else {
		l()
	}
}

// A person's question is their circle's (circles.go), never a matter's: it
// does not wait behind a slow turn of the matter, and goes to no matter's
// session. (The question-first order and the one-off session past
// MatterQuestionWait are for a matter's own questions, which the circles
// leave to nobody since integration-next5.)
func TestAQuestionNeverWaitsBehindAMatter(t *testing.T) {
	a := matterAgent(t)
	question := bus.NewEvent(bus.EventCommsMessage, "m", map[string]any{"item": "w1", "channel_id": "15550100002@s.whatsapp.net",
		"channel_type": "whatsapp", "from": "15550100002@s.whatsapp.net", "sender_name": "dana"})
	if !a.asksSomebody(question) || a.asksSomebody(ownerWake("w1")) || a.asksSomebody(news("w1")) {
		t.Fatal("what asks somebody")
	}
	_, leave := a.matterContext(t.Context(), []bus.Event{news("w1")}) // a slow turn
	defer leave()
	done := make(chan string, 1)
	go func() {
		c, l := a.matterContext(context.Background(), []bus.Event{question})
		done <- MatterOf(c)
		l()
	}()
	select {
	case got := <-done:
		if got != "" {
			t.Errorf("a person's question went into the matter's session %q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("a person's question waited behind the matter's slow turn")
	}
}
