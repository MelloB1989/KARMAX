package runtime

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
)

// review21Round runs one round of a task and gives the context it ran on.
func review21Round(t *testing.T, rt *KarmaxRuntime, id string) (store.Task, context.Context) {
	t.Helper()
	task, found, err := rt.store.GetTask(id)
	if err != nil || !found {
		t.Fatal(found, err)
	}
	done := make(chan struct{})
	go func() { defer close(done); rt.runTaskRound(context.Background(), task) }()
	var at context.Context
	for i := 0; at == nil && i < 500; i++ {
		time.Sleep(10 * time.Millisecond)
		at = rt.harness.TurnContextOf(task.SessionKey)
	}
	<-done
	if at == nil {
		t.Fatal("the round did not run")
	}
	return task, at
}

// What a round read is in the progress it leaves. The session that starts over at
// its turn limit is given that progress, and must be no better known for it.
func TestReview21ProgressKeepsWhatTheRoundReadPastTheTurnLimit(t *testing.T) {
	for _, limit := range []int{0, 1} { // 0: the same session goes on (control)
		rt := review20Runtime(t, 0)
		script := `#!/bin/bash
/usr/bin/mkdir -p "$HOME/.claude/projects/p"
prev=
for a in "$@"; do [ "$prev" = --session-id ] && : > "$HOME/.claude/projects/p/$a.jsonl"; prev=$a; done
while IFS= read -r line; do
  if [ ! -e "$HOME/did-read" ]; then : > "$HOME/did-read"; echo "$HOME $line" | /usr/bin/cut -c1-90 >> "$HOME/reads"
    echo '{"type":"assistant","message":{"model":"m","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{}}]}}'; fi
  /usr/bin/sleep 1
  echo '{"type":"result","subtype":"success","is_error":false,"result":"zebra is told in private\nSTATUS: working","num_turns":1,"duration_ms":10,"usage":{}}'
done
`
		if err := os.WriteFile(rt.cfg.Harness.Binary, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		rt.harness.Shutdown()
		rt.cfg.Harness.Kinds = map[string]config.HarnessKindConfig{"task": {MaxTurns: limit}}
		rt.harness = rt.startHarness()
		t.Cleanup(func() { rt.harness.Shutdown() })
		task := asked(t, rt, "1", "1@g.us", func(e bus.Event) { e.Payload["audience"] = "group" })
		who, known := rt.howtoAsker(task)
		if !known {
			t.Fatal("nobody asked")
		}
		own := memory.Told(memory.WithSource(context.Background(), who.Source()))
		if err := rt.store.UpdateTask(task.ID, store.TaskUpdate{Status: store.TaskOpen, Source: own}); err != nil {
			t.Fatal(err)
		}
		_, first := review21Round(t, rt, task.ID)
		if s := memory.SourceFrom(first).AfterTurn(first); review20Own(s) {
			t.Fatalf("limit %d: the round that read is not marked, the test proves nothing: %+v", limit, s)
		}
		one, _ := rt.store.GetHarnessSession(task.SessionKey)
		before, second := review21Round(t, rt, task.ID)
		two, _ := rt.store.GetHarnessSession(task.SessionKey)
		kept, _, _ := rt.store.KVGet("conversation-shown", task.SessionKey)
		home, _ := os.ReadFile(os.Getenv("HOME") + "/reads")
		t.Logf("limit %d: session %s (%d turns) then %s (%d turns); kept %q; reads %q", limit, one.HarnessSessionID, one.Turns, two.HarnessSessionID, two.Turns, kept, home)
		t.Logf("limit %d: progress given to round 2: %q, source %s", limit, before.Progress, before.Source)
		if s := memory.SourceFrom(second).AfterTurn(second); review20Own(s) {
			t.Errorf("limit %d: round 2 has round 1's words before it, and its note is the group's own: %+v", limit, s)
		}
	}
}

// The whole way: a note told in private, a round that is shown it, the progress it
// leaves, the session after the turn limit, a note saved there, and the list of what
// may be opened to a whole company.
func TestReview21APrivateNoteReachesTheUsualListByATasksProgress(t *testing.T) {
	for _, limit := range []int{0, 1} {
		rt := review20Runtime(t, 0)
		script := `#!/bin/bash
/usr/bin/mkdir -p "$HOME/.claude/projects/p"
prev=
for a in "$@"; do [ "$prev" = --session-id ] && : > "$HOME/.claude/projects/p/$a.jsonl"; prev=$a; done
while IFS= read -r line; do
  /usr/bin/sleep 1
  echo '{"type":"result","subtype":"success","is_error":false,"result":"zebra is told in private\nSTATUS: working","num_turns":1,"duration_ms":10,"usage":{}}'
done
`
		if err := os.WriteFile(rt.cfg.Harness.Binary, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		rt.harness.Shutdown()
		rt.cfg.Harness.Kinds = map[string]config.HarnessKindConfig{"task": {MaxTurns: limit}}
		rt.harness = rt.startHarness()
		t.Cleanup(func() { rt.harness.Shutdown() })
		task := asked(t, rt, "1", "1@g.us", func(e bus.Event) { e.Payload["audience"] = "group" })
		who, _ := rt.howtoAsker(task)
		group := who.Source()
		if err := rt.store.UpdateTask(task.ID, store.TaskUpdate{Status: store.TaskOpen, Source: memory.Told(memory.WithSource(context.Background(), group))}); err != nil {
			t.Fatal(err)
		}
		rt.memory.UseScopes(memory.ScopesOn)
		mgr := rt.memory.For("a", "a")
		if _, err := mgr.Save(t.Context(), memory.MemoryEntry{Content: "zebra is told in private", Source: memory.ChatSource("slack", "w", "D1", "u", "m", time.Now())}); err != nil {
			t.Fatal(err)
		}
		during := make(chan struct{})
		go func() { // the operator's own tools of the session read all, as a command run in it does
			defer close(during)
			for i := 0; i < 500; i++ {
				if at := rt.harness.TurnContextOf(task.SessionKey); at != nil {
					if _, err := mgr.As(memory.TheOperator).Search(at, memory.Query{Text: "zebra", TopK: 5}); err != nil {
						t.Error(err)
					}
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
		}()
		_, first := review21Round(t, rt, task.ID)
		<-during
		if s := group.AfterTurn(first); review20Own(s) {
			t.Fatalf("limit %d: round 1 is not marked, the test proves nothing", limit)
		}
		_, second := review21Round(t, rt, task.ID)
		derived, err := mgr.Save(t.Context(), memory.MemoryEntry{Content: "The aardvark plan was agreed.", Source: group.AfterTurn(second)})
		if err != nil {
			t.Fatal(err)
		}
		scopes := memory.NewScopes(rt.memory, rt.store, "a", "a", rt.log)
		if err := scopes.UseShared(map[string]string{"acme": "acme-shared"}); err != nil {
			t.Fatal(err)
		}
		list, err := scopes.ProposeOf(t.Context(), "acme", review21Judge{}, memory.ProposeOptions{MaxCalls: 50})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("limit %d: %s: %d lines, private %d, unsure %d, left %v", limit, derived.ID, len(list.Lines), list.Private, list.Unsure, list.Left)
		for _, l := range list.Lines {
			t.Errorf("limit %d: the usual list offers %q from %q, warning %q", limit, l.Text, l.From, l.Warning)
		}
		if len(list.Lines) == 0 {
			continue
		}
		if _, err := scopes.Open(t.Context(), "acme", "list", "op", list.Lines); err != nil {
			t.Fatal(err)
		}
		staff := memory.Asker{Strict: true, Conversation: "shared:acme"}
		got, err := rt.memory.For("a", "acme-shared").As(staff).Search(t.Context(), memory.Query{Text: "aardvark", TopK: 5})
		t.Logf("limit %d: after it is opened, a read of the shared section, as RecallFor makes it, finds %d (%v)", limit, len(got), err)
	}
}

// review21Judge says of every note that it is the organisation's.
type review21Judge struct{}

func (review21Judge) Kinds(_ context.Context, notes []string) ([]memory.NoteKind, error) {
	out := make([]memory.NoteKind, len(notes))
	for i := range out {
		out[i] = memory.KindOrganisation
	}
	return out, nil
}

// An older KARMAX adds to a task's progress and says nothing of its source.
func TestReview21AnOlderVersionsProgressIsOfUnknownOrigin(t *testing.T) {
	rt := review20Runtime(t, 0)
	task := asked(t, rt, "1", "1@g.us", func(e bus.Event) { e.Payload["audience"] = "group" })
	who, _ := rt.howtoAsker(task)
	if err := rt.store.UpdateTask(task.ID, store.TaskUpdate{Status: store.TaskOpen, Source: memory.Told(memory.WithSource(context.Background(), who.Source()))}); err != nil {
		t.Fatal(err)
	}
	if err := rt.store.UpdateTask(task.ID, store.TaskUpdate{Status: store.TaskOpen, Progress: "words of a late turn"}); err != nil {
		t.Fatal(err)
	}
	_, at := review21Round(t, rt, task.ID)
	if s := memory.SourceFrom(at).AfterTurn(at); review20Own(s) {
		t.Errorf("a note of the round is the group's own: %+v", s)
	}
}

// An older KARMAX runs a turn of the session in between and notes nothing.
func TestReview21ThereAndBack(t *testing.T) {
	rt := review20Runtime(t, 0)
	review20Send(t, rt, t.Context(), "agent:k", "hi")
	if s := review20Send(t, rt, t.Context(), "agent:k", "hi"); !review20Own(s) {
		t.Fatalf("a clean session is marked, the test proves nothing: %+v", s)
	}
	rt.harness.Shutdown()
	if err := rt.store.RecordHarnessTurn("agent:k", 0, 0, 0, 0, time.Now()); err != nil { // the older one's turn
		t.Fatal(err)
	}
	next := &KarmaxRuntime{bus: rt.bus, agents: rt.agents, store: rt.store, log: rt.log, cfg: rt.cfg, who: rt.who, memory: rt.memory,
		apiBrowserToken: rt.apiBrowserToken, apiWorkerToken: rt.apiWorkerToken, apiBaseURL: rt.apiBaseURL}
	next.harness = next.startHarness()
	t.Cleanup(func() { next.harness.Shutdown() })
	if s := review20Send(t, next, t.Context(), "agent:k", "hi"); review20Own(s) {
		t.Errorf("what the older one's turn read is not known, and a note is the group's own: %+v", s)
	}
}

// The operator reads everything, however marked the session is.
func TestReview21TheOperatorStillReadsAll(t *testing.T) {
	rt := review20Runtime(t, 0)
	rt.memory.UseScopes(memory.ScopesOn)
	mgr := rt.memory.For("a", "a")
	for _, e := range []memory.MemoryEntry{
		{Content: "zebra one, told in private", Source: memory.ChatSource("slack", "w", "D1", "u", "m", time.Now())},
		{Content: "zebra two, from nowhere known"},
		{Content: "zebra three, of a group", Source: memory.ChatSource("whatsapp", "", "1@g.us", "u", "m", time.Now())},
	} {
		if _, err := mgr.Save(t.Context(), e); err != nil {
			t.Fatal(err)
		}
	}
	turn := new(memory.Turn)
	ctx := memory.InTurn(memory.WithSource(t.Context(), memory.Internal("app")), turn)
	review20Send(t, rt, ctx, "agent:o", "please read")
	for range 2 {
		found, err := mgr.As(memory.TheOperator).Search(ctx, memory.Query{Text: "zebra", TopK: 10})
		if err != nil || len(found) != 3 {
			t.Errorf("the operator finds %d of 3 (%v)", len(found), err)
		}
	}
}
