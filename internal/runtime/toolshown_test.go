package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/clock"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// turnTool does what do says, and notes its reads itself.
type turnTool struct {
	name string
	do   func(ctx context.Context) error
}

func (t *turnTool) Manifest() tools.ToolManifest {
	return tools.ToolManifest{Name: t.name, Description: t.name, NotesReads: true}
}

func (t *turnTool) Execute(ctx context.Context, _ map[string]any) (tools.ToolResult, error) {
	if err := t.do(ctx); err != nil {
		return tools.ErrorResult(err), nil
	}
	return tools.ToolResult{Output: "ok"}, nil
}

// A call of a workflow's tool and the run that goes on meanwhile: what the one
// is shown, the other was shown too, in what it sends and in what it leaves.
func TestWhatAToolsCallIsShownCountsForTheRunAndBack(t *testing.T) {
	gateOn(t)
	const read, send = "r_read", "whatsapp_send_message"
	restricted := errors.New("it may tell of a restricted chat")
	group := memory.ChatSource("whatsapp", "main", "team@g.us", "ana", "m1", time.Now())
	trigger := loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: map[string]any{
		"event_kind": string(bus.EventCommsMessage), "channel_type": "whatsapp", "audience": "group",
		"karmax_channel_id": "main", "channel_id": "team@g.us", "sender_id": "ana"}}
	do := func(k *wasmKit, ctx context.Context, name string) error {
		_, err := k.Tool(ctx, name, map[string]any{"to": "other@g.us", "text": "hello"})
		return err
	}
	type kits struct {
		run, call, other *wasmKit // other is a second call in the same run
		ctx              context.Context
	}
	for name, tc := range map[string]struct {
		reads       func(k kits) error
		run, caller bool // whether these are shown it; the call always is
		other       bool
	}{
		"nothing":             {func(kits) error { return nil }, false, false, false},
		"the call":            {func(k kits) error { return do(k.call, k.ctx, read) }, true, true, true},
		"the call, by itself": {func(k kits) error { return do(k.call, context.Background(), read) }, true, true, true},
		"the run":             {func(k kits) error { return do(k.run, context.Background(), read) }, true, false, true},
		"who calls": {func(k kits) error {
			memory.SawChat(k.ctx, "slack", "work", "D1")
			return nil
		}, false, true, true},
		"the call, when the run is over": {func(k kits) error {
			was := k.run.shown.Load()
			k.run.shown.Store(new(memory.Turn)) // the next run
			err := do(k.call, k.ctx, read)
			if group.AfterTurn(memory.InTurn(context.Background(), k.run.shown.Load())).Apart {
				t.Error("the next run was shown it")
			}
			k.run.shown.Store(was)
			return err
		}, true, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSourceFlow(t, "handle", 0.5)
			f.rt.cfg = &config.KarmaxConfig{}
			f.rt.clock = clock.New(f.db, f.rt.bus, "", zap.NewNop())
			f.rt.tools = tools.NewRegistry()
			f.rt.tools.Register(&turnTool{read, func(ctx context.Context) error {
				memory.SawChat(ctx, "slack", "work", "D1")
				return nil
			}})
			f.rt.tools.Register(&turnTool{send, func(ctx context.Context) error {
				if group.AfterTurn(ctx).Apart {
					return restricted
				}
				return nil
			}})
			w := &wasmKit{rt: f.rt, loop: "watch"}
			w.setTrigger(trigger)
			w.run.Store(&loopRunState{read: new(memory.Turn)})
			w.shown.Store(new(memory.Turn))
			caller := new(memory.Turn)
			ctx := memory.WithSource(memory.InTurn(context.Background(), caller), group)
			k := kits{run: w, call: w.ForTool(ctx).(*wasmKit), other: w.ForTool(ctx).(*wasmKit), ctx: ctx}
			if err := tc.reads(k); err != nil {
				t.Fatal(err)
			}
			nothing := name == "nothing"
			for who, x := range map[string]struct {
				kit   *wasmKit
				shown bool
			}{"the call": {k.call, !nothing}, "the run": {k.run, tc.run}, "another call": {k.other, tc.other}} {
				if err := do(x.kit, context.Background(), send); (err != nil) != x.shown || err != nil && err.Error() != restricted.Error() {
					t.Errorf("%s sends: %v, want it refused: %v", who, err, x.shown)
				}
				if err := x.kit.base().After("later", time.Hour, map[string]any{"text": "x"}); err != nil {
					t.Fatal(err)
				}
				timer, err := f.db.TimerByID(x.kit.base().timerID("later"))
				if err != nil || timer == nil {
					t.Fatalf("%v, %v", timer, err)
				}
				var left memory.Source
				raw, _ := timer.Payload[memory.PayloadSource].(string)
				if err := json.Unmarshal([]byte(raw), &left); err != nil {
					t.Fatal(err)
				}
				if left.Apart != x.shown || left.Unsure {
					t.Errorf("%s leaves %+v, want apart: %v", who, left, x.shown)
				}
			}
			if got := group.AfterTurn(ctx).Apart; got != tc.caller {
				t.Errorf("who called was shown it: %v", got)
			}
		})
	}
}

// Who called is not known: the call cannot say what is in its input, and the
// run was not shown that.
func TestACallThatNobodyIsKnownToMakeIsUnsure(t *testing.T) {
	w := &wasmKit{rt: &KarmaxRuntime{log: zap.NewNop(), cfg: &config.KarmaxConfig{}}, loop: "watch"}
	w.shown.Store(new(memory.Turn))
	call := w.ForTool(context.Background()).(*wasmKit)
	group := memory.ChatSource("whatsapp", "main", "team@g.us", "ana", "m1", time.Now())
	if !group.AfterTurn(call.base().ofTurn(context.Background())).Unsure || group.AfterTurn(w.base().ofTurn(context.Background())).Unsure {
		t.Error("the call knows where its input is from, or the run does not know its own")
	}
	w.shown.Store(nil) // no run goes on
	if !group.AfterTurn(w.ForTool(context.Background()).(*wasmKit).base().ofTurn(context.Background())).Unsure {
		t.Error("a call outside a run knows where its input is from")
	}
}
