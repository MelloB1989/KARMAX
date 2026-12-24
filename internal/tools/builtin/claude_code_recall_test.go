package builtin

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
)

func chatOf(person, audience string) context.Context {
	return memory.WithSource(context.Background(), memory.SourceOf(bus.Event{Kind: bus.EventCommsMessage, Payload: map[string]any{
		"channel_type": "slack", "karmax_channel_id": "main", "channel_id": person, "sender_id": person, "audience": audience}}))
}

// Once memory goes by who asks, a task is searched for as a whole, and in the
// memory of whoever it is for.
func TestATaskRecallsForItsAsker(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	sc := taskMemory(t, nil)
	t.Setenv("KARMAX_MEMORY_FACTS", "1")
	tool := &ClaudeCodeTool{AgentID: "a", Namespace: "a", MemoryMgr: sc.Global(), Scopes: sc}
	const restarts = "KARMAX restarted twice"
	if err := sc.Global().Write(memory.MemoryEntry{ID: "4", Content: restarts, Category: "context", Source: memory.Internal("test")}); err != nil {
		t.Fatal(err)
	}
	const rent, gate, own = "Rent for the pier", "harbour gate", "Ana keeps"
	for _, c := range []struct {
		name, prompt string
		ctx          context.Context
		want, not    []string
	}{
		{"short words count", "Is the rent due?", context.Background(), []string{rent}, []string{gate, own}},
		{"their direct chat", "harbour gate and spare set", chatOf("ana-1", "dm"), []string{gate, own}, nil},
		{"a group", "harbour gate and spare set", chatOf("ana-1", "group"), []string{gate}, []string{own}},
		{"somebody else", "harbour gate and spare set", chatOf("ben-1", "dm"), []string{gate}, []string{own}},
		{"after a restart", interruptedPrompt("Is the rent due?"), context.Background(), []string{rent}, []string{gate, restarts}},
		{"a very long task", "Is the rent due?" + strings.Repeat(" é", 2000), context.Background(), []string{rent}, []string{gate}},
	} {
		got := memoryBlock(t, tool.memoryContext(c.ctx, c.prompt))
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: no %q in %q", c.name, w, got)
			}
		}
		for _, w := range c.not {
			if strings.Contains(got, w) {
				t.Errorf("%s: %q in %q", c.name, w, got)
			}
		}
	}
}

// A task in the background is still its asker's: when the turn that started it
// is over, and when KARMAX was restarted meanwhile.
func TestABackgroundTaskKeepsItsAsker(t *testing.T) {
	tool, _, log := homeTestTool(t)
	sc := taskMemory(t, tool.Store)
	t.Setenv("KARMAX_MEMORY_FACTS", "1")
	done := make(chan bus.Event, 1)
	tool.MemoryMgr, tool.Scopes = sc.Global(), sc
	tool.Publish = func(e bus.Event) error { done <- e; return nil }
	wait := func() string {
		t.Helper()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Fatal("the task never ended")
		}
		_, args := lastRun(t, log)
		return args
	}
	ctx, cancel := context.WithCancel(chatOf("ana-1", "dm"))
	res, err := tool.Execute(ctx, map[string]any{"prompt": "harbour spare set", "background": true})
	cancel()
	if err != nil || res.IsError {
		t.Fatal(err, res.Error)
	}
	if got := wait(); !strings.Contains(got, "Ana keeps") {
		t.Errorf("started by them: %s", got)
	}

	for who, own := range map[string]bool{"ana-1": true, "ben-1": false} {
		input, _ := json.Marshal(memory.CarrySource(chatOf(who, "dm"), map[string]any{"prompt": "harbour spare set"}))
		if _, err := tool.Store.CreateTask(store.Task{ID: delegationRowID("job-" + who), AgentID: tool.AgentID, Status: store.TaskDelegated,
			Title: "x", Goal: "harbour spare set", Progress: string(input)}); err != nil {
			t.Fatal(err)
		}
		if n := ResumeDelegations(*tool); n != 1 {
			t.Fatalf("%d resumed", n)
		}
		if got := wait(); strings.Contains(got, "Ana keeps") != own {
			t.Errorf("resumed for %s: %s", who, got)
		}
	}
}
