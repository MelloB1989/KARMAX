package slack

import "testing"

func TestSlackConversations(t *testing.T) {
	dm := Conversation("acme", "D1", threadOf("dm", "171.1"), "U1").Key()
	if dm != "conv:slack:acme/D1" {
		t.Errorf("a DM is one conversation whatever its threads: %q", dm)
	}
	a := Conversation("acme", "C1", threadOf("channel", "171.1"), "U1").Key()
	b := Conversation("acme", "C1", threadOf("channel", "172.1"), "U1").Key()
	if a == b || a != "conv:slack:acme/C1/171.1" {
		t.Errorf("channel threads: %q %q", a, b)
	}
}
