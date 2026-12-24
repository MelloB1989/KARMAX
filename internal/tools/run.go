package tools

import "context"

// Run runs t for a session.
func Run(ctx context.Context, t Tool, input map[string]any) (ToolResult, error) {
	return t.Execute(ctx, input)
}
