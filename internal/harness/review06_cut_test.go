package harness

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A turn cut off by a stop is run again when its call returns no tool calls
// (internal/agent/cutturn.go). So a call that is cancelled must return every
// tool call the session made.

const review06Tool = `echo '{"type":"assistant","message":{"model":"m","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"send the letter"}}]}}'`

func review06Cut(t *testing.T, script string, launch []string, cutAt func(dir string)) (acted bool, turn Turn, took time.Duration) {
	t.Helper()
	dir := t.TempDir()
	sup := New(Config{Binary: writeScript(t, fmt.Sprintf(script, filepath.Join(dir, "acted"))), WorkdirRoot: t.TempDir(), MaxLive: 2, Env: os.Environ(),
		Policies: map[string]Policy{"chat": {TurnTimeout: time.Minute, Launch: launch}}}, newMemStore(), NewBreaker(0.95, nil), testLog{t}, nil)
	defer sup.Shutdown()
	ctx, cut := context.WithCancel(context.Background())
	defer cut()
	var at time.Time
	go func() { cutAt(dir); at = time.Now(); cut() }()
	turn, err := sup.Send(ctx, "k", "chat", "hello")
	if err == nil {
		t.Fatal("the call was not cut")
	}
	took = time.Since(at)
	_, serr := os.Stat(filepath.Join(dir, "acted"))
	return serr == nil, turn, took
}

// Cut in the instant after the tool ran.
func TestReview06ACutCallReturnsTheToolItRan(t *testing.T) {
	missed, runs := 0, 60
	for range runs {
		acted, turn, _ := review06Cut(t, "while IFS= read -r line; do "+review06Tool+"; touch '%s'; sleep 5; done\n", nil, func(dir string) {
			for {
				if _, err := os.Stat(filepath.Join(dir, "acted")); err == nil {
					return
				}
			}
		})
		if acted && len(turn.ToolCalls) == 0 {
			missed++
		}
	}
	if missed > 0 {
		t.Errorf("%d of %d cut calls ran a tool and did not say so", missed, runs)
	}
}

// The session goes on for a moment while it is being closed, and acts then.
func TestReview06AToolRunWhileClosingIsReturned(t *testing.T) {
	for name, launch := range map[string][]string{"plain": nil, "launched": {"env"}} {
		acted, turn, took := review06Cut(t, "trap '' INT\nwhile IFS= read -r line; do sleep 0.6; "+review06Tool+"; touch '%s'; sleep 30; done\n", launch,
			func(string) { time.Sleep(300 * time.Millisecond) })
		t.Logf("%s: acted %v, told %d, the call returned %v after the cut", name, acted, len(turn.ToolCalls), took)
		if acted && len(turn.ToolCalls) == 0 {
			t.Errorf("%s: a tool ran after the cut and the call did not say so", name)
		}
	}
}
