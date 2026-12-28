package memory

import (
	"context"
	"testing"
)

// A conversation that a joined turn is part of is shown what each of the turns
// was; whose the joined work is, the turns it is joined with are not told.
func TestAJoinedTurnInAConversation(t *testing.T) {
	db, bg := review20Store(t), context.Background()
	run, call, caller := new(Turn), new(Turn), new(Turn)
	Saw(InTurn(bg, caller), directChat())
	joined := InTurn(WithSource(bg, aGroup()), JoinTurns(call, run, caller))
	TurnFrom(joined).In(NewConversations(db).Of("agent:a", "one", false))
	next := InTurn(bg, new(Turn))
	TurnFrom(next).In(NewConversations(db).Of("agent:a", "one", true))
	if s := aGroup().AfterTurn(next); !s.Apart || s.Unsure {
		t.Errorf("the conversation: apart %v, unsure %v", s.Apart, s.Unsure)
	}
	other := new(Turn)
	InTurn(WithSource(bg, aGroup()), JoinTurns(new(Turn), other))
	if s := directChat().AfterTurn(InTurn(bg, other)); s.Apart || s.Unsure {
		t.Errorf("a turn it is joined with: apart %v, unsure %v", s.Apart, s.Unsure)
	}
}
