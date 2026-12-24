package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"go.uber.org/zap"
)

// A task an agent starts looks where the agent does.
func TestAnAgentsTasksKnowWhoseMemoryIsWhose(t *testing.T) {
	a := recallAgent(t)
	a.bus = bus.NewLog(a.store, store.DefaultWorkspace, zap.NewNop())
	got := a.bindAgentTools([]tools.Tool{&builtin.ClaudeCodeTool{}})
	if cc, ok := got[0].(*builtin.ClaudeCodeTool); !ok || cc.Scopes != a.scopes || cc.MemoryMgr != a.memory {
		t.Errorf("%+v", got[0])
	}
}

// Once memory goes by who asks, a turn that answers one person alone is told
// what is in their own memory too, whichever way it looks; a turn others will
// read is not. The asker is known from the message, before the turn begins.
func TestATurnRecallsItsAskersOwnMemory(t *testing.T) {
	for name, c := range map[string]struct {
		audience   string
		unverified bool
		own        bool
	}{
		"a direct chat":      {"dm", false, true},
		"a group":            {"group", false, false},
		"an unknown chat":    {"", false, false},
		"an unproven sender": {"dm", true, false},
	} {
		a := recallAgent(t)
		t.Setenv("KARMAX_MEMORY_FACTS", "1")
		evt := recallMessage(c.audience, c.unverified)
		ctx := memory.WithSource(context.Background(), a.memorySource(evt))
		reads := map[string]string{"what is put in the prompt": a.buildRelatedMemoryContext(ctx, evt)}
		res, err := a.buildMemoryRetrieveTool().Execute(ctx, map[string]any{"query": "harbour review"})
		if err != nil || res.IsError {
			t.Fatal(err, res.Error)
		}
		reads["memory.retrieve"], _ = res.Output.(map[string]any)["results"].(string)
		for how, got := range reads {
			if strings.Contains(got, "Ana's desk") != c.own || !strings.Contains(got, "on Friday") {
				t.Errorf("%s, %s: %s", name, how, got)
			}
		}
	}
}
