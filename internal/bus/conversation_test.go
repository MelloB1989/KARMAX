package bus

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestConversationRoundTripsThroughTheEventLog(t *testing.T) {
	evt := WithConversation(NewEvent(EventWebhookFired, "a", map[string]any{"x": 1}),
		Conversation{Channel: "GChat", ID: "me@example.com/spaces/AAA", Person: "bob@example.com"})
	c, ok := ConversationOf(evt)
	if !ok || c.Channel != "gchat" || c.ID != "me@example.com/spaces/AAA" || c.Person != "bob@example.com" {
		t.Fatalf("in process: %+v %v", c, ok)
	}
	raw, err := json.Marshal(evt)
	if err != nil {
		t.Fatal(err)
	}
	var back Event
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	c2, ok := ConversationOf(back)
	if !ok || c2 != c {
		t.Fatalf("after JSON: %+v %v, want %+v", c2, ok, c)
	}
	if c.Key() != c2.Key() || c.Key() != "conv:gchat:me@example.com/spaces/AAA" {
		t.Fatalf("key %q / %q", c.Key(), c2.Key())
	}
}

func TestAnEventWithoutAConversationHasNone(t *testing.T) {
	for _, evt := range []Event{
		NewEvent(EventScheduledJob, "a", map[string]any{"job_id": "j"}),
		{Kind: EventTimerFired},
		WithConversation(NewEvent(EventWebhookFired, "a", nil), Conversation{Channel: "gmail"}),
	} {
		if c, ok := ConversationOf(evt); ok {
			t.Fatalf("%s has a conversation: %+v", evt.Kind, c)
		}
	}
}

func TestConversationKeysAreStableDistinctAndPlain(t *testing.T) {
	long := strings.Repeat("x", 200)
	a := Conversation{Channel: "gmail", ID: long + "1"}.Key()
	b := Conversation{Channel: "gmail", ID: long + "2"}.Key()
	if a == b {
		t.Fatal("two long ids share a key")
	}
	if a != (Conversation{Channel: "gmail", ID: long + "1"}).Key() {
		t.Fatal("key is not stable")
	}
	if len(a) > 80 {
		t.Fatalf("long id not shortened: %d chars", len(a))
	}
	odd := Conversation{Channel: "whatsapp", ID: "wa main/1234 5678\n"}.Key()
	if strings.ContainsAny(odd, " \n") {
		t.Fatalf("key carries odd characters: %q", odd)
	}
	if odd == (Conversation{Channel: "whatsapp", ID: "wa main/1234_5678"}).Key() {
		t.Fatal("a sanitised id collides with a plain one")
	}
	if (Conversation{Channel: "x"}).Key() != "" {
		t.Fatal("an invalid conversation has a key")
	}
}
