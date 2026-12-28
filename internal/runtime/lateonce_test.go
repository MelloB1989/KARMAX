package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/harness"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// Without lanes too, a turn that no task can take over and that is answered as
// its session closes is not done again by the fallback.
func TestWithoutLanesATurnAnsweredAsItsSessionClosesIsAnsweredOnce(t *testing.T) {
	const answer = `echo '{"type":"result","subtype":"success","is_error":false,"result":"the late answer","usage":{}}'; exit 0`
	message := map[string]any{"channel_id": "op-1", "channel_type": "whatsapp", "karmax_channel_id": "wa", "sender_id": "p-op", "content": "send the letter", "message_id": "m1"}
	for name, c := range map[string]struct {
		evt    bus.Event
		owned  bool
		answer bool // it is said in a chat
	}{
		"a message, and nobody to take it": {bus.NewEvent(bus.EventCommsMessage, "a", message), false, true},
		"a job, which is nobody's to take": {bus.NewEvent(bus.EventScheduledJob, "a", map[string]any{"prompt": "send the letter"}), true, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("KARMAX_COALESCE", "")
			dir := t.TempDir()
			bin, had := filepath.Join(dir, "cli.sh"), filepath.Join(dir, "had")
			if err := os.WriteFile(bin, []byte("#!/bin/bash\ntrap '"+strings.ReplaceAll(answer, "'", `'\''`)+"' INT\n"+
				"while IFS= read -r line; do : > '"+had+"'; while :; do sleep 0.05; done; done\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			db, err := store.New(filepath.Join(dir, "t.db"), zap.NewNop())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { time.Sleep(100 * time.Millisecond); db.Close() })
			sup := harness.New(harness.Config{Binary: bin, WorkdirRoot: dir, MaxLive: 2, Env: os.Environ(),
				Policies: map[string]harness.Policy{"orchestrator": {TurnTimeout: time.Second}},
			}, harnessStore{db}, harness.NewBreaker(0.95, nil), harnessLog{zap.NewNop()}, nil)
			t.Cleanup(sup.Shutdown)
			a := agent.NewAgent(agent.AgentDef{ID: "a", Provider: "openai", Model: "gpt-4o"}, bus.NewLog(db, "", zap.NewNop()), db,
				memory.NewManager("a", "a", dir, db, zap.NewNop()), nil, nil, zap.NewNop())
			a.SetOperatorChats([]string{"op-1"})
			var mu sync.Mutex
			var said []string
			say := func(_, _, text string) error { mu.Lock(); defer mu.Unlock(); said = append(said, text); return nil }
			a.SetCommsSend(say)
			a.SetStatusSend(say)
			owner := &noOwner{}
			if c.owned {
				a.SetTaskOwner(owner)
			}
			back := &heardBrain{}
			a.SetHarnessBrain(agent.NewHarnessBrain(harnessSenderFor{sup: sup, prompts: map[string]string{}}, "agent:a", "orchestrator", back))
			if err := a.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = a.Stop() })
			if err := a.Send(c.evt); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, "the session to have it", func() bool { _, err := os.Stat(had); return err == nil })
			time.Sleep(3500 * time.Millisecond)
			mu.Lock()
			defer mu.Unlock()
			if back.asked.Load() != 0 || owner.asked.Load() != 0 {
				t.Errorf("the fallback was asked %d times, the task owner %d; said %q", back.asked.Load(), owner.asked.Load(), said)
			}
			if c.answer && (len(said) != 1 || said[0] != "the late answer") {
				t.Errorf("said %q", said)
			}
		})
	}
}
