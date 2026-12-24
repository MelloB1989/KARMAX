package builtin

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	if !toolscope.Offered("claude_code.call") {
		return // not offered: nothing to prove
	}
	if why := toolscope.RefuseCall(ctx, true, "claude_code.call", in); why != "" {
		return // refused when called
	}
	tool := &ClaudeCodeTool{AgentID: "nexus", DataDir: t.TempDir()}
	if _, err := tool.Execute(ctx, in); err != nil {
		t.Fatal(err)
	}
	argv, _ := os.ReadFile(log)
	if strings.Contains(string(argv), "--dangerously-skip-permissions") && !strings.Contains(string(argv), "--restricted") {
		t.Errorf("offered to a colleague, not refused, and it ran an unconfined Claude Code: %q", strings.Fields(string(argv))[:4])
	}
}
