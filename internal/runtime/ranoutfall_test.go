package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/api"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/harness"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
	"go.uber.org/zap"
)

// heardBrain is a fallback that works, and counts what it is asked.
type heardBrain struct {
	agent.Brain
	asked atomic.Int32
}

func (*heardBrain) SetTurnContext(string) {}
func (b *heardBrain) ProcessMessageWithheld(context.Context, string, []tools.Tool, map[string]bool) (string, []karmahelper.ToolCallRecord, error) {
	b.asked.Add(1)
	time.Sleep(300 * time.Millisecond)
	return "the fallback's answer", nil, nil
}

// A turn runs out of time in a real session, and is finished while that is
// closed: its answer is the only one, and no fallback does the message again.
func TestATurnFinishedAsItsSessionClosesIsNotGivenToTheFallback(t *testing.T) {
	const answer = `echo '{"type":"result","subtype":"success","is_error":false,"result":"the late answer","usage":{}}'; `
	for name, end := range map[string]string{"it only answered": answer, "it acted and answered": stopErrTool + answer,
		"it answered, and a task could take it": answer, "it acted, and a task could take it": stopErrTool + answer} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("KARMAX_COALESCE", "1ns") // on, with no wait
			dir := t.TempDir()
			bin := filepath.Join(dir, "cli.sh")
			if err := os.WriteFile(bin, []byte("#!/bin/bash\ntrap '"+strings.ReplaceAll(end, "'", `'\''`)+"exit 0' INT\n"+
				"while IFS= read -r line; do while :; do sleep 0.05; done; done\n"), 0o755); err != nil {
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
			owner := &noOwner{}
			if strings.HasSuffix(name, "a task could take it") {
				a.SetTaskOwner(owner)
			}
			back := &heardBrain{}
			a.SetHarnessBrain(agent.NewHarnessBrain(harnessSenderFor{sup: sup, prompts: map[string]string{}}, "agent:a", "orchestrator", back))
			if err := a.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = a.Stop() })
			if err := a.Send(bus.NewEvent(bus.EventCommsMessage, "a", map[string]any{"channel_id": "op-1", "channel_type": "whatsapp",
				"karmax_channel_id": "wa", "sender_id": "p-op", "content": "send the letter", "message_id": "m1"})); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, "an answer", func() bool { mu.Lock(); defer mu.Unlock(); return len(said) > 0 })
			time.Sleep(1500 * time.Millisecond)
			mu.Lock()
			defer mu.Unlock()
			if n := back.asked.Load(); n != 0 || len(said) != 1 || said[0] != "the late answer" {
				t.Errorf("the fallback was asked %d times, said %q", n, said)
			}
			if n := owner.asked.Load(); n != 0 {
				t.Errorf("a task owner was given what is done %d times", n)
			}
		})
	}
}

// noOwner is a task owner that nothing should be given to.
type noOwner struct{ asked atomic.Int32 }

func (o *noOwner) HandOff(context.Context, agent.Handoff) (agent.HandoffResult, error) {
	o.asked.Add(1)
	return agent.HandoffResult{TaskID: "req-1", Ack: "on it"}, nil
}
func (o *noOwner) LateResult(string, agent.HarnessTurn) { o.asked.Add(1) }
func (o *noOwner) InFlight(string) []string             { return nil }

// The same in the app's chat: the late answer is the chat's answer, and no task
// starts on a request that is done.
func TestAnAppChatTurnFinishedAsItsSessionClosesIsItsAnswer(t *testing.T) {
	t.Setenv("KARMAX_COALESCE", "1ns")
	dir := t.TempDir()
	bin := filepath.Join(dir, "cli.sh")
	end := `echo '{"type":"result","subtype":"success","is_error":false,"result":"the late answer","usage":{}}'; `
	if err := os.WriteFile(bin, []byte("#!/bin/bash\ntrap '"+strings.ReplaceAll(end, "'", `'\''`)+"exit 0' INT\n"+
		"while IFS= read -r line; do while :; do sleep 0.05; done; done\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := store.New(filepath.Join(dir, "t.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	sup := harness.New(harness.Config{Binary: bin, WorkdirRoot: dir, MaxLive: 2, Env: os.Environ(),
		Policies: map[string]harness.Policy{"chat": {TurnTimeout: time.Second}},
	}, harnessStore{db}, harness.NewBreaker(0.95, nil), harnessLog{zap.NewNop()}, nil)
	t.Cleanup(sup.Shutdown)
	rt := &KarmaxRuntime{cfg: &config.KarmaxConfig{}, store: db, log: zap.NewNop(), harness: sup, loopDefaultAgent: "a"}
	got, err := rt.chatTurn(t.Context(), "11111111-1111-4111-8111-111111111111", "send the letter", api.ChatTurnOptions{}, func(api.ChatEvent) {})
	if err != nil || got != "the late answer" {
		t.Errorf("the chat heard %q, %v", got, err)
	}
	if tasks, err := db.ListTasks("live", 5); err != nil || len(tasks) != 0 {
		t.Errorf("%d tasks started on it, %v", len(tasks), err)
	}
}
