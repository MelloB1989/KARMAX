package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// A run started from outside asks as whoever started it: were it the
// operator's, a web form could have a loop read out the operator's memory, or
// replace what is in it.
func TestALoopAsksAsWhoeverStartedIt(t *testing.T) {
	t.Setenv("WHATSAPP_OPERATOR_CHATS", "15550100001@s.whatsapp.net")
	message := func(chat string) map[string]any {
		return map[string]any{"event_kind": string(bus.EventCommsMessage), "channel_type": "whatsapp",
			"karmax_channel_id": "main", "channel_id": chat, "sender_is_operator": true}
	}
	account := bus.WithConversation(bus.Event{Payload: map[string]any{
		"event_kind": string(bus.EventWebhookFired), "source": "gchat", "account": "rowan@example.test"}},
		bus.Conversation{Channel: "gchat", ID: "rowan@example.test/spaces/one"}).Payload
	unverified := message("15550100001@s.whatsapp.net")
	unverified["sender_unverified"] = true
	for name, c := range map[string]struct {
		trigger  loopkit.Trigger
		operator bool
		chat     string
	}{
		"a schedule":           {loopkit.Trigger{Kind: loopkit.TriggerSchedule}, true, ""},
		"by hand":              {loopkit.Trigger{Kind: loopkit.TriggerManual}, true, ""},
		"the operator's chat":  {loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: message("15550100001@s.whatsapp.net")}, true, "whatsapp"},
		"a chat":               {loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: message("team@g.us")}, false, "whatsapp"},
		"a Google Chat":        {loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: account}, false, "gchat"},
		"an account's event":   {loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: map[string]any{"event_kind": string(bus.EventWebhookFired), "source": "github"}}, false, ""},
		"a web form":           {loopkit.Trigger{Kind: loopkit.TriggerWebhook, Payload: map[string]any{"route": "form"}}, false, ""},
		"a form naming a chat": {loopkit.Trigger{Kind: loopkit.TriggerWebhook, Payload: map[string]any{"route": "form", "channel_id": "15550100001@s.whatsapp.net"}}, false, ""},
		"a timer":              {loopkit.Trigger{Kind: loopkit.TriggerTimer}, false, ""},
		"its own timer":        {loopkit.Trigger{Kind: loopkit.TriggerTimer, Payload: memory.CarrySource(memory.WithSource(context.Background(), memory.Internal("watch")), nil)}, true, ""},
		"an unverified sender": {loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: unverified}, false, "whatsapp"},
		"a retry":              {loopkit.Trigger{Kind: "retry"}, false, ""},
	} {
		k := &loopKit{loopName: "watch", trigger: c.trigger}
		s := k.source()
		who := s.Asker()
		if who.Operator != c.operator || (who.Conversation != "") != (c.chat != "") || c.chat != "" && s.Channel != c.chat {
			t.Errorf("%s: %+v", name, s)
		}
		if !c.operator && c.chat == "" && s.Audience != memory.AudienceOperator {
			t.Errorf("%s: what it teaches is for %q", name, s.Audience)
		}
	}
}

// The session a loop hands work to is told what the loop's own run may be
// told: a direct chat's run also what its person told KARMAX themselves.
func TestALoopsTaskAsksAsTheLoop(t *testing.T) {
	bin, log := t.TempDir(), filepath.Join(t.TempDir(), "args")
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > "+log+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	k := newHarnessWithTestKit(t)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", t.TempDir())
	k.rt.memory = memory.NewFactory(t.TempDir(), k.rt.store, zap.NewNop())
	t.Cleanup(k.rt.memory.StopAll)
	k.rt.memory.UseScopes(memory.ScopesOn)
	sc := k.rt.memoryScopes(k.agentID)
	k.mem = sc.Global()
	if err := k.rt.store.MapMember(store.Member{ExternalKind: "slack", ExternalID: "ana-1", Member: "ana"}); err != nil {
		t.Fatal(err)
	}
	if err := sc.ForMember("ana").Write(memory.MemoryEntry{Content: "Ana keeps the harbour spare set", Source: memory.ChatSource("slack", "main", "ana-1", "ana-1", "", time.Time{})}); err != nil {
		t.Fatal(err)
	}
	for audience, own := range map[string]bool{"dm": true, "group": false} {
		k.trigger = loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: map[string]any{"event_kind": string(bus.EventCommsMessage),
			"channel_type": "slack", "channel_id": "ana-1", "sender_id": "ana-1", "audience": audience}}
		if _, err := k.HarnessWith(context.Background(), loopkit.HarnessSpec{Prompt: "harbour spare set", Ephemeral: true}); err != nil {
			t.Fatal(err)
		}
		args, err := os.ReadFile(log)
		if err != nil || strings.Contains(string(args), "Ana keeps") != own {
			t.Errorf("%s: %v %s", audience, err, args)
		}
	}
}
