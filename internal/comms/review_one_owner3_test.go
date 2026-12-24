package comms

import (
	"context"
	"testing"
)

// Third independent review of "one matter, one session" (24554542): the door
// as it is live, where a send that names no event is checked as the open
// turn's of its chat instead of refused.

func review3Live(t *testing.T, check AnswerCheck) {
	was := strictDoor
	strictDoor = false
	SetAnswerCheck(check)
	t.Cleanup(func() { strictDoor = was; SetAnswerCheck(nil) })
}

// A task's result for dana goes out while a turn is open in dana's chat on a
// message somebody else answered. It is not that turn's: dana must get it.
func TestReview3ATasksResultIsNotTheOpenTurns(t *testing.T) {
	review3Live(t, func(_ context.Context, event, _, _ string) (bool, string, string, error) {
		return event == "", "the owner", "yes", nil // q1 is answered; what answers nothing may go
	})
	defer Carry(AnsweringIn(AnsweringFor(t.Context(), "route", "q1"), "turn:1"), "dana")()
	for _, p := range []string{"task", ProducerLoop} {
		if err := Door(context.Background(), Exit{Way: WayMessage, Target: "dana", Text: "the report you asked for", Producer: p}, func(context.Context) error { return nil }); err != nil {
			t.Errorf("%s: dana never gets the report: %v", p, err)
		}
	}
}

// A tool call that comes back over HTTP (`karmax call`, how a harness session
// sends) has no turn in its context. The door knows the turn by its chat, but
// a source names a chat with its account, and a tool without.
func TestReview3AToolCallOverHTTPIsKnownByItsChat(t *testing.T) {
	review3Live(t, func(_ context.Context, event, _, _ string) (bool, string, string, error) {
		return event == "", "the owner", "yes", nil
	})
	// agent.chatOf gives the conversation's id, sources/gchat: "<account>/<space>".
	defer Carry(AnsweringIn(AnsweringFor(t.Context(), "route", "q1"), "turn:1"), "a@example.com/spaces/1")()
	sent := 0
	_ = Guarded(context.Background(), Outgoing{Service: "gchat", Account: "a@example.com", Target: "spaces/1", Text: "a second answer"}, func(context.Context) error { sent++; return nil })
	if sent != 0 {
		t.Error("q1 is answered, and a second answer went out")
	}
}
