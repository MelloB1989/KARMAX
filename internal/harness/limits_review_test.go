package harness

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type recLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *recLog) Info(msg string, kv ...any) { l.add("info: "+msg, kv) }
func (l *recLog) Warn(msg string, kv ...any) { l.add("warn: "+msg, kv) }
func (l *recLog) add(msg string, kv []any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, msg+" "+fmt.Sprint(kv...))
}
func (l *recLog) has(sub string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.lines {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// onPath puts executable scripts on PATH for one test.
func onPath(t *testing.T, scripts map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range scripts {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/bash\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir
}

// Item 3: a scope that fails when a session is spawned falls back to an
// unlimited session, says why (with systemd-run's own words), and is not
// tried again for a while.
func TestAFailingScopeFallsBackToAnUnlimitedSession(t *testing.T) {
	dir := onPath(t, map[string]string{
		"systemd-run": "echo run >> \"$(dirname \"$0\")/tries\"\necho 'Failed to start transient scope unit: Access denied' >&2\nexit 1\n",
		"systemctl":   "exit 0\n",
	})
	log := &recLog{}
	sup := New(Config{
		Binary: writeFakeClaude(t, time.Millisecond), WorkdirRoot: t.TempDir(), MaxLive: 4, Env: os.Environ(),
		Policies:   map[string]Policy{"task": {TurnTimeout: 5 * time.Second}},
		Limits:     Limits{CPUQuota: "150%"},
		ScopeCheck: func(context.Context, []string) error { return nil },
		Systemctl:  runSystemctl, // reaches this test's own fake on PATH
	}, newMemStore(), NewBreaker(0.95, nil), log, nil)
	t.Cleanup(sup.Shutdown)

	for _, key := range []string{"task:1", "task:2"} {
		turn, err := sup.SendWith(context.Background(), key, "task", "hi", Options{})
		if err != nil || turn.Text != "ok" {
			t.Fatalf("%s: %q %v", key, turn.Text, err)
		}
	}
	if !log.has("Access denied") {
		t.Fatalf("the warning does not say why: %q", log.lines)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "tries"))
	if n := strings.Count(string(raw), "run"); n != 1 {
		t.Fatalf("the scope was tried %d times; once, then not for a while", n)
	}
}

// Item 4: a scoped session lives in its own unit, outside the daemon's
// cgroup; closing it stops the unit, and a restart's reap stops what a dead
// daemon left behind.
func TestScopedSessionsAreStoppedByUnit(t *testing.T) {
	dir := onPath(t, map[string]string{
		"systemd-run": "echo \"$@\" >> \"$(dirname \"$0\")/runs\"\nwhile [ \"$1\" != \"--\" ]; do shift; done; shift; exec \"$@\"\n",
		"systemctl":   "echo \"$@\" >> \"$(dirname \"$0\")/ctl\"\nexit 0\n",
	})
	st := newMemStore()
	cfg := Config{
		Binary: writeFakeClaude(t, time.Millisecond), WorkdirRoot: t.TempDir(), MaxLive: 4, Env: os.Environ(),
		Policies:   map[string]Policy{"task": {TurnTimeout: 5 * time.Second}},
		Limits:     Limits{MemoryMax: "2G"},
		ScopeCheck: func(context.Context, []string) error { return nil },
		Systemctl:  runSystemctl, // reaches this test's own fake on PATH
	}
	sup := New(cfg, st, NewBreaker(0.95, nil), testLog{t}, nil)
	if _, err := sup.SendWith(context.Background(), "task:1", "task", "hi", Options{}); err != nil {
		t.Fatal(err)
	}
	runs, _ := os.ReadFile(filepath.Join(dir, "runs"))
	unit := ""
	for _, f := range strings.Fields(string(runs)) {
		if strings.HasPrefix(f, "--unit=") {
			unit = strings.TrimPrefix(f, "--unit=")
		}
	}
	if !strings.HasPrefix(unit, "karmax-") || !strings.HasSuffix(unit, ".scope") {
		t.Fatalf("no named unit: %s", runs)
	}
	sup.Close("task:1")
	ctl, _ := os.ReadFile(filepath.Join(dir, "ctl"))
	if !strings.Contains(string(ctl), "--user stop") || !strings.Contains(string(ctl), unit) {
		t.Fatalf("closing did not stop %s: %q", unit, ctl)
	}

	// A new daemon on the same store reaps what the last one left.
	_ = os.Remove(filepath.Join(dir, "ctl"))
	next := New(cfg, st, NewBreaker(0.95, nil), testLog{t}, nil)
	next.ReapOrphans()
	ctl, _ = os.ReadFile(filepath.Join(dir, "ctl"))
	if !strings.Contains(string(ctl), "--user stop") || !strings.Contains(string(ctl), "karmax-") {
		t.Fatalf("the reap did not stop leftover units: %q", ctl)
	}
}

// A scope check that fails (a loaded boot) is tried again later rather than
// leaving every session unlimited for the daemon's life.
func TestAFailedScopeCheckIsRetried(t *testing.T) {
	fails := true
	var mu sync.Mutex
	check := func(context.Context, []string) error {
		mu.Lock()
		defer mu.Unlock()
		if fails {
			return fmt.Errorf("timed out")
		}
		return nil
	}
	sup := New(Config{WorkdirRoot: t.TempDir(), Limits: Limits{CPUQuota: "100%"}, ScopeCheck: check},
		newMemStore(), NewBreaker(0.95, nil), &recLog{}, nil)
	if p := sup.limiter.prefix(time.Now()); p != nil {
		t.Fatal("no scope while the check fails")
	}
	mu.Lock()
	fails = false
	mu.Unlock()
	if p := sup.limiter.prefix(time.Now()); p != nil {
		t.Fatal("not retried at once")
	}
	if p := sup.limiter.prefix(time.Now().Add(scopeRetry + time.Second)); p == nil {
		t.Fatal("retried after the wait")
	}
}
