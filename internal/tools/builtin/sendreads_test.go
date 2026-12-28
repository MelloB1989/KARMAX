package builtin

import (
	"context"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"go.uber.org/zap"
)

// A tool that gives back nothing of anybody's says so, or a group's turn that
// only sent something would no longer know where its own notes are from.
func TestAToolThatOnlySendsReadsNothing(t *testing.T) {
	for _, tool := range []tools.Tool{&WhatsAppSendMediaTool{}, &ReminderAddTool{}, &SchedulerTool{}, &CapabilitiesTool{}} {
		if m := tool.Manifest(); !m.NotesReads {
			t.Errorf("%s counts as a read of something unknown", m.Name)
		}
	}
}

// The list of capabilities quotes the tasks of sub-agents and the errors of
// loops, which may be of any chat.
func TestCapabilitiesNoteWhatTheyQuote(t *testing.T) {
	db, err := store.New(t.TempDir()+"/t.db", zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.StartSubagentRun(store.SubagentRun{ID: "r1", ParentID: "busy", Task: "tell Bo about the raise"}); err != nil {
		t.Fatal(err)
	}
	loops := func(e string) LoopLister { return func() []LoopInfo { return []LoopInfo{{Name: "watch", LastErr: e}} } }
	group := memory.ChatSource("whatsapp", "", "1@g.us", "u", "m", time.Now())
	for name, c := range map[string]struct {
		tool   *CapabilitiesTool
		unsure bool
	}{
		"names alone":        {&CapabilitiesTool{Store: db, AgentID: "idle", Loops: loops("")}, false},
		"a sub-agent's task": {&CapabilitiesTool{Store: db, AgentID: "busy"}, true},
		"a loop's error":     {&CapabilitiesTool{Store: db, AgentID: "idle", Loops: loops("no chat Bo")}, true},
	} {
		ctx := memory.InTurn(memory.WithSource(context.Background(), group), new(memory.Turn))
		if res, err := tools.Run(ctx, c.tool, nil); err != nil || res.IsError {
			t.Fatal(res, err)
		}
		if s := group.AfterTurn(ctx); s.Unsure != c.unsure {
			t.Errorf("%s: %+v", name, s)
		}
	}
}
