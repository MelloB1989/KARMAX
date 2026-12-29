package memory

import (
	"context"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
)

// With facts on, memory.correct goes to correctFact, which files the new value
// under the turn's source as it stands. A group's turn that has read a direct
// chat then tells the group what it read there.
func TestReview19ACorrectionAfterAPrivateReadIsNotTheGroupsOwn(t *testing.T) {
	for name, edit := range map[string]func(*Manager, context.Context, string, string) error{
		"correct": func(m *Manager, ctx context.Context, h, s string) error {
			_, err := m.Correct(WithEveryMemory(ctx), h, s)
			return err
		},
		"update": func(m *Manager, ctx context.Context, h, s string) error { return m.Update(WithEveryMemory(ctx), h, s) },
	} {
		for from, saw := range map[string]func(context.Context){
			"a direct chat":    func(ctx context.Context) { SawChat(ctx, "slack", "work", "D1") },
			"nobody knows who": func(ctx context.Context) { Saw(ctx, Source{}) },
		} {
			t.Run(name+", "+from, func(t *testing.T) {
				b, h := movedHandle(t)
				b.later(day)
				group := ChatSource("chat", "acct", "team", "ana", "m99", b.now)
				group.Group = true
				ctx := InTurn(WithSource(context.Background(), group), new(Turn))
				saw(ctx)
				if s := group.AfterTurn(ctx); !s.Apart && !s.Unsure {
					t.Fatalf("the turn does not know what it read: %+v", s)
				}
				if err := edit(b.m, ctx, h, "The staging host of Kite is cedar."); err != nil {
					t.Fatal(err)
				}
				if got := b.ask(which, TheOperator); !strings.Contains(got, "cedar") {
					t.Fatalf("the correction is not kept at all: %q", got)
				}
				if got := b.ask(which, inChat("bo", "team")); strings.Contains(got, "cedar") {
					t.Errorf("the group is told %q", got)
				}
			})
		}
	}
}

// Recall cuts the lines about related notes only for an asker known to be
// several, and a channel that anyone may join says "public", not "group".
func TestReview19APublicChannelHasItsRelatedLinesCut(t *testing.T) {
	for _, audience := range []string{"group", "public", ""} {
		s := SourceOf(bus.Event{Kind: bus.EventCommsMessage, Payload: map[string]any{"channel_type": "slack",
			"karmax_channel_id": "work", "channel_id": "C1", "sender_id": "U1", "message_id": "m", "audience": audience}})
		if at := s.Asker().at; !at.Direct && !at.several() {
			t.Errorf("audience %q: the related lines stay for %s", audience, at.Conversation)
		}
	}
}
