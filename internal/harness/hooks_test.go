package harness

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestATranscriptKnownGoneIsNotResumed(t *testing.T) {
	bin, log := fakeCLI(t, false)
	const old = "33333333-3333-3333-3333-333333333333"
	st := newMemStore()
	st.rows["k"] = &SessionRecord{Key: "k", HarnessSessionID: old, Kind: "chat", State: HarnessDead, Turns: 3}
	sup := homelessSupervisor(t, bin, st, t.TempDir(), func(c *Config) {
		c.TranscriptGone = func(id string) bool { return id == old }
	})
	if _, err := sup.SendWith(context.Background(), "k", "chat", "hi", Options{}); err != nil {
		t.Fatal(err)
	}
	if args := spawns(t, log)[0].args; strings.Contains(args, "--resume") {
		t.Fatalf("resumed a transcript known to be gone: %s", args)
	}
}

func TestTranscriptGoneInLooksInTheCLIsConfigDir(t *testing.T) {
	cfgDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(cfgDir, "projects", "-some-dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "projects", "-some-dir", "kept.jsonl"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	gone := TranscriptGoneIn([]string{"CLAUDE_CONFIG_DIR=" + cfgDir})
	if gone("kept") {
		t.Fatal("a transcript on disk was called gone")
	}
	if !gone("cleaned") {
		t.Fatal("a transcript not on disk was not called gone")
	}
}

func TestOnTurnHearsHowEveryTurnEnded(t *testing.T) {
	bin, _ := fakeCLI(t, false)
	var mu sync.Mutex
	var heard []error
	sup := homelessSupervisor(t, bin, newMemStore(), t.TempDir(), func(c *Config) {
		c.OnTurn = func(key, kind string, err error) {
			mu.Lock()
			heard = append(heard, err)
			mu.Unlock()
		}
	})
	if _, err := sup.SendWith(context.Background(), "chat:3", "chat", "hi", Options{}); err != nil {
		t.Fatal(err)
	}
	sup.breaker.TripOn("the account refused: rejected")
	if _, err := sup.SendWith(context.Background(), "chat:3", "chat", "hi", Options{}); err == nil {
		t.Fatal("a tripped breaker let a turn through")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(heard) != 2 || heard[0] != nil {
		t.Fatalf("heard = %v", heard)
	}
	var open ErrBreakerOpen
	if !errors.As(heard[1], &open) {
		t.Fatalf("the refused turn was heard as %v", heard[1])
	}
}
