package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAuditAskIsAOneShotOutsideHomeAndOffTheGateway(t *testing.T) {
	home, bin := t.TempDir(), t.TempDir()
	logFile := filepath.Join(t.TempDir(), "runs")
	script := "#!/bin/bash\necho \"$(pwd)|${ANTHROPIC_BASE_URL:-none}|$*\" >> " + logFile + "\necho ok\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", home)
	t.Setenv("ANTHROPIC_BASE_URL", "http://127.0.0.1:1")

	if _, err := ask(context.Background(), "is this still true?"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	f := strings.SplitN(strings.TrimSpace(string(raw)), "|", 3)
	if f[0] == home {
		t.Fatalf("the audit ran claude in the operator's home")
	}
	if want := filepath.Join(home, ".karmax", "sessions", "audit"); f[0] != want {
		t.Fatalf("cwd = %s, want %s", f[0], want)
	}
	if f[1] != "none" {
		t.Fatalf("the audit's claude was pointed at the gateway: %s", f[1])
	}
	if !strings.Contains(f[2], "--no-session-persistence") {
		t.Fatalf("the audit's one-shot persisted a session: %s", f[2])
	}
}
