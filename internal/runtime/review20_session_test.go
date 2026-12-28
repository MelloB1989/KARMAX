package runtime

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/harness"
	"github.com/MelloB1989/karmax/internal/memory"
)

// review20Runtime has a session that uses its shell in a turn that says "read".
func review20Runtime(t *testing.T, maxTurns int) *KarmaxRuntime {
	t.Helper()
	rt := sessionRuntime(t)
	// It keeps a transcript as the CLI does, or a restart would start it over.
	script := `#!/bin/bash
/usr/bin/mkdir -p "$HOME/.claude/projects/p"
prev=
for a in "$@"; do [ "$prev" = --session-id ] && : > "$HOME/.claude/projects/p/$a.jsonl"; prev=$a; done
while IFS= read -r line; do
  case "$line" in *"please read"*) echo '{"type":"assistant","message":{"model":"m","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{}}]}}';; esac
  case "$PWD" in */task*) /usr/bin/sleep 1;; esac
  echo '{"type":"result","subtype":"success","is_error":false,"result":"ok","num_turns":1,"duration_ms":10,"usage":{}}'
done
`
	if err := os.WriteFile(rt.cfg.Harness.Binary, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	rt.cfg.Harness.Kinds = map[string]config.HarnessKindConfig{"agent": {MaxTurns: maxTurns}}
	rt.bus = bus.NewLog(rt.store, "test", zap.NewNop())
	rt.agents = agent.NewRegistry(rt.bus, rt.store, zap.NewNop())
	rt.harness = rt.startHarness()
	t.Cleanup(func() { rt.harness.Shutdown() })
	return rt
}

func review20Send(t *testing.T, rt *KarmaxRuntime, ctx context.Context, key, text string) memory.Source {
	t.Helper()
	dir := filepath.Join(rt.cfg.Harness.WorkdirRoot, "r20", strings.ReplaceAll(key, ":", "_"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if memory.TurnFrom(ctx) == nil {
		ctx = memory.InTurn(ctx, new(memory.Turn))
	}
	if _, err := rt.harness.SendWith(ctx, key, "agent", text, harness.Options{Workdir: dir}); err != nil {
		t.Fatal(err)
	}
	return groupAfter(ctx)
}

func review20Own(s memory.Source) bool { return !s.Apart && !s.Unsure }

// agent-05's test of ad725de5, with the supervisor as the daemon wires it.
func TestReview20WhatASessionReadStaysKnownInItsNextTurn(t *testing.T) {
	rt := review20Runtime(t, 0)
	for i, text := range []string{"please read", "hi"} {
		if s := review20Send(t, rt, t.Context(), "agent:k", text); review20Own(s) {
			t.Errorf("turn %d: a note is the group's own: %+v", i+1, s)
		}
	}
	rt.harness.Shutdown() // and a new daemon
	next := &KarmaxRuntime{bus: rt.bus, agents: rt.agents, store: rt.store, log: rt.log, cfg: rt.cfg, who: rt.who, memory: rt.memory,
		apiBrowserToken: rt.apiBrowserToken, apiWorkerToken: rt.apiWorkerToken, apiBaseURL: rt.apiBaseURL}
	next.harness = next.startHarness()
	t.Cleanup(func() { next.harness.Shutdown() })
	if s := review20Send(t, next, t.Context(), "agent:k", "hi"); review20Own(s) {
		t.Errorf("after a restart: a note is the group's own: %+v", s)
	}
}

// One session answers every chat of its agent when circles are off. What was
// typed in a direct chat is before it when the group writes, and no tool read it.
func TestReview20TheWordsOfADirectTurnStayBeforeTheGroups(t *testing.T) {
	rt := review20Runtime(t, 0)
	direct := memory.WithSource(t.Context(), memory.ChatSource("slack", "w", "D1", "u", "m", time.Now()))
	review20Send(t, rt, direct, "agent:a", "my salary is a secret")
	if s := review20Send(t, rt, t.Context(), "agent:a", "note what you know"); review20Own(s) {
		t.Errorf("a note of the group's turn is the group's own: apart %v, unsure %v", s.Apart, s.Unsure)
	}
}

// A run asks one session and puts its answer to another. The second has the
// words of the first before it from then on.
func TestReview20WhatOneSessionTellsAnotherStaysBeforeIt(t *testing.T) {
	rt := review20Runtime(t, 0)
	review20Send(t, rt, t.Context(), "agent:first", "please read")
	run := memory.InTurn(t.Context(), new(memory.Turn))
	review20Send(t, rt, run, "agent:first", "what was in it?")
	if s := review20Send(t, rt, run, "agent:second", "the first one says ..."); review20Own(s) {
		t.Errorf("the run itself: %+v", s)
	}
	if s := review20Send(t, rt, t.Context(), "agent:second", "note that down"); review20Own(s) {
		t.Errorf("the next turn of the second session: a note is the group's own: %+v", s)
	}
}

// A task is written by the session that hands its work over, in its own words.
// With circles off a group's request is worked so, for that group.
func TestReview20ATaskIsNoBetterKnownThanTheSessionThatMadeIt(t *testing.T) {
	rt := review20Runtime(t, 0)
	review20Send(t, rt, t.Context(), "agent:"+packAgent, "please read") // and then it hands over what it read
	task := asked(t, rt, "1", "1@g.us", func(e bus.Event) { e.Payload["audience"] = "group" })
	done := make(chan struct{})
	go func() { defer close(done); rt.runTaskRound(context.Background(), task) }()
	var at context.Context
	for i := 0; at == nil && i < 300; i++ {
		time.Sleep(10 * time.Millisecond)
		at = rt.harness.TurnContextOf(task.SessionKey)
	}
	<-done
	if at == nil {
		t.Fatal("the round did not run")
	}
	src := memory.SourceFrom(at)
	if src.Conversation == "" {
		t.Fatalf("the round is not the group's: %+v", src)
	}
	if s := src.AfterTurn(at); review20Own(s) {
		t.Errorf("a note of the round is the group's own: %+v", s)
	}
}

// Not a failing test: how much of a made-up day a group's session is marked.
// 120 turns a day for five days, one in every n of which uses a tool that says
// not what it read, under the turn limits of the config.
func TestReview20AMadeUpDay(t *testing.T) {
	if testing.Short() {
		t.Skip()
	}
	for _, limit := range []int{40, 200, 500} {
		for _, every := range []int{100, 20, 5} {
			rt := review20Runtime(t, limit)
			alone, kept, freed, was := 0, 0, 0, false
			const turns = 600
			for i := 1; i <= turns; i++ {
				text := "hi"
				if i%every == every/2 {
					text = "please read"
				} else {
					alone++ // what the turn alone would say
				}
				o := review20Own(review20Send(t, rt, t.Context(), "agent:g", text))
				if o {
					kept++
				}
				if o && was {
					freed++
				}
				was = !o
			}
			rt.harness.Shutdown()
			fmt.Printf("limit %d, one in %d reads: a group's own note could be kept in %d of %d turns (%d%%), by the turn alone %d (%d%%); the mark went %d times\n",
				limit, every, kept, turns, 100*kept/turns, alone, 100*alone/turns, freed)
		}
	}
}
