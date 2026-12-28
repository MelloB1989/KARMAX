package runtime

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
	"github.com/MelloB1989/karmax/pkg/loopkit"
)

// What a loop reads for one chat does not stay in the session it reads the next
// one's with.
func TestALoopsWarmSessionIsForOneChat(t *testing.T) {
	for scopes, want := range map[memory.Scoping]int{memory.ScopesOn: 3, memory.ScopesOff: 1, memory.ScopesShadow: 1, memory.ScopesCount: 1} {
		rt, _ := rightsRig(t, scopes)
		run := func(kind, chat string) {
			t.Helper()
			k := &loopKit{rt: rt, loopName: "watch", agentID: "a", mem: rt.memory.For("a", ""), trigger: loopkit.Trigger{Kind: loopkit.TriggerSchedule}}
			if chat != "" {
				k.trigger = loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: map[string]any{"event_kind": string(bus.EventCommsMessage),
					"channel_id": chat, "channel_type": "whatsapp", "karmax_channel_id": "main", "sender_id": "dana", "message_id": "m", "is_group": true}}
			}
			if _, err := k.warm(context.Background(), "loop-summarize/watch", kind, "sum it up"); err != nil {
				t.Fatal(err)
			}
		}
		run("agent", "")
		run("agent", "1@g.us")
		run("agent", "2@g.us")
		run("agent", "1@g.us")
		live := liveUnder(rt, "loop-summarize/watch")
		if len(live) != want || !slices.Contains(live, "loop-summarize/watch") {
			t.Errorf("%v: sessions %q, want %d with the loop's own", scopes, live, want)
		}
	}
}

// A model session that runs on Claude Code keeps its conversation there, so it
// is one for each chat too, and each is told its instructions.
func TestAModelSessionOnClaudeCodeIsForOneChat(t *testing.T) {
	for scopes, want := range map[memory.Scoping]int{memory.ScopesOn: 3, memory.ScopesOff: 1} {
		rt, heard := rightsRig(t, scopes)
		rt.wireClaudeCodeInference()
		t.Cleanup(func() { karmahelper.SetClaudeCodeRunner(nil); karmahelper.SetClaudeCodeKeys(nil) })
		sess := karmahelper.NewSession(karmahelper.SessionConfig{Kind: "main", SessionKey: "main/" + t.Name() + fmt.Sprint(scopes),
			Provider: karmahelper.ProviderClaudeCode, SystemPrompt: "BE KIND"}, nil)
		for _, ctx := range []context.Context{chatTurnOf("1@g.us", "m1"), operatorsTurn, chatTurnOf("2@g.us", "m2"), operatorsTurn} {
			if _, _, _, err := sess.Chat(ctx, "hello"); err != nil {
				t.Fatal(err)
			}
		}
		if live := liveUnder(rt, "api/main/"+t.Name()+fmt.Sprint(scopes)); len(live) != want {
			t.Errorf("%v: sessions %q, want %d", scopes, live, want)
		}
		if n := strings.Count(heard(), "BE KIND"); n != want {
			t.Errorf("%v: %d sessions were told their instructions, want %d", scopes, n, want)
		}
	}
}
