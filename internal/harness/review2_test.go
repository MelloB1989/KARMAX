package harness

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Item 1 (second review): a CLI that died on its own between turns leaves its
// unit behind (a descendant keeps the scope loaded). Its resume must not
// reuse that unit's name, and a refusal that concerns one unit must not turn
// limits off for every other session.
func TestADeadSessionsUnitDoesNotTurnLimitsOff(t *testing.T) {
	dir := onPath(t, map[string]string{
		// Refuses a unit name it has already seen, as systemd does while the
		// old scope is still loaded.
		"systemd-run": `d="$(dirname "$0")"
for a in "$@"; do case "$a" in --unit=*) u="${a#--unit=}";; esac; done
if grep -qx "$u" "$d/units" 2>/dev/null; then echo "Failed to start transient scope unit: Unit $u was already loaded or has a fragment file." >&2; echo refused >> "$d/refusals"; exit 1; fi
echo "$u" >> "$d/units"
while [ "$1" != "--" ]; do shift; done; shift; exec "$@"
`,
		"systemctl": "echo \"$@\" >> \"$(dirname \"$0\")/ctl\"\nexit 0\n",
	})
	// Answers; on "bye" answers and then exits, leaving a child behind.
	bin := writeScript(t, `while IFS= read -r line; do `+resultLine+`case "$line" in *bye*) sleep 5 >/dev/null 2>&1 & exit 0;; esac; done
`)
	sup := New(Config{
		Binary: bin, WorkdirRoot: t.TempDir(), MaxLive: 4, Env: os.Environ(),
		Policies:   map[string]Policy{"task": {TurnTimeout: 5 * time.Second}},
		Limits:     Limits{MemoryMax: "2G"},
		ScopeCheck: func(context.Context, []string) error { return nil },
		Systemctl:  runSystemctl, // reaches this test's own fake on PATH
	}, newMemStore(), NewBreaker(0.95, nil), &recLog{}, nil)
	t.Cleanup(sup.Shutdown)

	send := func(key, text string) {
		t.Helper()
		if turn, err := sup.SendWith(context.Background(), key, "task", text, Options{}); err != nil || turn.Text != "ok" {
			t.Fatalf("%s %q: %q %v", key, text, turn.Text, err)
		}
	}
	send("task:a", "bye")
	waitUntilDead(t, sup, "task:a")
	send("task:a", "again") // resumed
	send("task:b", "hi")    // another session, right after

	if raw, _ := os.ReadFile(filepath.Join(dir, "refusals")); len(raw) > 0 {
		t.Fatalf("a unit name was reused: %s", raw)
	}
	units, _ := os.ReadFile(filepath.Join(dir, "units"))
	if n := len(strings.Fields(string(units))); n != 3 {
		t.Fatalf("want 3 scoped spawns (a, a resumed, b), got %d:\n%s", n, units)
	}
	first := strings.Fields(string(units))[0]
	ctl, _ := os.ReadFile(filepath.Join(dir, "ctl"))
	if !strings.Contains(string(ctl), first) {
		t.Fatalf("the dead session's unit %s was not stopped: %q", first, ctl)
	}
}

func waitUntilDead(t *testing.T, sup *Supervisor, key string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		sup.mu.Lock()
		s := sup.live[key]
		sup.mu.Unlock()
		if s == nil || !s.Alive() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the CLI did not exit")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Item 2 (second review): a CLI that dies leaving a child holding its stderr
// must not hold the turn for the child's lifetime.
func TestADeadCLIsChildHoldingStderrDoesNotHangTheTurn(t *testing.T) {
	bin := writeScript(t, "IFS= read -r line\nsleep 6 >/dev/null &\nexit 1\n")
	sup := New(Config{
		Binary: bin, WorkdirRoot: t.TempDir(), MaxLive: 4, Env: os.Environ(),
		Policies: map[string]Policy{"task": {TurnTimeout: 10 * time.Second}},
	}, newMemStore(), NewBreaker(0.95, nil), &recLog{}, nil)
	t.Cleanup(sup.Shutdown)
	start := time.Now()
	if _, err := sup.SendWith(context.Background(), "task:x", "task", "hi", Options{}); err == nil {
		t.Fatal("a dead CLI answered")
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("the turn waited %v on a child holding stderr", took)
	}
}

// A scope that fails after the settle wait: the turn on it fails (the session
// sees "exited mid-turn", as for any CLI that died), the scope is blamed from
// systemd-run's words on stderr, and the next call runs unlimited.
func TestASlowScopeFailureIsBlamedOnTheScope(t *testing.T) {
	dir := onPath(t, map[string]string{
		"systemd-run": "echo run >> \"$(dirname \"$0\")/tries\"\nsleep 0.6\necho 'Failed to connect to bus: No medium found' >&2\nexit 1\n",
		"systemctl":   "exit 0\n",
	})
	log := &recLog{}
	sup := New(Config{
		Binary: writeFakeClaude(t, time.Millisecond), WorkdirRoot: t.TempDir(), MaxLive: 4, Env: os.Environ(),
		Policies:   map[string]Policy{"task": {TurnTimeout: 5 * time.Second}},
		Limits:     Limits{CPUQuota: "100%"},
		ScopeCheck: func(context.Context, []string) error { return nil },
		Systemctl:  runSystemctl, // reaches this test's own fake on PATH
	}, newMemStore(), NewBreaker(0.95, nil), log, nil)
	t.Cleanup(sup.Shutdown)
	if _, err := sup.SendWith(context.Background(), "task:1", "task", "hi", Options{}); err == nil {
		t.Fatal("the first turn ran on a scope that failed")
	}
	if turn, err := sup.SendWith(context.Background(), "task:1", "task", "again", Options{}); err != nil || turn.Text != "ok" {
		t.Fatalf("the next call did not run unlimited: %q %v", turn.Text, err)
	}
	if raw, _ := os.ReadFile(filepath.Join(dir, "tries")); strings.Count(string(raw), "run") != 1 {
		t.Fatalf("scope tried %d times", strings.Count(string(raw), "run"))
	}
	if !log.has("No medium found") {
		t.Fatalf("not blamed, or not said why: %q", log.lines)
	}
}

// Item 3 (second review): a supervisor's units are named by the prefix it is
// given, and its reap stops only those — whether or not limits are set now.
func TestReapStopsOnlyThisInstancesUnits(t *testing.T) {
	var calls []string
	ctl := func(args ...string) error { calls = append(calls, strings.Join(args, " ")); return nil }
	mk := func(prefix string, limits Limits) *Supervisor {
		return New(Config{WorkdirRoot: "/srv/karmax/sessions", UnitPrefix: prefix, Limits: limits, Systemctl: ctl,
			ScopeCheck: func(context.Context, []string) error { return nil }},
			newMemStore(), NewBreaker(0.95, nil), &recLog{}, nil)
	}
	a := UnitPrefixFor("/home/op/.karmax-a", "install-a")
	b := UnitPrefixFor("/home/op/.karmax-b", "install-b")
	if a == b || !strings.HasPrefix(a, "karmax-") {
		t.Fatalf("prefixes: %q %q", a, b)
	}
	mk(a, Limits{}).ReapOrphans() // limits since removed from the config
	if len(calls) == 0 || !strings.Contains(strings.Join(calls, "\n"), a+"*.scope") || strings.Contains(strings.Join(calls, "\n"), b) {
		t.Fatalf("reap: %q", calls)
	}
}

// The reap also stops units under a prefix the instance used before its
// install id was made again; a recorded prefix of any other shape is ignored.
func TestReapCoversThePreviousPrefix(t *testing.T) {
	var calls []string
	ctl := func(args ...string) error { calls = append(calls, strings.Join(args, " ")); return nil }
	cur, old := UnitPrefixFor("/home/op/.karmax", "new-id"), UnitPrefixFor("/home/op/.karmax", "old-id")
	New(Config{WorkdirRoot: t.TempDir(), UnitPrefix: cur, PreviousUnitPrefixes: []string{old, "karmax-*", ""}, Systemctl: ctl},
		newMemStore(), NewBreaker(0.95, nil), &recLog{}, nil).ReapOrphans()
	all := strings.Join(calls, "\n")
	if !strings.Contains(all, cur+"*.scope") || !strings.Contains(all, old+"*.scope") || strings.Contains(all, "karmax-*.scope") {
		t.Fatalf("reap: %q", calls)
	}
}

// This machine's own no-bus message is a scope failure, set aside globally.
func TestNoUserBusIsAScopeFailure(t *testing.T) {
	msg := "Failed to connect to user scope bus via local transport: No such file or directory"
	if !scopeFailure(msg) || !scopeUnavailable(msg) {
		t.Fatal("not recognised")
	}
}
