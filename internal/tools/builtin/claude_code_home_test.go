package builtin

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/hostpaths"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// homeTestTool sandboxes HOME, leaves the shared work root defaulting to it,
// and puts a fake `claude` on PATH that logs "<cwd>|<args>" per run.
func homeTestTool(t *testing.T) (tool *ClaudeCodeTool, home, logFile string) {
	t.Helper()
	home = t.TempDir()
	bin := t.TempDir()
	logFile = filepath.Join(t.TempDir(), "runs")
	// One line per run: the prompt argument carries newlines.
	script := "#!/bin/bash\n{ printf '%s|' \"$(pwd)\"; printf '%s ' \"$@\" | tr '\\n' ' '; echo; } >> " + logFile + "\necho ok\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", home)
	t.Setenv("KARMAX_WORKDIR", "")
	hostpaths.ResetWorkDirForTest()
	t.Cleanup(hostpaths.ResetWorkDirForTest)

	s, err := store.New(filepath.Join(t.TempDir(), "karmax.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return &ClaudeCodeTool{Store: s, AgentID: "agent-1", DataDir: filepath.Join(home, ".karmax")}, home, logFile
}

func lastRun(t *testing.T, logFile string) (cwd, args string) {
	t.Helper()
	raw, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("the CLI never ran: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	cwd, args, _ = strings.Cut(lines[len(lines)-1], "|")
	return cwd, args
}

func TestADelegationWithNoWorkingDirNeverRunsInHome(t *testing.T) {
	tool, home, log := homeTestTool(t)
	res, err := tool.Execute(context.Background(), map[string]any{"prompt": "look into it"})
	if err != nil || res.IsError {
		t.Fatalf("run failed: %v %s", err, res.Error)
	}
	cwd, args := lastRun(t, log)
	if cwd == home {
		t.Fatalf("the CLI ran in the operator's home %s", home)
	}
	if want := filepath.Join(home, ".karmax", "sessions", "claude_code"); cwd != want {
		t.Fatalf("cwd = %s, want %s", cwd, want)
	}
	if strings.Contains(args, "--no-session-persistence") {
		t.Fatalf("a resumable delegation lost its transcript: %s", args)
	}
}

func TestAOneShotRunPersistsNothingAndRunsInItsOwnDir(t *testing.T) {
	tool, home, log := homeTestTool(t)
	res, err := tool.Execute(context.Background(), map[string]any{"prompt": "answer this", "ephemeral": true})
	if err != nil || res.IsError {
		t.Fatalf("run failed: %v %s", err, res.Error)
	}
	cwd, args := lastRun(t, log)
	if !strings.Contains(args, "--no-session-persistence") {
		t.Fatalf("a one-shot run persisted its session: %s", args)
	}
	if want := filepath.Join(home, ".karmax", "sessions", "oneshot"); cwd != want {
		t.Fatalf("cwd = %s, want %s", cwd, want)
	}
}

func TestHomeGivenAsTheWorkingDirIsNotUsed(t *testing.T) {
	tool, home, log := homeTestTool(t)
	if _, err := tool.Execute(context.Background(), map[string]any{"prompt": "x", "working_dir": home}); err != nil {
		t.Fatal(err)
	}
	if cwd, _ := lastRun(t, log); cwd == home {
		t.Fatalf("the CLI ran in the operator's home %s", home)
	}
}

func TestADelegationIntoARepoStaysInTheRepo(t *testing.T) {
	tool, _, log := homeTestTool(t)
	repo := t.TempDir()
	if _, err := tool.Execute(context.Background(), map[string]any{"prompt": "fix it", "working_dir": repo}); err != nil {
		t.Fatal(err)
	}
	if cwd, _ := lastRun(t, log); cwd != repo {
		t.Fatalf("cwd = %s, want the repo %s", cwd, repo)
	}
}
