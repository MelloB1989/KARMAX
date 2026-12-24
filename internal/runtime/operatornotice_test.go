package runtime

import (
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/identity"
	"github.com/MelloB1989/karmax/internal/policy"
)

func TestALockoutIsToldInTheAppOnce(t *testing.T) {
	channels := []config.ChannelConfig{
		{ID: "wa", Type: "whatsapp"},
		{ID: "hook", Type: "webhook", Settings: map[string]string{"operator_chats": "ram-direct"}},
		{ID: "team", Type: "slack"},
	}
	private := []string{installOperator}
	notices := func(whatsApp []string, secret string, mode identity.Mode) string {
		var got []string
		for _, n := range operatorNotices(channels, operatorChatsByChannel(channels, whatsApp), whatsApp, secret, peopleIn(t, mode)) {
			got = append(got, n.key)
			if !strings.Contains(n.body, "because") || !strings.Contains(n.body, "To fix it") {
				t.Errorf("%s does not say why and how to fix it: %s", n.key, n.body)
			}
		}
		return strings.Join(got, " ")
	}
	const wa, hook, group = "operator-setup:wa:unsigned", "operator-setup:hook:no-token", "operator-setup:no-private-chat"
	if got := notices(private, "", identity.ModeOff); got != wa+" "+hook {
		t.Errorf("unsigned: %q", got)
	}
	if got := notices(private, "s3cret", identity.ModeOff); got != hook {
		t.Errorf("signed: %q", got)
	}
	if got := notices([]string{testGroup}, "s3cret", identity.ModeOff); got != hook+" "+group {
		t.Errorf("only a group: %q", got)
	}
	channels[1].Settings = nil
	if got := notices(nil, "s3cret", identity.ModeOff); got != "operator-setup:wa:no-chat "+hook+" operator-setup:team:no-chat" {
		t.Errorf("no operator anywhere: %q", got)
	}
	if got := notices(nil, "s3cret", identity.ModeOn); got != "" {
		t.Errorf("by sender: %q", got)
	}

	rt, sent := criticalRuntime(t, policy.Default())
	for range 2 {
		rt.tellOperatorSetup("nexus", operatorNotices(channels[:1], operatorChatsByChannel(channels[:1], private), private, "", peopleIn(t, identity.ModeOff)))
	}
	told, err := rt.store.ListNotifications(10)
	if err != nil || len(told) != 1 || !strings.Contains(told[0].Body, "WHATSAPP_WEBHOOK_SECRET") {
		t.Errorf("told %+v (%v), want one notice", told, err)
	}
	if len(sent.targets) != 0 {
		t.Errorf("also sent to %v", sent.targets)
	}
}

func TestALearnedIDIsListedAndForgotten(t *testing.T) {
	rt, _ := criticalRuntime(t, policy.Default())
	for id, from := range map[string]string{"1000@lid": installOperator, "2000@lid": installOperator} {
		if err := (identityAliases{s: rt.store}).SaveAlias(id, from); err != nil {
			t.Fatal(err)
		}
	}
	if got := learnedAliases(rt.store, []string{installOperator, "2000@lid"}); len(got) != 1 || got[0].ID != "1000@lid" {
		t.Fatalf("not configured: %v", got)
	}
	if had, err := ForgetAlias(rt.store, "1000"); err != nil || !had {
		t.Fatalf("forget: %v %v", had, err)
	}
	if had, _ := ForgetAlias(rt.store, "1000@lid"); had {
		t.Error("forgotten twice")
	}
	if got, _ := LearnedAliases(rt.store); len(got) != 1 || got[0].ID != "2000@lid" {
		t.Errorf("left: %v", got)
	}
	if newIdentity(func(string) string { return "" }, []string{installOperator}, rt.store).IsOperator("1000@lid") {
		t.Error("still the operator's after a restart")
	}
}
