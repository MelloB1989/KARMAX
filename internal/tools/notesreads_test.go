package tools

import (
	"context"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
)

type readingTool struct{ notes bool }

func (r readingTool) Manifest() ToolManifest {
	return ToolManifest{Name: "x.read", NotesReads: r.notes}
}
func (r readingTool) Execute(ctx context.Context, _ map[string]any) (ToolResult, error) {
	return SuccessResult("somebody's words"), nil
}

// A tool that does not say what it read has read something unknown.
func TestAToolThatDoesNotSayWhatItReadCounts(t *testing.T) {
	group := memory.ChatSource("whatsapp", "", "1@g.us", "u", "m", time.Now())
	for notes, unsure := range map[bool]bool{true: false, false: true} {
		ctx := memory.InTurn(memory.WithSource(context.Background(), group), new(memory.Turn))
		if _, err := Run(ctx, readingTool{notes}, nil); err != nil {
			t.Fatal(err)
		}
		if s := group.AfterTurn(ctx); s.Unsure != unsure {
			t.Errorf("notes %v: %+v", notes, s)
		}
	}
}
