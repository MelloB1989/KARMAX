package runtime

import (
	"context"
	"errors"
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
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// A lane's turn runs out of time in a real session, which acts while it is
// closed. It is run once, and its caller and its late answer do not wait for
// each other: with a task owner the late answer waits for the turn's outcome.
func TestALaneTurnThatRunsOutOfTimeInARealSessionIsRunOnce(t *testing.T) {
	for _, owned := range []bool{false, true} {
		t.Run(map[bool]string{false: "no owner", true: "task owner"}[owned], func(t *testing.T) {
			t.Setenv("KARMAX_COALESCE", "1ns") // on, with no wait: 0s is off
			dir := t.TempDir()
			got, bin := filepath.Join(dir, "got"), filepath.Join(dir, "cli.sh")
			if err := os.WriteFile(bin, []byte("#!/bin/bash\ntrap '"+strings.ReplaceAll(stopErrTool+stopErrResult, "'", `'\''`)+"exit 130' INT\n"+
				"while IFS= read -r line; do case \"$line\" in *'send the letter'*) echo x >> '"+got+"';; esac; sleep 30; done\n"), 0o755); err != nil {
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
			say := func(text string) error { mu.Lock(); defer mu.Unlock(); said = append(said, text); return nil }
			a.SetCommsSend(func(_, _, text string) error { return say(text) })
			a.SetStatusSend(func(_, _, text string) error { return say(text) })
			o := &stopErrOwner{}
			if owned {
				a.SetTaskOwner(o)
			}
			a.SetHarnessBrain(agent.NewHarnessBrain(harnessSenderFor{sup: sup, prompts: map[string]string{}}, "agent:a", "orchestrator", nil))
			if err := a.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = a.Stop() })
			e := bus.NewEvent(bus.EventCommsMessage, "a", map[string]any{"channel_id": "op-1", "channel_type": "whatsapp",
				"karmax_channel_id": "wa", "sender_id": "p-op", "content": "send the letter", "message_id": "m1"})
			began := time.Now()
			if err := a.Send(e); err != nil {
				t.Fatal(err)
			}
			settled := func() bool {
				mu.Lock()
				defer mu.Unlock()
				o.mu.Lock()
				defer o.mu.Unlock()
				return len(said) > 0 || len(o.taken) > 0
			}
			for !settled() {
				if time.Since(began) > 30*time.Second {
					notes, _ := db.ListNotifications(20)
					row, _, _ := db.AgentTurnByEvent(e.ID)
					t.Fatalf("nobody heard of it: %+v, the app: %+v", row, notes)
				}
				time.Sleep(10 * time.Millisecond)
			}
			if took := time.Since(began); took > 9*time.Second {
				t.Errorf("it took %s: the call and its late answer waited for each other", took)
			}
			time.Sleep(time.Second)
			ran, _ := os.ReadFile(got)
			if n := strings.Count(string(ran), "x"); n != 1 {
				t.Errorf("run %d times", n)
			}
			mu.Lock()
			defer mu.Unlock()
			o.mu.Lock()
			defer o.mu.Unlock()
			if on, _ := agent.LaneConfigFromEnv(); on == nil {
				t.Fatal("lanes are off")
			}
			for _, text := range said {
				if strings.Contains(text, "othing was done") {
					t.Errorf("it ran a command, and the operator is told %q", text)
				}
			}
			if len(said)+len(o.taken) != 1 {
				t.Errorf("told %q, %d tasks: want one of the two", said, len(o.taken))
			}
			t.Logf("said %q, tasks %d, late to it %d", said, len(o.taken), len(o.late))
		})
	}
}

// A loop's question runs out of time, for a run that waited for a quiet chat.
// It is asked again only when nothing is in doubt, and else told of, once.
func TestAQuietLoopsQuestionThatRanOutOfTime(t *testing.T) {
	for name, unsure := range map[string]bool{"did nothing": false, "may have acted": true} {
		t.Run(name, func(t *testing.T) {
			gateOn(t)
			rt, _, c, deliver := quietLoop(t, "30s")
			s := &circleSession{end: func(context.Context) (agent.HarnessTurn, error) {
				return agent.HarnessTurn{TimedOut: true, Unsure: unsure, NoFallback: true}, errors.New("harness turn timed out after 10m")
			}}
			startAsker(t, t.Context(), rt, s)
			l := askingLoop()
			rt.loopkitLoops = map[string]loopkit.Loop{l.Name: l}
			// Told before it is done: a crash between the two must not lose the word.
			if _, err := rt.store.DB().Exec(`CREATE TRIGGER told_first BEFORE UPDATE OF status ON loop_triggers WHEN NEW.status = 'done'
				AND NOT EXISTS (SELECT 1 FROM notifications WHERE kind = 'abandoned') BEGIN SELECT RAISE(ABORT, 'done before it was told'); END`); err != nil {
				t.Fatal(err)
			}
			more := map[string]any{"karmax_channel_id": "wa", "audience": "group"}
			deliver("e1", "room", more)
			c.advance(29 * time.Second)
			deliver("e2", "room", more)
			if n := s.asked.Load(); n != 0 {
				t.Fatalf("asked %d times before the chat was quiet", n)
			}
			c.advance(30 * time.Second)
			want := store.LoopTriggerRetry
			if unsure {
				want = store.LoopTriggerDone
			}
			waitUntil(t, "the run's end", func() bool { return triggerStatus(t, rt, l.Name, "e2").Status == want })
			told := 0
			if unsure {
				told = 1
				waitUntil(t, "the end of the message before it", func() bool { return triggerStatus(t, rt, l.Name, "e1").Status == want })
			}
			if n, k := s.asked.Load(), abandoned(t, rt); n != 1 || k != told {
				t.Errorf("asked %d times, told %d times, want 1 and %d", n, k, told)
			}
		})
	}
}
