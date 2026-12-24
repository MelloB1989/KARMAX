package agent

import (
	"context"
	"slices"
	"testing"

	"github.com/MelloB1989/karmax/internal/tools"
)

type readingTool struct {
	name string
	ro   bool
}

func (t readingTool) Manifest() tools.ToolManifest {
	return tools.ToolManifest{Name: t.name, ReadOnly: t.ro}
}

func (readingTool) Execute(context.Context, map[string]any) (tools.ToolResult, error) {
	return tools.ToolResult{}, nil
}

func TestOnlyToolsThatOnlyReadAreOfferedToMemory(t *testing.T) {
	held := []tools.ToolManifest{{Name: "monitor.query", ReadOnly: true}, {Name: "github.merge"}, {Name: "tools.search", ReadOnly: true}}
	lent := []tools.Tool{readingTool{"tracker.read", true}, readingTool{"comms.send", false}, readingTool{"monitor.query", true}}
	got := readOnlyNames(held, lent)
	if want := []string{"monitor.query", "tools.search", "tracker.read"}; !slices.Equal(got, want) {
		t.Fatalf("a tool that acts is never named, and each is named once: %v", got)
	}
}
