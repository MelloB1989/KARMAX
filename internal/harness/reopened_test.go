package harness

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A session's process takes a while to end. When the key is opened again in the
// meantime, its row and its directory are the new session's, and the end of the
// old one writes nothing over them.
func TestTheEndOfAClosedSessionLeavesTheOneOpenedSinceAlone(t *testing.T) {
	for name, end := range map[string]func(*Supervisor){
		"close":     func(s *Supervisor) { s.Close("k") },
		"retire":    func(s *Supervisor) { s.Retire("k") },
		"idle":      func(s *Supervisor) { s.CloseIfIdle("k") },
		"kill":      func(s *Supervisor) { s.kill("k", HarnessDead, "a failed turn") },
		"ephemeral": func(s *Supervisor) { s.Close("k") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bin := filepath.Join(t.TempDir(), "claude")
			script := "#!/bin/bash\ntrap '' INT\nwhile IFS= read -r line; do\n" +
				"  echo '{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"result\":\"ok\",\"num_turns\":1,\"duration_ms\":10,\"usage\":{}}'\n" +
				"done\nsleep 2\n"
			if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			st, root := newMemStore(), t.TempDir()
			sup := New(Config{Binary: bin, WorkdirRoot: root, MaxLive: 4, Env: os.Environ(),
				Policies: map[string]Policy{"chat": {TurnTimeout: 10 * time.Second, Idle: time.Hour, Ephemeral: name == "ephemeral"}},
			}, st, NewBreaker(0.95, nil), testLog{t}, nil)
			t.Cleanup(sup.Shutdown)
			send := func() {
				t.Helper()
				if _, err := sup.Send(context.Background(), "k", "chat", "hello"); err != nil {
					t.Fatal(err)
				}
			}
			send()

			ended := make(chan struct{})
			go func() { defer close(ended); end(sup) }()
			for len(sup.Live()) > 0 {
				time.Sleep(time.Millisecond)
			}
			send()
			select {
			case <-ended:
				t.Fatal("the old process ended before the key was opened again; the test shows nothing")
			default:
			}
			<-ended

			rec, err := st.GetHarnessSession("k")
			if err != nil || rec == nil {
				t.Fatalf("the open session has no row: %+v, %v", rec, err)
			}
			if rec.State == HarnessClosed || rec.State == HarnessDead {
				t.Errorf("the open session is written down as %q (%q)", rec.State, rec.LastError)
			}
			if _, err := os.Stat(filepath.Join(root, sanitize("k"))); err != nil {
				t.Errorf("the open session's directory: %v", err)
			}

			sup.Close("k")
			if rec, _ := st.GetHarnessSession("k"); rec != nil && rec.State != HarnessClosed {
				t.Errorf("closed with nothing opened since, it is %q", rec.State)
			}
		})
	}
}
