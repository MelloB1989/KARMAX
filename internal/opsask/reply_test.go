package opsask

import (
	"reflect"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/config"
)

func TestParseReply(t *testing.T) {
	tests := []struct {
		text string
		want reply
		ok   bool
	}{
		{"approve A7K2", reply{code: "A7K2", verb: "approve"}, true},
		{"deny a7k2 not tonight, too risky", reply{code: "A7K2", verb: "deny", reason: "not tonight, too risky"}, true},
		{"A7K2 yes", reply{code: "A7K2", verb: "yes"}, true},
		{"A7K2: no — wrong branch", reply{code: "A7K2", verb: "no", reason: "wrong branch"}, true},
		{"*approve* A7K2.", reply{code: "A7K2", verb: "approve"}, true},
		{"yes", reply{verb: "yes"}, true},
		{"no, wait for CI", reply{verb: "no", reason: "wait for CI"}, true},
		{"   ", reply{}, false},
		{"", reply{}, false},
		{"A7K2", reply{}, false},
	}
	for _, tt := range tests {
		got, ok := parseReply(tt.text)
		if ok != tt.ok || got != tt.want {
			t.Errorf("parseReply(%q) = %+v, %v; want %+v, %v", tt.text, got, ok, tt.want, tt.ok)
		}
	}
}

func TestMatchOption(t *testing.T) {
	custom := []string{"ship", "hold", "approve"}
	tests := []struct {
		options []string
		word    string
		want    string
		ok      bool
	}{
		{DefaultOptions, "approve", "approve", true},
		{DefaultOptions, "YES", "approve", true},
		{DefaultOptions, "lgtm!", "approve", true},
		{DefaultOptions, "👍", "approve", true},
		{DefaultOptions, "nope", "deny", true},
		{DefaultOptions, "maybe", "", false},
		{custom, "Hold", "hold", true},
		{custom, "ok", "approve", true},
		{custom, "deny", "", false},
	}
	for _, tt := range tests {
		got, ok := matchOption(tt.options, tt.word)
		if got != tt.want || ok != tt.ok {
			t.Errorf("matchOption(%v, %q) = %q, %v; want %q, %v", tt.options, tt.word, got, ok, tt.want, tt.ok)
		}
	}
}

func TestIsCodeAndNewCode(t *testing.T) {
	for _, s := range []string{"A7K2", "a7k2", "22ZZ"} {
		if !isCode(s) {
			t.Errorf("isCode(%q) = false", s)
		}
	}
	// Words, bare numbers, look-alike letters and wrong lengths are not codes.
	for _, s := range []string{"DENY", "2026", "A0K2", "AIK2", "A7K", "A7K22", "yes"} {
		if isCode(s) {
			t.Errorf("isCode(%q) = true", s)
		}
	}
	for i := 0; i < 200; i++ {
		if c := newCode(); !isCode(c) {
			t.Fatalf("newCode() = %q, not a code", c)
		}
	}
}

func TestFromOperator(t *testing.T) {
	gchat := Target{Channel: "gchat", From: []string{"users/1001"}}
	wa := Target{Channel: "whatsapp", Chats: []string{"+15550100001"}}
	group := map[string]any{"is_group": true}
	tests := []struct {
		name   string
		target Target
		msg    comms.Message
		want   bool
	}{
		{"operator in a space", gchat, comms.Message{ChannelID: "spaces/AAAA", SenderID: "users/1001", Metadata: group}, true},
		{"operator in a dm", gchat, comms.Message{ChannelID: "spaces/DDDD", SenderID: "users/1001"}, true},
		{"another member of the operator's space", gchat, comms.Message{ChannelID: "spaces/AAAA", SenderID: "users/9", Metadata: group}, false},
		{"another member, space not marked a group", gchat, comms.Message{ChannelID: "spaces/AAAA", SenderID: "users/9"}, false},
		{"channel vouches", wa, comms.Message{ChannelID: "elsewhere", Metadata: map[string]any{"sender_is_operator": true}}, true},
		{"operator's own chat", wa, comms.Message{ChannelID: "15550100001@s.whatsapp.net", SenderID: "15550100001"}, true},
		{"someone else's chat", wa, comms.Message{ChannelID: "15550100009@s.whatsapp.net", SenderID: "15550100009"}, false},
		{"no token on the channel", gchat, comms.Message{ChannelID: "spaces/DDDD", SenderID: "users/1001", SenderUnverified: true}, false},
		{"no token, the operator's own chat", wa, comms.Message{ChannelID: "15550100001", SenderUnverified: true}, false},
		{"a group never vouches", wa, comms.Message{ChannelID: "15550100001", Metadata: map[string]any{"is_group": true, "sender_is_operator": true}}, false},
	}
	for _, tt := range tests {
		if got := fromOperator(tt.target, tt.msg); got != tt.want {
			t.Errorf("%s: fromOperator = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestTargetsFromChannels(t *testing.T) {
	chs := []config.ChannelConfig{
		{ID: "whatsapp", Type: "whatsapp", Settings: map[string]string{"operator": "true", "target_chat": "15550100001"}},
		{ID: "gchat", Type: "webhook", Settings: map[string]string{"operator": "yes", "operator_from": "users/1, users/2", "operator_target": "spaces/AAAA"}},
		{ID: "team-slack", Type: "slack", Settings: map[string]string{"channel": "C000"}},
		{ID: "ops-hook", Type: "webhook", Settings: map[string]string{"operator": "false"}},
	}
	got, err := TargetsFromChannels(chs)
	if err != nil {
		t.Fatal(err)
	}
	want := []Target{
		{Channel: "whatsapp", Chats: []string{"15550100001"}},
		{Channel: "gchat", To: "spaces/AAAA", From: []string{"users/1", "users/2"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("TargetsFromChannels = %+v, want %+v", got, want)
	}
}

func TestTargetsFromChannelsRejectsASpaceAsSender(t *testing.T) {
	chs := []config.ChannelConfig{
		{ID: "gchat", Type: "webhook", Settings: map[string]string{"operator": "true", "operator_from": "users/1, spaces/AAAA"}},
	}
	_, err := TargetsFromChannels(chs)
	if err == nil || !strings.Contains(err.Error(), "spaces/AAAA") || !strings.Contains(err.Error(), "users/<id>") {
		t.Fatalf("err = %v, want a config error naming the space", err)
	}
}
