package api

import (
	"context"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/sessiontoken"
)

// Where a session's reads are noted (SetSessionShown) is new for each request
// between turns. That does not make each request one of another turn, nor does it
// hide that the turn changed (SetSessionNotes).
func TestShownDoesNotStandForTheTurn(t *testing.T) {
	srv := newWorkerServer(t)
	shown := new(memory.Turn)
	srv.SetSessionShown(func(sessiontoken.Bearer) *memory.Turn { return memory.JoinTurns(new(memory.Turn), shown) })
	notes := new(memory.Turn)
	srv.SetSessionNotes(func(string) *memory.Turn { return notes })
	srv.SetSessionSource(func(string) memory.Source { return memory.Internal("app") }, false)
	ctx := srv.asSession(context.Background(), sessiontoken.Bearer{Session: "run"})
	if turnOver(ctx) {
		t.Fatal("a request within one turn is taken for another's")
	}
	memory.Saw(ctx, memory.ChatSource("slack", "work", "D1", "U1", "m", time.Now()))
	if s := memory.Internal("app").AfterTurn(memory.InTurn(context.Background(), shown)); !s.Apart {
		t.Error("what the session read is not noted where it is shown")
	}
	notes = new(memory.Turn)
	if !turnOver(ctx) {
		t.Error("the turn changed, and the request still answers for it")
	}
}
