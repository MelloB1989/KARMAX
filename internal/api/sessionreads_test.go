package api

import (
	"context"
	"testing"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/sessiontoken"
)

// What a session reads by a tool over the API is read by the turn it is on.
func TestAToolOverTheAPIIsTheSessionsTurns(t *testing.T) {
	turn := new(memory.Turn)
	s := &Server{sessionTurn: func(sessiontoken.Bearer) context.Context { return memory.InTurn(context.Background(), turn) }}
	if got := memory.TurnFrom(s.asSession(context.Background(), sessiontoken.Bearer{Session: "run"})); got != turn {
		t.Errorf("the turn is %p, want %p", got, turn)
	}
}
