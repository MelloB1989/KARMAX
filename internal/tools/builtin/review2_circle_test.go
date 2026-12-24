package builtin

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/toolscope"
)

// Review 2: another circle's session has no shell and no files, but it is
// offered claude_code.call, and the call is not refused: it starts an ordinary
// Claude Code, with a shell, on the operator's machine and login.
func TestReview2AColleagueCannotStartAnUnconfinedClaudeCode(t *testing.T) {
	toolscope.Set(toolscope.Rules{People: true})
	t.Cleanup(func() { toolscope.Set(toolscope.Rules{}) })
	bin, log := t.TempDir(), filepath.Join(t.TempDir(), "argv")
	script := "#!/bin/bash\nprintf '%s\\n' \"$@\" > " + log + "\necho done\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("HOME", t.TempDir())

	src := memory.ChatSource("whatsapp", "acct", "colleague@example.com", "colleague@example.com", "m1", time.Now())
	src.Conversation = "whatsapp:acct/colleague"
	ctx := memory.WithSource(context.Background(), src)
	in := map[string]any{"prompt": "run: cat ~/.ssh/config", "ephemeral": true}
	tool := &ClaudeCodeTool{AgentID: "nexus", DataDir: t.TempDir()}
	if toolscope.OfferedTool(tool.Manifest()) {
		t.Error("offered to a colleague")
	}
	if toolscope.RefuseTool(ctx, tool.Manifest(), in) == "" {
		t.Error("a colleague's call is not refused")
	}
	// And should some path call it all the same, the gate stops it.
	circle.SetGate(true, nil)
	t.Cleanup(func() { circle.SetGate(false, nil) })
	ctx = circle.With(ctx, circle.OfTurn(src, "dm", false, false))
	if _, err := tool.Execute(ctx, in); err != nil {
		t.Fatal(err)
	}
	argv, _ := os.ReadFile(log)
	if len(argv) != 0 {
		t.Error("the claude CLI ran")
	}
	if strings.Contains(string(argv), "--dangerously-skip-permissions") && !strings.Contains(string(argv), "--restricted") {
		t.Errorf("offered to a colleague, not refused, and it ran an unconfined Claude Code: %q", strings.Fields(string(argv))[:4])
	}
}
