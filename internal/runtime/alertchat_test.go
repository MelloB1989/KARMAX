package runtime

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/policy"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// chatFake is a chat of any type; a WhatsApp fake with another id and type.
type chatFake struct {
	*fakeWhatsApp
	id, kind string
}

func (c chatFake) ID() string   { return c.id }
func (c chatFake) Type() string { return c.kind }

func alertRigWith(t *testing.T, settings map[string]string) (*KarmaxRuntime, chatFake, []config.ChannelConfig) {
	t.Helper()
	rt, _ := criticalRuntime(t, policy.Default())
	hook := chatFake{&fakeWhatsApp{inbox: make(chan comms.Message, 4)}, "team", "webhook:googlechat"}
	if err := rt.comms.Register(hook, "nexus"); err != nil {
		t.Fatal(err)
	}
	if err := rt.comms.StartAll(t.Context()); err != nil {
		t.Fatal(err)
	}
	return rt, hook, []config.ChannelConfig{{ID: "wa", Type: "whatsapp"}, {ID: "team", Type: "webhook", Settings: settings}}
}

func escalate(rt *KarmaxRuntime) {
	_ = rt.comms.RequestEscalation("nexus", "team", "a private matter "+uuid.NewString())
}

func TestAWebhookGetsAlertsOnlyInTheChatNamedForThem(t *testing.T) {
	for name, c := range map[string]struct {
		settings map[string]string
		want     string
		notice   bool
	}{
		"named":                         {map[string]string{"target_chat": "spaces/MINE"}, "spaces/MINE", false},
		"not named":                     {nil, "", true},
		"never taken from the list":     {map[string]string{"operator_chats": "spaces/A,spaces/B"}, "", true},
		"named beside the list":         {map[string]string{"operator_chats": "spaces/A", "target_chat": "spaces/MINE"}, "spaces/MINE", false},
		"a quiet channel had none ever": {map[string]string{"dnd": "true"}, "", false},
	} {
		t.Run(name, func(t *testing.T) {
			rt, hook, channels := alertRigWith(t, c.settings)
			rt.comms.SetOperatorChats("team", splitCSV(c.settings["operator_chats"]))
			for range 2 { // two starts
				rt.tellOperatorSetup("nexus", setNamedAlertChats(rt.comms, channels, zap.NewNop()))
			}
			escalate(rt)
			if got := strings.Join(hook.targets, " "); got != c.want {
				t.Errorf("the alert went to %q, want %q", got, c.want)
			}
			told, _ := rt.store.ListNotifications(10)
			if !c.notice {
				if len(told) != 0 {
					t.Errorf("told %+v", told)
				}
				return
			}
			if len(told) != 1 || !strings.Contains(told[0].Body, "set target_chat") || !strings.Contains(told[0].Body, "everybody in that chat reads the alerts") {
				t.Errorf("told %+v, want one notice with the setting", told)
			}
		})
	}
}

func TestANamedAlertChatSeenToBeAGroupGetsNoMore(t *testing.T) {
	rt, hook, channels := alertRigWith(t, map[string]string{"target_chat": "spaces/MINE"})
	setNamedAlertChats(rt.comms, channels, zap.NewNop())
	rt.comms.OnSharedAlertChat(func(channel, chat string) {
		rt.tellOperatorSetup("nexus", []setupNotice{sharedAlertNotice(channel, chat)})
	})
	seen := make(chan struct{}, 8)
	rt.bus.Consume(t.Context(), "test-inbound", []bus.EventKind{comms.EventCommsMessage}, func(context.Context, bus.Event) error {
		seen <- struct{}{}
		return nil
	})
	n := 0
	arrives := func(chat string, audience comms.Audience, unverified bool) {
		n++
		id := "m" + string(rune('0'+n))
		hook.inbox <- comms.Message{ID: id, ChannelID: chat, ChannelType: "webhook:googlechat", SenderID: "users/1",
			Content: "hi", Audience: audience, SenderUnverified: unverified, Direction: comms.Inbound, Timestamp: time.Now()}
		select {
		case <-seen:
		case <-time.After(5 * time.Second):
			t.Fatal("the message never arrived")
		}
	}
	arrives("spaces/MINE", comms.AudienceDM, false)
	arrives("spaces/OTHER", comms.AudienceGroup, false)
	arrives("spaces/MINE", comms.AudienceGroup, true) // anybody could have posted it
	escalate(rt)
	if len(hook.targets) != 1 {
		t.Fatalf("a private chat got %v", hook.targets)
	}
	arrives("spaces/MINE", comms.AudienceGroup, false)
	escalate(rt)
	if len(hook.targets) != 1 {
		t.Errorf("a group got the alert: %v", hook.targets)
	}
	// The next start remembers it, and says it only once.
	rt.tellOperatorSetup("nexus", setNamedAlertChats(rt.comms, channels, zap.NewNop()))
	escalate(rt)
	if len(hook.targets) != 1 {
		t.Errorf("after a restart the group got the alert: %v", hook.targets)
	}
	if told, _ := rt.store.ListNotifications(10); len(told) != 1 || !strings.Contains(told[0].Body, "it is a group") {
		t.Errorf("told %+v, want one notice", told)
	}
	channels[1].Settings["target_chat"] = "spaces/PRIVATE"
	setNamedAlertChats(rt.comms, channels, zap.NewNop())
	escalate(rt)
	if len(hook.targets) != 2 || hook.targets[1] != "spaces/PRIVATE" {
		t.Errorf("another chat named: %v", hook.targets)
	}
}

func TestDoctorSaysWhatNamingAnAlertChatMeans(t *testing.T) {
	got := AlertChatReport([]config.ChannelConfig{
		{ID: "wa", Type: "whatsapp"},
		{ID: "team", Type: "webhook", Settings: map[string]string{"target_chat": "spaces/MINE"}},
		{ID: "bridge", Type: "webhook", Settings: map[string]string{"operator_chats": "spaces/A"}},
	})
	if len(got) != 2 || !strings.HasPrefix(got[0], "team: alerts go to spaces/MINE") || !strings.HasPrefix(got[1], "bridge: no alerts. Set target_chat") {
		t.Fatalf("%q", got)
	}
	for _, l := range got {
		if !strings.Contains(l, alertChatMeaning) {
			t.Errorf("does not say who reads them: %s", l)
		}
	}
}
