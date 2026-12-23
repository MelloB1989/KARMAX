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
// block (profile and memory) in front of the task.
type TaskSurface struct{}

func (TaskSurface) Name() string { return "task" }

func (TaskSurface) Build(ctx context.Context, w *World, c Case) (string, error) {
	if _, err := os.Stat(filepath.Join(w.binDir(), "claude")); err != nil {
		return "", fmt.Errorf("stand-in claude missing: %w", err)
	}
	t := &builtin.ClaudeCodeTool{AgentID: benchAgent, Namespace: benchAgent, MemoryMgr: w.Org,
		DataDir: filepath.Join(w.Dir, "data")}
	res, err := t.Execute(ctx, map[string]any{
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

func (w *World) binDir() string { return filepath.Join(w.Dir, "bin") }

// writeStub puts the stand-in claude in the world's bin folder.
func (w *World) writeStub() error {
	if err := os.MkdirAll(w.binDir(), 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(w.binDir(), "claude"), []byte(stubClaude), 0o700)
}
