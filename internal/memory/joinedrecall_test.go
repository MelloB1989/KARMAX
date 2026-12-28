package memory

import (
	"context"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
)

// Threads of one space are read by the same people: a turn in one is no less
// known for what it read in the other, by a tool call's joined turn and by the
// conversation of a session after a restart too.
func TestAJoinedTurnThatReadASiblingThread(t *testing.T) {
	thread := func(id string) Source {
		return SourceOf(bus.WithConversation(bus.Event{Kind: bus.EventWebhookFired, Payload: map[string]any{"source": "gchat"}},
			bus.Conversation{Channel: "gchat", ID: "work/spaces/A/threads/" + id, Wider: "work/spaces/A"}))
	}
	one, two, space := thread("1"), thread("2"), ChatSource("gchat", "work", "spaces/A", "", "", time.Now())
	db, bg := review20Store(t), context.Background()
	run := new(Turn)
	call := InTurn(bg, JoinTurns(new(Turn), run))
	TurnFrom(call).In(NewConversations(db).Of("agent:a", "one", false))
	Saw(call, two)
	Saw(call, space)
	later := InTurn(bg, new(Turn))
	TurnFrom(later).In(NewConversations(db).Of("agent:a", "one", true))
	for name, ctx := range map[string]context.Context{"the call": call, "its run": InTurn(bg, run), "after a restart": later} {
		if s := one.AfterTurn(ctx); s.Apart || s.Unsure {
			t.Errorf("%s: apart %v, unsure %v", name, s.Apart, s.Unsure)
		}
		if s := aGroup().AfterTurn(ctx); !s.Apart && !s.Unsure {
			t.Errorf("%s: another chat is told as if it had read nothing", name)
		}
	}
}

// Each call of a tool joins a turn of its own with the turn it is made in. The
// calls are counted as that one turn.
func TestTheCallsOfOneTurnAreCountedOnce(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsOff)
	who := aGroup().Asker()
	count := func(ctx context.Context, found, told int) { r.m.countRule(ctx, who, found, told, 0) }
	bg, run, caller := context.Background(), new(Turn), new(Turn)
	count(InTurn(bg, JoinTurns(new(Turn), run)), 2, 0)         // told nothing yet
	count(InTurn(bg, JoinTurns(new(Turn), run, caller)), 1, 1) // now it was
	count(InTurn(bg, run), 1, 0)
	count(InTurn(bg, caller), 1, 0)
	k := r.f.counter.kinds[who.kind()]
	if k == nil || *k != (ruleCount{turns: 1, notes: 5}) {
		t.Fatalf("one turn is counted as %+v", k)
	}
	count(InTurn(bg, JoinTurns(new(Turn), new(Turn))), 1, 0)
	if *k != (ruleCount{turns: 2, nothing: 1, notes: 6}) {
		t.Errorf("with another turn: %+v", *k)
	}
}
