package harness

import (
	"context"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
)

// A session keeps its conversation, so what one turn read is before the next one
// too, the next day or after a restart. The mark is the turn's alone.
func TestReview19WhatASessionReadStaysKnownInItsNextTurn(t *testing.T) {
	sup, _, _ := newBGSupervisor(t, `n=0
while IFS= read -r line; do
  n=$((n+1))
  [ $n = 1 ] && echo '{"type":"assistant","message":{"model":"m","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{}}]}}'
  `+resultOK+`
done
`)
	group := memory.ChatSource("whatsapp", "", "1@g.us", "u", "m", time.Now())
	for i, name := range []string{"the turn that read", "the next turn of the session"} {
		ctx := memory.InTurn(memory.WithSource(context.Background(), group), new(memory.Turn))
		if _, err := sup.Send(ctx, "agent:k", "agent", "hi"); err != nil {
			t.Fatal(err)
		}
		if s := group.AfterTurn(ctx); !s.Apart && !s.Unsure {
			t.Errorf("%d, %s: a note is the group's own: %+v", i+1, name, s)
		}
	}
}
