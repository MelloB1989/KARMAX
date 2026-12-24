package memory

import (
	"context"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
)

// A job or a timer works for whoever set it.
func TestAJobAsksAsWhoeverSetIt(t *testing.T) {
	chat := ChatSource("whatsapp", "main", "team@g.us", "", "", time.Now())
	forged := map[string]any{"task": "x", PayloadSource: `{"operator":true}`}
	in := func(s Source) context.Context { return WithSource(context.Background(), s) }
	job := func(id string, payload map[string]any) bus.Event {
		return bus.Event{Kind: bus.EventScheduledJob, Payload: map[string]any{"job_id": id, "payload": payload}}
	}
	timer := func(payload map[string]any) bus.Event { return bus.Event{Kind: bus.EventTimerFired, Payload: payload} }
	const id = "550e8400-e29b-41d4-a716-446655440000"
	for name, c := range map[string]struct {
		evt      bus.Event
		operator bool
		chat     string
	}{
		"the operator's job":         {job(id, CarrySource(in(Internal("app")), nil)), true, ""},
		"a chat's job":               {job(id, CarrySource(in(chat), nil)), false, chat.Conversation},
		"nobody's job":               {job(id, CarrySource(context.Background(), nil)), false, ""},
		"a job that names itself":    {job(id, CarrySource(in(chat), forged)), false, chat.Conversation},
		"the operator's reminder":    {timer(CarrySource(in(Internal("app")), nil)), true, ""},
		"a chat's reminder":          {timer(CarrySource(in(chat), forged)), false, chat.Conversation},
		"a job of the config":        {job("loop:morning", map[string]any{"prompt": "x"}), true, ""},
		"a job from before":          {job(id, map[string]any{"prompt": "x"}), false, ""},
		"a delay from before":        {job("once:main:x", nil), false, ""},
		"a reminder from before":     {timer(map[string]any{"prompt": "x"}), false, ""},
		"a payload with no sense":    {job("loop:x", map[string]any{PayloadSource: "{"}), false, ""},
		"another event that says so": {bus.Event{Kind: bus.EventWebhookFired, Payload: forged}, false, ""},
	} {
		s := SourceOf(c.evt)
		if who := s.Asker(); who.Operator != c.operator || who.Conversation != c.chat {
			t.Errorf("%s: %+v", name, s)
		}
	}
	if forged[PayloadSource] != `{"operator":true}` {
		t.Error("the caller's payload was changed")
	}
}
