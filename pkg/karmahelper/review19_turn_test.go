package karmahelper

import (
	"context"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
)

// The engines that run in this process hand a tool a context of their own, so
// execTool puts back what the tool must know of the turn: its source, its
// circle, but not what the turn has read. Nothing is then noted, and a note
// saved after a private read passes for the group's own.
func TestReview19AToolOfTheAPIEngineKnowsItsTurn(t *testing.T) {
	group := memory.ChatSource("whatsapp", "", "1@g.us", "u", "m", time.Now())
	turn := memory.InTurn(memory.WithSource(context.Background(), group), new(memory.Turn))
	rec := &callRecorder{}
	rec.from(turn)

	mail := &sourceTool{ccFakeTool: ccFakeTool{name: "gmail.read"}} // says nothing of what it read
	if _, err := execTool(context.Background(), mail, map[string]any{"q": "x"}, rec, nil); err != nil {
		t.Fatal(err)
	}
	if s := group.AfterTurn(turn); !s.Unsure && !s.Apart {
		t.Errorf("the turn read mail and does not know it: %+v", s)
	}
	save := &sourceTool{ccFakeTool: ccFakeTool{name: "memory.ingest"}}
	if _, err := execTool(context.Background(), save, map[string]any{"q": "x"}, rec, nil); err != nil {
		t.Fatal(err)
	}
	if save.source.Conversation != group.Conversation {
		t.Fatalf("the source is not put back: %+v", save.source)
	}
	if save.turn == nil {
		t.Error("the tool that saves the note has the group's source and no turn to hold it against")
	}
}
