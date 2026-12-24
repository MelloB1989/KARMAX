package contextbench

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/MelloB1989/karmax/internal/tools/builtin"
)

// stubClaude stands in for the claude CLI: it prints its arguments, so what
// the task tool would have handed the session comes back as the tool's output
// instead of reaching a model.
const stubClaude = "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done\n"

// TaskSurface is a task session's prompt: the claude_code tool's own context
// block (profile and memory) in front of the task, for whoever asked for it.
type TaskSurface struct{}

func (TaskSurface) Name() string { return "task" }

func (TaskSurface) Build(ctx context.Context, w *World, c Case) (string, error) {
	t := &builtin.ClaudeCodeTool{AgentID: benchAgent, Namespace: benchAgent, MemoryMgr: w.Org, Scopes: w.Scopes,
		DataDir: filepath.Join(w.Dir, "data")}
	res, err := t.Execute(asked(ctx, w, c), map[string]any{
		"prompt":      c.Question,
		"working_dir": filepath.Join(w.Dir, "work"),
		"ephemeral":   true,
	})
	if err != nil {
		return "", err
	}
	if res.IsError {
		return "", fmt.Errorf("claude_code: %s", res.Error)
	}
	return fmt.Sprint(res.Output), nil
}

// writeStub makes a folder holding only the stand-in claude, and returns it.
// Not in the world, which may live where nothing can be run.
func writeStub() (string, error) {
	dir, err := os.MkdirTemp("", "contextbench-bin-")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte(stubClaude), 0o700); err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}
