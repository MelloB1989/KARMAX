package builtin

import (
	"context"
	"strings"
	"testing"
	"time"
)

type mapWatch map[string]string

func (m mapWatch) KVGet(g, k string) (string, bool, error) { v, ok := m[g+"/"+k]; return v, ok, nil }

func (m mapWatch) KVSet(g, k, v string, _ time.Duration) error {
	m[g+"/"+k] = v
	return nil
}

// Under a wide hook, add and remove edit the watched list the sweeps read.
func TestTheWatchedListLivesInTheStoreUnderAWideHook(t *testing.T) {
	bin, calls := fakeWacli(t, wideHooks)
	store := mapWatch{}
	_ = saveWatch(store, []string{"120363000000000001@g.us"})
	tool := &WhatsAppMonitorTool{WacliPath: bin, WebhookURL: testHookURL, Secret: "s3cret", Watch: store}

	if _, err := tool.Execute(context.Background(), map[string]any{"action": "add", "chat": "15550100002@s.whatsapp.net"}); err != nil {
		t.Fatal(err)
	}
	if got := loadWatch(store); len(got) != 2 || got[1] != "15550100002@s.whatsapp.net" {
		t.Fatalf("watched = %v, want the group and the new chat", got)
	}
	_, _ = tool.Execute(context.Background(), map[string]any{"action": "remove", "chat": "120363000000000001@g.us"})
	if got := loadWatch(store); len(got) != 1 || got[0] != "15550100002@s.whatsapp.net" {
		t.Fatalf("watched = %v after remove", got)
	}
	if got := recorded(t, calls); strings.Contains(got, "webhooks") {
		t.Fatalf("the wide hook was touched:\n%s", got)
	}
}

// A selected hook rebuilt for a new chat keeps everything else it had.
func TestARebuiltHookKeepsItsSettings(t *testing.T) {
	bin, calls := fakeWacli(t, `{"webhooks":[{"id":35,"url":"`+testHookURL+`","scope":"selected_chats","chat_jids":["120363000000000001@g.us"],"secret":"s3cret",`+
		`"events":["incoming_message","outgoing_message","call.incoming","call.ended"],"message_types":["*"],"context_limit":12,"include_mentions":true}]}`)
	store := mapWatch{}
	tool := &WhatsAppMonitorTool{WacliPath: bin, WebhookURL: testHookURL, Secret: "s3cret", Watch: store}

	if _, err := tool.Execute(context.Background(), map[string]any{"action": "add", "chat": "15550100002@s.whatsapp.net"}); err != nil {
		t.Fatal(err)
	}
	got := recorded(t, calls)
	for _, want := range []string{"--events incoming_message,outgoing_message,call.incoming,call.ended", "--message-types *",
		"--context-limit 12", "--include-mentions", "--chat 120363000000000001@g.us", "--chat 15550100002@s.whatsapp.net"} {
		if !strings.Contains(got, want) {
			t.Errorf("the rebuilt hook lost %q:\n%s", want, got)
		}
	}
	if w := loadWatch(store); len(w) != 2 {
		t.Errorf("watched = %v, want the selected chats mirrored", w)
	}
}

func TestMonitoredIsTheHookAndTheWatchedListLessTheOperator(t *testing.T) {
	op := map[string]bool{NormalizeChatID("15550100001@s.whatsapp.net"): true}
	got := watchedChats([]string{"15550100001@s.whatsapp.net", "a@g.us"}, []string{"a@g.us", "15550100002@s.whatsapp.net"}, op)
	if strings.Join(got, ",") != "a@g.us,15550100002@s.whatsapp.net" {
		t.Errorf("monitored = %v", got)
	}
}
