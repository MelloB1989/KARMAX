package memory

import (
	"context"
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
)

// What a turn read by a tool is before it when it saves a note.
func TestANoteAfterAReadElsewhereIsNotTheChatsOwn(t *testing.T) {
	own := aGroup()
	for name, x := range map[string]struct {
		read func(context.Context)
		want origin
	}{
		"nothing":                           {func(context.Context) {}, originKnown},
		"its own chat":                      {func(ctx context.Context) { SawChat(ctx, "whatsapp", "", own.Chat) }, originKnown},
		"a direct chat":                     {func(ctx context.Context) { SawChat(ctx, "whatsapp", "", "1555@s.whatsapp.net") }, originDirect},
		"another group":                     {func(ctx context.Context) { SawChat(ctx, "whatsapp", "", "2@g.us") }, originUnknown},
		"nobody can say what":               {func(ctx context.Context) { Saw(ctx, Source{}) }, originUnknown},
		"its own note, after a direct chat": {func(ctx context.Context) { was := own; was.Apart = true; Saw(ctx, was) }, originDirect},
		"its own note, half unknown":        {func(ctx context.Context) { was := own; was.Unsure = true; Saw(ctx, was) }, originUnknown},
		"its own, then another":             {func(ctx context.Context) { SawChat(ctx, "whatsapp", "", own.Chat); SawChat(ctx, "slack", "w", "D1") }, originDirect},
	} {
		ctx := InTurn(WithSource(context.Background(), own), new(Turn))
		x.read(ctx)
		s := own.AfterTurn(ctx)
		if s.origin() != x.want {
			t.Errorf("%s: %+v", name, s)
		}
		if told := own.Asker().may(s); told != (x.want == originKnown) {
			t.Errorf("%s: its chat is told it: %v", name, told)
		}
		// A reminder or a job may say in its text what the turn read.
		evt := bus.Event{Kind: bus.EventTimerFired, Payload: CarrySource(ctx, nil)}
		if later := SourceOf(evt); later.origin() != x.want {
			t.Errorf("%s: the turn of its reminder: %+v", name, later)
		}
	}
}
