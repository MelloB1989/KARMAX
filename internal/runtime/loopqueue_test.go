package runtime

import (
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

func event(chat, body string) loopkit.Trigger {
	return loopkit.Trigger{
		Kind:    loopkit.TriggerEvent,
		Payload: map[string]any{"channel_id": chat, "content": body},
	}
}

// The failure this queue was written for: a message the operator had tagged
// the assistant in arrived while a pass was running and was thrown away.
func TestAQueuedEventIsNotLost(t *testing.T) {
	p := newPendingTriggers()
	if !p.add("wa-monitor", queuedRun{Trigger: event("group@g.us", "@karmax find my cab costs")}) {
		t.Fatal("the event was refused")
	}
	got := p.take("wa-monitor")
	if len(got) != 1 {
		t.Fatalf("took %d events, want 1", len(got))
	}
	if got[0].Payload["content"] != "@karmax find my cab costs" {
		t.Errorf("the wrong event came back: %v", got[0].Payload)
	}
}

// Two messages in one chat must not become two replies — that is what the
// lease was protecting, and the queue has to keep protecting it.
func TestSameChatCoalescesToTheLatest(t *testing.T) {
	p := newPendingTriggers()
	p.add("wa-monitor", queuedRun{Trigger: event("group@g.us", "first")})
	p.add("wa-monitor", queuedRun{Trigger: event("group@g.us", "second")})
	p.add("wa-monitor", queuedRun{Trigger: event("group@g.us", "third")})

	got := p.take("wa-monitor")
	if len(got) != 1 {
		t.Fatalf("took %d events, want them coalesced into 1", len(got))
	}
	if got[0].Payload["content"] != "third" {
		t.Errorf("content = %v, want the latest message", got[0].Payload["content"])
	}
}

// A message that tags the assistant must still be there after the group chats on.
func TestAMentionIsNotReplacedByLaterChatter(t *testing.T) {
	p := newPendingTriggers()
	tagged := event("group@g.us", "@ava where's the brief?")
	tagged.Payload["mentions_me"], tagged.Payload["sender_id"] = true, "15550100003"
	p.add("wa-monitor", queuedRun{Trigger: tagged})
	p.add("wa-monitor", queuedRun{Trigger: event("group@g.us", "lunch?")})
	p.add("wa-monitor", queuedRun{Trigger: event("group@g.us", "yes")})

	got := p.take("wa-monitor")
	if len(got) != 2 || got[0].Payload["content"] != "@ava where's the brief?" || got[1].Payload["content"] != "yes" {
		t.Fatalf("took %v, want the mention and the latest chatter", got)
	}
}

// Different chats have no ordering relationship and must all survive.
func TestDifferentChatsAllSurvive(t *testing.T) {
	p := newPendingTriggers()
	p.add("wa-monitor", queuedRun{Trigger: event("a@g.us", "one")})
	p.add("wa-monitor", queuedRun{Trigger: event("b@s.whatsapp.net", "two")})
	p.add("wa-monitor", queuedRun{Trigger: event("c@g.us", "three")})

	got := p.take("wa-monitor")
	if len(got) != 3 {
		t.Fatalf("took %d events, want 3", len(got))
	}
	// Oldest conversation first, so a busy chat cannot starve a quiet one.
	if got[0].Payload["channel_id"] != "a@g.us" {
		t.Errorf("first out was %v, want the longest-waiting chat", got[0].Payload["channel_id"])
	}
}

// A later message in an already-queued chat must not re-order that chat behind
// chats queued after it.
func TestCoalescingKeepsTheOriginalPlace(t *testing.T) {
	p := newPendingTriggers()
	p.add("wa-monitor", queuedRun{Trigger: event("a@g.us", "one")})
	p.add("wa-monitor", queuedRun{Trigger: event("b@g.us", "two")})
	p.add("wa-monitor", queuedRun{Trigger: event("a@g.us", "one-again")})

	got := p.take("wa-monitor")
	if len(got) != 2 {
		t.Fatalf("took %d events, want 2", len(got))
	}
	if got[0].Payload["channel_id"] != "a@g.us" || got[0].Payload["content"] != "one-again" {
		t.Errorf("first out = %v, want a@g.us carrying the newer message", got[0].Payload)
	}
}

func TestTakeEmptiesTheQueue(t *testing.T) {
	p := newPendingTriggers()
	p.add("wa-monitor", queuedRun{Trigger: event("a@g.us", "one")})
	p.take("wa-monitor")
	if got := p.take("wa-monitor"); len(got) != 0 {
		t.Errorf("took %d events from a drained queue", len(got))
	}
	if p.waiting("wa-monitor") != 0 {
		t.Error("the queue should report empty")
	}
}

// Unbounded growth here would be a way to run the daemon out of memory.
func TestQueueIsBounded(t *testing.T) {
	p := newPendingTriggers()
	for i := 0; i < maxPendingPerLoop; i++ {
		if !p.add("wa-monitor", queuedRun{Trigger: event(string(rune('a'+i%26))+string(rune('a'+i/26))+"@g.us", "x")}) {
			t.Fatalf("event %d was refused below the limit", i)
		}
	}
	if p.add("wa-monitor", queuedRun{Trigger: event("overflow@g.us", "x")}) {
		t.Error("the queue accepted an event past its limit")
	}
	// A chat already queued is still accepted at the limit, because it
	// replaces rather than grows.
	if !p.add("wa-monitor", queuedRun{Trigger: event("aa@g.us", "replacement")}) {
		t.Error("an already-queued chat should still coalesce at the limit")
	}
}

func TestLoopsDoNotShareAQueue(t *testing.T) {
	p := newPendingTriggers()
	p.add("wa-monitor", queuedRun{Trigger: event("a@g.us", "one")})
	p.add("gchat-watch", queuedRun{Trigger: event("a@g.us", "two")})

	if got := p.take("wa-monitor"); len(got) != 1 || got[0].Payload["content"] != "one" {
		t.Errorf("wa-monitor got %v", got)
	}
	if got := p.take("gchat-watch"); len(got) != 1 || got[0].Payload["content"] != "two" {
		t.Errorf("gchat-watch got %v", got)
	}
}

func TestConversationKeys(t *testing.T) {
	for name, tc := range map[string]struct {
		trigger loopkit.Trigger
		want    string
	}{
		"channel_id":      {loopkit.Trigger{Payload: map[string]any{"channel_id": "x@g.us"}}, "channel_id:x@g.us"},
		"chat_id":         {loopkit.Trigger{Payload: map[string]any{"chat_id": "y"}}, "chat_id:y"},
		"no conversation": {loopkit.Trigger{Kind: "event", Payload: map[string]any{"event_id": "ev-1"}}, "event:ev-1"},
		"empty id":        {loopkit.Trigger{Kind: "event", Payload: map[string]any{"channel_id": "", "event_id": "ev-2"}}, "event:ev-2"},
		"its own conversation": {sourceEvent("ev-3", "gchat", "me@example.com/spaces/A", nil),
			"conv:gchat:me@example.com/spaces/A|gchat:me@example.com"},
		"a mention inside data": {sourceEvent("ev-4", "gchat", "me@example.com/spaces/A", map[string]any{"mentions_me": true, "sender": "users/7"}),
			"conv:gchat:me@example.com/spaces/A|gchat:me@example.com|to-me:users/7"},
		"mention": {loopkit.Trigger{Payload: map[string]any{"channel_id": "x@g.us", "mentions_me": true, "sender_id": "15550100003"}},
			"channel_id:x@g.us|to-me:15550100003"},
		"quote": {loopkit.Trigger{Payload: map[string]any{"channel_id": "x@g.us", "quoted_is_from_me": true, "sender_id": "15550100004"}},
			"channel_id:x@g.us|to-me:15550100004"},
	} {
		if got := conversationOf(tc.trigger); got != tc.want {
			t.Errorf("%s: key = %q, want %q", name, got, tc.want)
		}
	}
}

// The backstop. On 27 Sep the agent router refused every replayed event as too
// old while wa-monitor, reading the same events, answered them.
func TestLoopsRefuseWhatTheRouterRefuses(t *testing.T) {
	rt := &KarmaxRuntime{log: zap.NewNop()}
	old := bus.Event{Kind: bus.EventCommsMessage, Timestamp: time.Now().Add(-2270 * time.Hour)}
	if !rt.tooStaleForLoops(old) {
		t.Fatal("a three-month-old message reached the loops")
	}
	if _, routerStale := staleEvent(old); !routerStale {
		t.Fatal("the router and the loops disagree about the same event")
	}
	fresh := bus.Event{Kind: bus.EventCommsMessage, Timestamp: time.Now().Add(-time.Minute)}
	if rt.tooStaleForLoops(fresh) {
		t.Fatal("a one-minute-old message was refused")
	}
}

// A message that waits behind long runs is judged again when it drains.
func TestAQueuedMessageThatWentStaleIsNotRun(t *testing.T) {
	stale := event("a@g.us", "old")
	stale.Payload["event_kind"] = string(bus.EventCommsMessage)
	stale.Payload[payloadEventAt] = time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	if !queuedTooLong(stale) {
		t.Error("an hour-old message would still be answered after draining")
	}

	fresh := event("a@g.us", "new")
	fresh.Payload["event_kind"] = string(bus.EventCommsMessage)
	fresh.Payload[payloadEventAt] = time.Now().Add(-30 * time.Second).UTC().Format(time.RFC3339Nano)
	if queuedTooLong(fresh) {
		t.Error("a thirty-second-old message was dropped from the queue")
	}

	// No recorded time is not evidence of age.
	if queuedTooLong(event("a@g.us", "untimed")) {
		t.Error("an untimed trigger was treated as stale")
	}
}

// sourceEvent is a trigger as internal/sources publishes it: its fields under
// data, and its conversation (none when conv is empty) at the top level.
func sourceEvent(id, source, conv string, data map[string]any) loopkit.Trigger {
	p := map[string]any{"event_id": id, "source": source, "account": "me@example.com", "key": id, "data": data}
	if conv != "" {
		p["conversation"] = map[string]any{"channel": source, "id": conv}
	}
	return loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: p}
}

func queuedIDs(ts []queuedRun) string {
	var ids []string
	for _, t := range ts {
		id, _ := t.Payload["event_id"].(string)
		ids = append(ids, id)
	}
	return strings.Join(ids, ",")
}

func TestSourceEventsCoalescePerConversation(t *testing.T) {
	const a, b = "me@example.com/spaces/A", "me@example.com/spaces/B"
	mention := map[string]any{"mentions_me": true, "sender": "users/7"}
	otherAccount := sourceEvent("2", "github", "contoso/app#1", nil)
	otherAccount.Payload["account"] = "other@example.com"
	for name, tc := range map[string]struct {
		in   []loopkit.Trigger
		want string
	}{
		"different spaces both wait": {[]loopkit.Trigger{sourceEvent("1", "gchat", a, nil), sourceEvent("2", "gchat", b, nil)}, "1,2"},
		"one space, the latest wins": {[]loopkit.Trigger{sourceEvent("1", "gchat", a, nil), sourceEvent("2", "gchat", a, nil)}, "2"},
		"a mention outlives chatter": {[]loopkit.Trigger{sourceEvent("1", "gchat", a, mention), sourceEvent("2", "gchat", a, nil)}, "1,2"},
		"slack's mention field too": {[]loopkit.Trigger{sourceEvent("1", "slack", "w/C1", map[string]any{"mentioned": true, "user": "U1"}),
			sourceEvent("2", "slack", "w/C1", map[string]any{"mentioned": false, "user": "U2"})}, "1,2"},
		"accounts stay apart":           {[]loopkit.Trigger{sourceEvent("1", "github", "contoso/app#1", nil), otherAccount}, "1,2"},
		"no conversation, no replacing": {[]loopkit.Trigger{sourceEvent("1", "host", "", nil), sourceEvent("2", "host", "", nil)}, "1,2"},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPendingTriggers()
			for _, trig := range tc.in {
				p.add("chat", queuedRun{Trigger: trig})
			}
			if got := queuedIDs(p.take("chat")); got != tc.want {
				t.Errorf("queued %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTriggersWithNothingToNameThemNeverCoalesce(t *testing.T) {
	p := newPendingTriggers()
	p.add("chat", queuedRun{Trigger: loopkit.Trigger{Kind: loopkit.TriggerEvent}})
	p.add("chat", queuedRun{Trigger: loopkit.Trigger{Kind: loopkit.TriggerEvent}})
	if got := p.take("chat"); len(got) != 2 {
		t.Errorf("%d triggers left of 2", len(got))
	}
}
