package runtime

import (
	"context"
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

type stopErrOwner struct {
	mu    sync.Mutex
	taken []agent.Handoff
	late  []agent.HarnessTurn
}

func (o *stopErrOwner) HandOff(_ context.Context, h agent.Handoff) (agent.HandoffResult, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.taken = append(o.taken, h)
	return agent.HandoffResult{TaskID: "task-1", Ack: "on it"}, nil
}
func (o *stopErrOwner) LateResult(_ string, t agent.HarnessTurn) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.late = append(o.late, t)
}
func (o *stopErrOwner) InFlight(string) []string { return nil }

const (
	stopErrResult = `echo '{"type":"result","subtype":"error_during_execution","is_error":true,"usage":{}}'; `
	stopErrTool   = `echo '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"send the letter"}}]}}'; `
)

// A real supervisor over a CLI that, sent SIGINT, ends its turn with an error
// result as the real one does; an agent with a message in it is stopped.
// Whatever becomes of the message, it is not closed as answered, and one that
// acted is never left to be run again.
func TestReviewStopErrThroughARealSession(t *testing.T) {
	t.Setenv("KARMAX_COALESCE", "") // off: the per-message path; a lane closes a cut turn's row at the next start and hands it to no task (TestALaneTurnThatActsWhileItStopsIsNotRunAgain)
	for name, c := range map[string]struct {
		before, onInt string
		acted, owned  bool
	}{
		"idle, task owner":            {"", stopErrResult, false, true},
		"idle, no owner":              {"", stopErrResult, false, false},
		"idle, no result":             {"", "", false, true},
		"acted before, owner":         {stopErrTool, stopErrResult, true, true},
		"acted before, no owner":      {stopErrTool, stopErrResult, true, false},
		"acted while stopping, owner": {"", stopErrTool + stopErrResult, true, true},
		"acted while stopping, none":  {"", stopErrTool + stopErrResult, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			got, bin := filepath.Join(dir, "got"), filepath.Join(dir, "cli.sh")
			if err := os.WriteFile(bin, []byte("#!/bin/bash\ntrap '"+strings.ReplaceAll(c.onInt, "'", `'\''`)+"exit 130' INT\n"+
				"while IFS= read -r line; do "+c.before+"touch '"+got+"'; sleep 30; done\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			db, err := store.New(filepath.Join(dir, "t.db"), zap.NewNop())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { time.Sleep(100 * time.Millisecond); db.Close() })
			sup := harness.New(harness.Config{Binary: bin, WorkdirRoot: dir, MaxLive: 2, Env: os.Environ(),
				Policies: map[string]harness.Policy{"orchestrator": {TurnTimeout: time.Minute}},
			}, harnessStore{db}, harness.NewBreaker(0.95, nil), harnessLog{zap.NewNop()}, nil)
			t.Cleanup(sup.Shutdown)
			a := agent.NewAgent(agent.AgentDef{ID: "a", Provider: "openai", Model: "gpt-4o"}, bus.NewLog(db, "", zap.NewNop()), db,
				memory.NewManager("a", "a", dir, db, zap.NewNop()), nil, nil, zap.NewNop())
			a.SetOperatorChats([]string{"op-1"})
			var mu sync.Mutex
			var said []string
			a.SetCommsSend(func(_, to, text string) error {
				mu.Lock()
				defer mu.Unlock()
				said = append(said, to+": "+text)
				return nil
			})
			o := &stopErrOwner{}
			if c.owned {
				a.SetTaskOwner(o)
			}
			a.SetHarnessBrain(agent.NewHarnessBrain(harnessSenderFor{sup: sup, prompts: map[string]string{}}, "agent:a", "orchestrator", nil))
			ctx, end := context.WithCancel(context.Background())
			defer end()
			if err := a.Start(ctx); err != nil {
				t.Fatal(err)
			}
			e := bus.NewEvent(bus.EventCommsMessage, "a", map[string]any{"channel_id": "op-1", "channel_type": "whatsapp",
				"karmax_channel_id": "wa", "sender_id": "p-op", "content": "send the letter", "message_id": "cut"})
			e.ID = "cut"
			if _, err := db.StartAgentTurn(store.AgentTurn{ID: "turn-cut", AgentID: "a", EventID: "cut", EventKind: string(e.Kind),
				EventJSON: "{}", Attempt: 1, StartedAt: time.Now()}); err != nil {
				t.Fatal(err)
			}
			if err := a.Send(e); err != nil {
				t.Fatal(err)
			}
			for i := 0; ; i++ {
				if _, err := os.Stat(got); err == nil {
					break
				}
				if i > 2000 {
					t.Fatal("the session never had the message")
				}
				time.Sleep(10 * time.Millisecond)
			}
			time.Sleep(200 * time.Millisecond)
			if err := a.Stop(); err != nil {
				t.Fatal(err)
			}
			time.Sleep(500 * time.Millisecond)
			row, _, err := db.AgentTurnByEvent("cut")
			if err != nil {
				t.Fatal(err)
			}
			notes, _ := db.ListNotifications(20)
			mu.Lock()
			defer mu.Unlock()
			o.mu.Lock()
			defer o.mu.Unlock()
			var done []string
			for _, h := range o.taken {
				done = append(done, h.Done...)
			}
			for _, l := range o.late { // begun after the cut: it hears of it from the rest of the turn
				for _, tc := range l.ToolCalls {
					done = append(done, string(tc.Input))
				}
			}
			t.Logf("row %s, tasks %d (told %q), late results to it %d, notices %d, said %q", row.Status, len(o.taken), done, len(o.late), len(notes), said)
			if row.Status == store.TurnOK && len(o.taken) == 0 {
				t.Error("closed as answered, though nobody answered")
			}
			if c.acted && row.Status == store.TurnRunning {
				t.Error("it acted and is left to be run again")
			}
			if c.acted && c.owned && !strings.Contains(strings.Join(done, "\n"), "send the letter") {
				t.Error("the task is not told what had been run")
			}
		})
	}
}
