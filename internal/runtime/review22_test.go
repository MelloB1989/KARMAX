package runtime

import (
	"context"
	"os"
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
)

// A blocked round goes by CompleteTaskRound; a late turn adds words while a round runs.
func TestReview22BlockedAndLateWordsKeepTheirOrigin(t *testing.T) {
	rt := review20Runtime(t, 0)
	rt.harness.Shutdown()
	script := `#!/bin/bash
/usr/bin/mkdir -p "$HOME/.claude/projects/p"
prev=
for a in "$@"; do [ "$prev" = --session-id ] && : > "$HOME/.claude/projects/p/$a.jsonl"; prev=$a; done
while IFS= read -r line; do
  case "$line" in *"please read"*) echo '{"type":"assistant","message":{"model":"m","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{}}]}}';; esac
  /usr/bin/sleep 1
  s=working; case "$line" in *"please block"*) s=blocked;; esac
  echo '{"type":"result","subtype":"success","is_error":false,"result":"some words\nSTATUS: '$s'\nREPORT: r","num_turns":1,"duration_ms":10,"usage":{}}'
done
`
	if err := os.WriteFile(rt.cfg.Harness.Binary, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	rt.cfg.Harness.Kinds = map[string]config.HarnessKindConfig{"task": {MaxTurns: 1}}
	rt.harness = rt.startHarness()
	t.Cleanup(func() { rt.harness.Shutdown() })
	made := asked(t, rt, "1", "1@g.us", func(e bus.Event) { e.Payload["audience"] = "group" })
	who, _ := rt.howtoAsker(made)
	own := memory.Told(memory.WithSource(context.Background(), who.Source()))
	for _, c := range []struct {
		id, goal string
		late, ok bool
	}{{"clean", "fix it", false, true}, {"cleanblock", "please block", false, true}, {"block", "please read, please block", false, false}, {"late", "fix it", true, false}} {
		task, err := rt.store.CreateTask(store.Task{ID: c.id, AgentID: packAgent, Title: c.id, Goal: c.goal, ChannelID: "me", Target: "1@g.us", RequestID: made.RequestID, Source: own})
		if err != nil {
			t.Fatal(err)
		}
		if c.late {
			go func() {
				for rt.harness.TurnContextOf(task.SessionKey) == nil {
				}
				_ = rt.appendTaskProgress(c.id, "\n\nlate words")
			}()
		}
		review21Round(t, rt, c.id)
		after, _, err := rt.store.GetTask(c.id)
		if err != nil {
			t.Fatal(err)
		}
		turn := new(memory.Turn)
		turn.StartFrom(after.Source)
		s := who.Source().AfterTurn(memory.InTurn(context.Background(), turn))
		t.Logf("%s: status %s progress %q source %s", c.id, after.Status, after.Progress, after.Source)
		if review20Own(s) != c.ok {
			t.Errorf("%s: own %v, want %v", c.id, review20Own(s), c.ok)
		}
	}
	// The operator's own task: how marked is it, at the start and after a clean round?
	op := memory.TheOperator.Source()
	turn := new(memory.Turn)
	turn.StartFrom(memory.Told(memory.WithSource(context.Background(), memory.Internal("app"))))
	s := op.AfterTurn(memory.InTurn(context.Background(), turn))
	first := memory.InTurn(memory.WithSource(context.Background(), op), turn)
	after := op.AfterTurn(first)
	t.Logf("operator's task: from its making alone apart %v unsure %v; in round 1 apart %v unsure %v", s.Apart, s.Unsure, after.Apart, after.Unsure)
}
