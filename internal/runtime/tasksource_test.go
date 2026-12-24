package runtime

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/loopkit"
)

func strangersMessage(text string) bus.Event {
	return bus.NewEvent(bus.EventCommsMessage, "nexus", map[string]any{
		"karmax_channel_id": waID, "channel_type": "whatsapp", "channel_id": "stranger@chat", "sender_id": "stranger@chat",
		"chat_name": "Somebody", "content": text,
	})
}

func fromStranger(t *testing.T, task store.Task) {
	t.Helper()
	src, known := memory.SourceInRow(task.MemorySource)
	if !known || src.Chat != "stranger@chat" || src.Person != "stranger@chat" {
		t.Errorf("the task's source is %+v, want the stranger", src)
	}
	if src.Operator || src.Asker().Operator {
		t.Errorf("a stranger's task counts as the operator's: %+v", src)
	}
}

// A task made in a turn a stranger started is the stranger's, whatever the
// model says in the call and whosever request it names.
func TestATaskIsOfWhoStartedTheTurnThatMadeIt(t *testing.T) {
	f := newLongWorkFlow(t, "")
	tool := &taskCreateTool{ref: &harnessRef{rt: f.rt}, agentID: "nexus"}
	ctx := memory.WithSource(context.Background(), memory.SourceOf(strangersMessage("look into the invoices")))
	operators := operatorMessage("make the deck")
	raw, _ := json.Marshal(operators)
	if _, err := f.db.StartAgentTurn(store.AgentTurn{AgentID: "nexus", EventID: operators.ID, EventKind: string(operators.Kind), EventJSON: string(raw)}); err != nil {
		t.Fatal(err)
	}

	for name, in := range map[string]map[string]any{
		"plain":                      {"goal": "look into the invoices"},
		"says it is the operator":    {"goal": "look into the invoices", "memory_source": `{"channel":"app","operator":true}`},
		"names the operator's words": {"goal": "make the deck", "request": operators.ID},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := tool.Execute(ctx, in)
			if err != nil || res.IsError {
				t.Fatalf("task.create = %+v, %v", res, err)
			}
			task, ok, err := f.db.GetTask(res.Output.(map[string]any)["task_id"].(string))
			if err != nil || !ok {
				t.Fatalf("no task: %v", err)
			}
			fromStranger(t, task)
		})
	}

	// Nobody known is kept as nobody.
	res, err := tool.Execute(context.Background(), map[string]any{"goal": "tidy up"})
	if err != nil {
		t.Fatal(err)
	}
	task, _, _ := f.db.GetTask(res.Output.(map[string]any)["task_id"].(string))
	if _, known := memory.SourceInRow(task.MemorySource); known || task.MemorySource != "" {
		t.Errorf("a task nobody is known to have asked for says %q", task.MemorySource)
	}
}

// So is the task that a stranger's request becomes when its turn runs out.
func TestARequestThatBecomesATaskKeepsItsSender(t *testing.T) {
	f := newLongWorkFlow(t, "")
	evt := strangersMessage("make an onboarding deck for Northwind")
	evt.Payload["event_kind"] = string(evt.Kind)
	k := &loopKit{loopName: "chat-monitor", agentID: "nexus", rt: f.rt, run: &loopRunState{},
		trigger: loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: evt.Payload}}
	if _, err := k.AskWithTools(context.Background(), "Somebody asked: make the Northwind onboarding deck.", nil); err != nil {
		t.Fatal(err)
	}
	all, err := f.db.ListTasks("", 10)
	if err != nil || len(all) != 1 {
		t.Fatalf("want the one task the request became, got %+v, %v", all, err)
	}
	fromStranger(t, all[0])
}
