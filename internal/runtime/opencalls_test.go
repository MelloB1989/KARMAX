package runtime

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/clock"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// A call of a workflow's tool reads a note that is open to one company; the run
// then writes a note of its own and leaves a timer, for a group of acme.
func TestWhatACallReadOfAnotherCompanyIsInWhatTheRunWritesDown(t *testing.T) {
	gateOn(t)
	t.Setenv("KARMAX_WORK", "on")
	const read = "r_read"
	bg := context.Background()
	group := memory.ChatSource("whatsapp", "main", "team@g.us", "ana", "m1", time.Now())
	for company, x := range map[string]struct{ note, timer bool }{
		"":       {false, false}, // nothing is read
		"acme":   {false, true},  // a timer is not looked up: it stays on the safe side
		"globex": {true, true},
	} {
		t.Run("open to "+company, func(t *testing.T) {
			f := newSourceFlow(t, "handle", 0.5)
			f.rt.cfg = &config.KarmaxConfig{}
			f.rt.clock = clock.New(f.db, f.rt.bus, "", zap.NewNop())
			if _, err := work.New(f.db, work.Options{Mode: work.On}).SetMapping(bg, work.ChatKey(group.Conversation), "acme"); err != nil {
				t.Fatal(err)
			}
			if company != "" {
				scopes := memory.NewScopes(f.rt.memory, f.db, "nexus", "nexus", zap.NewNop())
				if err := scopes.UseShared(map[string]string{company: "open-shared"}); err != nil {
					t.Fatal(err)
				}
				if _, err := scopes.Put(bg, memory.MemoryEntry{Role: "system", Content: "Merlin deploys on Friday.", Category: "project", Source: memory.Internal("open")},
					memory.For{Shared: company}, memory.Trail{ID: "open:" + company + ":x", By: "person:op"}); err != nil {
					t.Fatal(err)
				}
			}
			f.rt.tools = tools.NewRegistry()
			f.rt.tools.Register(&turnTool{read, func(ctx context.Context) error {
				if company == "" {
					return nil
				}
				got, err := f.rt.memory.For("nexus", "open-shared").As(memory.TheOperator).Search(ctx, memory.Query{Text: "Merlin", TopK: 1})
				if err == nil && len(got) != 1 {
					t.Errorf("read %d notes", len(got))
				}
				return err
			}})
			f.rt.tools.Register(&builtin.MemoryIngestTool{Store: f.db, MemoryMgr: f.mem, AgentID: "nexus"})

			w := &wasmKit{rt: f.rt, loop: "watch"}
			w.setTrigger(loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: map[string]any{
				"event_kind": string(bus.EventCommsMessage), "channel_type": "whatsapp", "audience": "group",
				"karmax_channel_id": "main", "channel_id": "team@g.us", "sender_id": "ana"}})
			w.run.Store(&loopRunState{read: new(memory.Turn)})
			w.shown.Store(new(memory.Turn))
			caller := memory.WithSource(memory.InTurn(bg, new(memory.Turn)), group)
			if _, err := w.ForTool(caller).(*wasmKit).Tool(caller, read, map[string]any{}); err != nil {
				t.Fatal(err)
			}

			own := memory.WithSource(bg, w.base().source()) // a tool that is called without it files a note of nobody's
			if _, err := w.Tool(own, "memory.ingest", map[string]any{"content": "The heron ships on Monday.", "category": "project"}); err != nil {
				t.Fatal(err)
			}
			got, err := f.mem.As(memory.TheOperator).Search(bg, memory.Query{Text: "heron", TopK: 1})
			if err != nil || len(got) != 1 {
				t.Fatalf("%v, %v", got, err)
			}
			if s := f.mem.SourceOfFacts([]string{got[0].Entry.ID}); s.Apart || s.Unsure != x.note {
				t.Errorf("the note: apart %v, unsure %v, want unsure: %v", s.Apart, s.Unsure, x.note)
			}

			if err := w.base().After("later", time.Hour, map[string]any{"text": "x"}); err != nil {
				t.Fatal(err)
			}
			timer, err := f.db.TimerByID(w.base().timerID("later"))
			if err != nil || timer == nil {
				t.Fatalf("%v, %v", timer, err)
			}
			var left memory.Source
			raw, _ := timer.Payload[memory.PayloadSource].(string)
			if err := json.Unmarshal([]byte(raw), &left); err != nil {
				t.Fatal(err)
			}
			if left.Apart || left.Unsure != x.timer {
				t.Errorf("the timer: apart %v, unsure %v, want unsure: %v", left.Apart, left.Unsure, x.timer)
			}
		})
	}
}
