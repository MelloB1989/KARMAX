package builtin

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/memory"
)

// shell.exec runs for a session, and a session may not hold KARMAX's secrets.
func TestShellExecDoesNotHaveKARMAXsSecrets(t *testing.T) {
	t.Setenv("KARMAX_API_TOKEN", "made-up-api-token")
	t.Setenv("SOME_NEW_SERVICE", "made-up-new-one")
	for name, in := range map[string]map[string]any{
		"plain":     {"command": "env"},
		"with env":  {"command": "env", "env": map[string]any{"GREETING": "hello"}},
		"with args": {"command": "bash", "args": []any{"-c", "env"}},
	} {
		res, err := (&ShellTool{}).Execute(context.Background(), in)
		out := fmt.Sprint(res.Output)
		if err != nil || res.IsError || !strings.Contains(out, "PATH=") {
			t.Fatalf("%s: %v %+v", name, err, res)
		}
		if strings.Contains(out, "made-up") {
			t.Errorf("%s: the command was given a secret", name)
		}
		if !strings.Contains(out, "\nKARMAX_API_TOKEN=\n") && !strings.Contains(out, "\nKARMAX_API_TOKEN=]") {
			t.Errorf("%s: the token is unset, so karmax would read the operator's: %s", name, out)
		}
		if name == "with env" && !strings.Contains(out, "GREETING=hello") {
			t.Error("the variable the call set is missing")
		}
	}
}

func TestShellExecRunsWithTheSessionsToken(t *testing.T) {
	t.Setenv("KARMAX_API_TOKEN", "made-up-api-token")
	tool := &ShellTool{SessionEnv: func(memory.Source) []string { return []string{"KARMAX_API_TOKEN=made-up-worker"} }}
	res, _ := tool.Execute(context.Background(), map[string]any{"command": "echo token is $KARMAX_API_TOKEN"})
	if out := fmt.Sprint(res.Output); !strings.Contains(out, "token is made-up-worker") {
		t.Error(out)
	}
}

// tokenGiven runs start with a stand-in for claude and returns the token
// variable the session had: "unset" is the one that makes the karmax command
// read the operator's from a file.
func tokenGiven(t *testing.T, start func()) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("KARMAX_API_TOKEN", "made-up-api-token")
	script := "#!/bin/bash\nprintf %s \"${KARMAX_API_TOKEN-unset}\" > \"$HOME/token\"\necho ok\n"
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	start()
	got, err := os.ReadFile(filepath.Join(dir, "token"))
	if err != nil {
		t.Fatalf("no session started: %v", err)
	}
	return string(got)
}

func TestASessionWithoutATokenDoesNotFindTheOperators(t *testing.T) {
	got := tokenGiven(t, func() {
		_, _ = (&ClaudeCodeTool{}).Execute(context.Background(), map[string]any{"prompt": "hi", "ephemeral": true, "working_dir": t.TempDir()})
	})
	if got != "" {
		t.Errorf("KARMAX_API_TOKEN = %q, want it set to nothing", got)
	}
}

func TestReadingMediaGetsTheSessionToken(t *testing.T) {
	wacli := filepath.Join(t.TempDir(), "wacli")
	if err := os.WriteFile(wacli, []byte("#!/bin/bash\necho '{\"ok\":true,\"path\":\"/tmp/none.pdf\"}'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	tool := &WhatsAppViewMediaTool{WacliPath: wacli, EngineAPIURL: "http://127.0.0.1:1", EngineBrowserToken: "made-up-session"}
	got := tokenGiven(t, func() {
		_, _ = tool.Execute(context.Background(), map[string]any{"chat": "c", "message_id": "m"})
	})
	if got != "made-up-session" {
		t.Errorf("KARMAX_API_TOKEN = %q, want the session's own", got)
	}
}
