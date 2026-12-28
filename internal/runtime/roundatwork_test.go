package runtime

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/harness"
	"github.com/MelloB1989/karmax/internal/policy"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// A task's round is listed as at work from when its session is given it until
// the session is done, which is later than the round when that was given up on.
func TestATaskRoundIsListedAsAtWork(t *testing.T) {
	for name, slow := range map[string]bool{"it answers": false, "it is given up on": true} {
		t.Run(name, func(t *testing.T) {
			st, f := packStore(t)
			rt, _ := packRig(t, st, f)
			bin, _ := recordingCLI(t)
			if slow {
				bin = filepath.Join(t.TempDir(), "claude")
				if err := os.WriteFile(bin, []byte("#!/bin/sh\nexec sleep 20\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			rt.policy = policy.Default()
			rt.harness = harness.New(harness.Config{Binary: bin, WorkdirRoot: t.TempDir(), MaxLive: 2, Env: os.Environ(),
				Policies: map[string]harness.Policy{"task": {TurnTimeout: map[bool]time.Duration{false: 20 * time.Second, true: time.Second}[slow], Idle: time.Minute}}},
				harnessStore{st}, harness.NewBreaker(0.95, nil), harnessLog{zap.NewNop()}, nil)
			t.Cleanup(rt.harness.Shutdown)
			var began, ended atomic.Int32
			was := roundAtWork
			t.Cleanup(func() { roundAtWork = was })
			roundAtWork = func(of *store.Store) (func(), func()) {
				if of != st {
					t.Error("it is listed for another store")
				}
				return func() { began.Add(1) }, func() { ended.Add(1) }
			}
			rt.runTaskRound(context.Background(), asked(t, rt, "1", "chat-op"))
			if began.Load() == 0 {
				t.Error("its session was given the round, and it is not at work")
			}
			if over := ended.Load() > 0; over == slow {
				t.Errorf("it is over: %v, want %v", over, !slow)
			}
		})
	}
}
