package agent

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"go.uber.org/zap"
)

// Only the operator's own chat makes a turn theirs: what they write in a chat
// others read is answered there.
func TestATurnIsTheOperatorsOnlyInTheirOwnChat(t *testing.T) {
	a := &Agent{}
	a.SetOperatorChats([]string{"15550100001"})
	msg := func(chat string) bus.Event {
		return bus.Event{Kind: bus.EventCommsMessage, Payload: map[string]any{
			"channel_type": "whatsapp", "karmax_channel_id": "main", "channel_id": chat, "sender_is_operator": true}}
	}
	if !a.memorySource(msg("15550100001@s.whatsapp.net")).Asker().Operator {
		t.Error("their own chat")
	}
	if a.memorySource(msg("team@g.us")).Asker().Operator {
		t.Error("a chat with others in it")
	}
	if a.memorySource(bus.Event{Kind: bus.EventWebhookFired, Payload: map[string]any{"channel_id": "15550100001"}}).Asker().Operator {
		t.Error("an event that only names their chat")
	}
	unproven := msg("15550100001@s.whatsapp.net")
	unproven.Payload[comms.PayloadSenderUnverified] = true
	if a.memorySource(unproven).Asker().Operator {
		t.Error("a sender nobody proved")
	}
}

// Every way an agent's turn reads memory tells it what its asker may be told.
func TestATurnsToolsTellOnlyItsAsker(t *testing.T) {
	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	f := memory.NewFactory(t.TempDir(), db, zap.NewNop())
	t.Cleanup(f.StopAll)
	f.UseScopes(memory.ScopesOn)
	m := f.For("a", "a")
	chat := memory.ChatSource("whatsapp", "main", "team@g.us", "", "", time.Now())
	for text, src := range map[string]memory.Source{
		"The harbour review is private.":   memory.Internal("me"),
		"The harbour review is on Friday.": chat,
	} {
		if err := m.Write(memory.MemoryEntry{Content: text, Tags: []string{"harbour"}, Category: "context", Source: src}); err != nil {
			t.Fatal(err)
		}
	}
	a := &Agent{memory: m, log: zap.NewNop()}
	message := bus.Event{Kind: bus.EventCommsMessage, Payload: map[string]any{"content": "harbour review"}}
	reads := map[string]func(context.Context) string{
		"what is put in the prompt": func(ctx context.Context) string { return a.buildRelatedMemoryContext(ctx, message) },
	}
	for name, tool := range map[string]tools.Tool{
		"memory.retrieve": a.buildMemoryRetrieveTool(a.memoryModel),
		"mem_search":      &memSearchTool{mem: m},
		"mem_recent":      &memRecentTool{mem: m},
	} {
		reads[name] = func(ctx context.Context) string {
			res, err := tool.Execute(ctx, map[string]any{"query": "harbour review"})
			if err != nil || res.IsError {
				t.Fatalf("%s: %v, %s", name, err, res.Error)
			}
			return fmt.Sprint(res.Output)
		}
	}
	for name, read := range reads {
		for who, c := range map[string]struct {
			ctx             context.Context
			private, friday bool
		}{
			"nobody":       {context.Background(), false, false},
			"the chat":     {memory.WithSource(context.Background(), chat), false, true},
			"the operator": {memory.WithSource(context.Background(), memory.Internal("app")), true, true},
		} {
			got := read(c.ctx)
			if strings.Contains(got, "private") != c.private || strings.Contains(got, "Friday") != c.friday {
				t.Errorf("%s tells %s %q", name, who, got)
			}
		}
	}
}

// A channel that vouches for nobody can be told it speaks for the operator.
func TestAnUnverifiedSenderIsNotTheOperator(t *testing.T) {
	a := &Agent{}
	a.SetOperatorChats([]string{"15550100001"})
	evt := bus.Event{Kind: bus.EventCommsMessage, Payload: map[string]any{
		"channel_type": "webhook", "channel_id": "15550100001", "sender_unverified": true}}
	if a.memorySource(evt).Asker().Operator {
		t.Error("taken for the operator")
	}
}

// Who set a job is for code: the turn asks as them and is not shown it.
func TestAJobsTurnAsksAsWhoeverSetItAndIsNotShownThat(t *testing.T) {
	a := &Agent{}
	ctx := memory.WithSource(context.Background(), memory.Internal("app"))
	for _, evt := range []bus.Event{
		{Kind: bus.EventScheduledJob, Payload: map[string]any{"job_id": "once:a:b", "payload": memory.CarrySource(ctx, map[string]any{"task": "look"})}},
		{Kind: bus.EventTimerFired, Payload: memory.CarrySource(ctx, map[string]any{"task": "look"})},
	} {
		if !a.memorySource(evt).Asker().Operator {
			t.Errorf("%s: not the operator's", evt.Kind)
		}
		shown := fmt.Sprint(withoutRequestHeaders(evt.Payload))
		if strings.Contains(shown, memory.PayloadSource) || !strings.Contains(shown, "look") {
			t.Errorf("%s: shown %s", evt.Kind, shown)
		}
		if a.memorySource(evt); !strings.Contains(fmt.Sprint(evt.Payload), memory.PayloadSource) {
			t.Errorf("%s: the event was changed", evt.Kind)
		}
	}
}
