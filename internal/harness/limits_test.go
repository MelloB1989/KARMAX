package harness

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestScopePrefix(t *testing.T) {
	if newLimiter(Limits{}, func(context.Context, []string) error {
		t.Fatal("no limits, nothing to check")
		return nil
	}, nil) != nil {
		t.Fatal("no limits, no limiter")
	}
	ok := func(context.Context, []string) error { return nil }
	p := newLimiter(Limits{CPUQuota: "200%", MemoryMax: "4G"}, ok, nil).prefix(time.Now())
	want := []string{"systemd-run", "--user", "--scope", "--quiet", "--collect", "-p", "CPUQuota=200%", "-p", "MemoryMax=4G", "--"}
	if !slices.Equal(p, want) {
		t.Fatalf("got %q", p)
	}
	if p := newLimiter(Limits{MemoryMax: "1G"}, ok, nil).prefix(time.Now()); slices.Contains(p, "CPUQuota=") || !slices.Contains(p, "MemoryMax=1G") {
		t.Fatalf("only what is set: %q", p)
	}
	if got := withUnit(want, "karmax-x.scope"); !slices.Equal(got[len(got)-2:], []string{"--unit=karmax-x.scope", "--"}) {
		t.Fatalf("unit: %q", got)
	}
	no := func(context.Context, []string) error { return errors.New("Failed to connect to bus") }
	if p := newLimiter(Limits{CPUQuota: "100%"}, no, nil).prefix(time.Now()); p != nil {
		t.Fatalf("unavailable: %q", p)
	}
}

func TestWrapArgv(t *testing.T) {
	name, argv := wrapArgv(nil, "claude", []string{"--print"})
	if name != "claude" || !slices.Equal(argv, []string{"--print"}) {
		t.Fatalf("no prefix: %q %q", name, argv)
	}
	name, argv = wrapArgv([]string{"systemd-run", "--scope", "--"}, "docker", []string{"exec", "claude"})
	if name != "systemd-run" || !slices.Equal(argv, []string{"--scope", "--", "docker", "exec", "claude"}) {
		t.Fatalf("wrapped: %q %q", name, argv)
	}
}

func TestWithGuard(t *testing.T) {
	if got := withGuard("", "G"); got != "G" {
		t.Fatal(got)
	}
	if got := withGuard("P", "G"); got != "P\n\nG" {
		t.Fatal(got)
	}
	if got := withGuard("P\n\nG", "G"); got != "P\n\nG" {
		t.Fatalf("applied twice: %q", got)
	}
	if got := withGuard("P", " "); got != "P" {
		t.Fatal(got)
	}
}

type warnLog struct{ warns []string }

func (l *warnLog) Info(string, ...any)       {}
func (l *warnLog) Warn(msg string, _ ...any) { l.warns = append(l.warns, msg) }

// Limits that cannot be applied are a warning, never a refusal to run.
func TestUnavailableLimitsWarnAndRunUnlimited(t *testing.T) {
	log := &warnLog{}
	sup := New(Config{
		WorkdirRoot: t.TempDir(), Limits: Limits{CPUQuota: "200%"},
		ScopeCheck: func(context.Context, []string) error { return errors.New("no user systemd") },
	}, newMemStore(), NewBreaker(0.95, nil), log, nil)
	if sup.limiter.prefix(time.Now()) != nil || len(log.warns) != 1 {
		t.Fatalf("warns=%q", log.warns)
	}
}

// End to end: a session KARMAX starts runs under the limit scope and is told
// the guard in its system prompt. systemd-run here is a stand-in on PATH that
// records its argv and runs what follows "--".
func TestSessionRunsUnderLimitsWithTheGuard(t *testing.T) {
	dir := t.TempDir()
	argvLog := filepath.Join(dir, "argv")
	fake := "#!/bin/bash\nprintf '%s\\n' \"$@\" > " + argvLog + "\nwhile [ \"$1\" != \"--\" ]; do shift; done; shift; exec \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "systemd-run"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	bin := writeFakeClaude(t, time.Millisecond)
	const guard = "Heavy work runs on a build host, never here."
	sup := New(Config{
		Binary: bin, WorkdirRoot: t.TempDir(), MaxLive: 4, Env: os.Environ(),
		Policies:   map[string]Policy{"task": {TurnTimeout: 5 * time.Second}},
		Guard:      guard,
		Limits:     Limits{CPUQuota: "150%", MemoryMax: "2G"},
		ScopeCheck: func(context.Context, []string) error { return nil },
		Systemctl:  func(...string) error { return nil },
	}, newMemStore(), NewBreaker(0.95, nil), testLog{t}, nil)
	t.Cleanup(sup.Shutdown)

	turn, err := sup.SendWith(context.Background(), "task:1", "task", "hi", Options{SystemPrompt: "Be brief."})
	if err != nil || turn.Text != "ok" {
		t.Fatalf("turn under limits: %q, %v", turn.Text, err)
	}
	raw, err := os.ReadFile(argvLog)
	if err != nil {
		t.Fatalf("the scope was never used: %v", err)
	}
	got := strings.Split(strings.TrimSpace(string(raw)), "\n")
	for _, want := range []string{"--scope", "CPUQuota=150%", "MemoryMax=2G", bin, "--append-system-prompt"} {
		if !slices.Contains(got, want) {
			t.Fatalf("argv lacks %q:\n%s", want, raw)
		}
	}
	if !strings.Contains(string(raw), "Be brief.") || !strings.Contains(string(raw), guard) {
		t.Fatalf("the guard is not in the system prompt beside the caller's:\n%s", raw)
	}

	// The guard is fixed text: the next turn does not respawn the session.
	pid := sup.live["task:1"].PID()
	if _, err := sup.SendWith(context.Background(), "task:1", "task", "again", Options{SystemPrompt: "Be brief."}); err != nil {
		t.Fatal(err)
	}
	if sup.live["task:1"].PID() != pid {
		t.Fatal("the guard must not respawn a live session")
	}
}
