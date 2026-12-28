package runtime

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/identity"
	"github.com/MelloB1989/karmax/internal/policy"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

const (
	testOutsider = "15550002222@s.whatsapp.net"
	testGroup    = "120363000000000001@g.us"
)

func TestWhatIsMeantForTheOperatorGoesToTheirChat(t *testing.T) {
	for name, c := range map[string]struct {
		chats        []string
		target, want string
	}{
		"the target is theirs":                      {[]string{"15550009999", testOperatorDM}, testOperatorDM, testOperatorDM},
		"the target is theirs, written another way": {[]string{identity.Bare(testOperatorDM)}, testOperatorDM, testOperatorDM},
		"the target is somebody else":               {[]string{testOperatorDM}, testOutsider, testOperatorDM},
		"no target":                                 {[]string{testOperatorDM}, "", testOperatorDM},
		"no operator chat":                          {nil, testOutsider, ""},
	} {
		t.Run(name, func(t *testing.T) {
			rt, wa := criticalRuntime(t, policy.Default())
			chat := operatorChatOf(c.chats, c.target)
			if chat != c.want {
				t.Fatalf("chat = %q, want %q", chat, c.want)
			}
			send := operatorSender(rt.comms, comms.ProducerNotice, chat)
			if (send == nil) != (c.want == "") {
				t.Fatalf("a sender for %q: %v", chat, send != nil)
			}
			if send != nil {
				if err := send("a report"); err != nil {
					t.Fatal(err)
				}
				if len(wa.targets) != 1 || wa.targets[0] != c.want {
					t.Errorf("sent to %v", wa.targets)
				}
			}
			rt.operatorChats = c.chats
			rt.cfg = &config.KarmaxConfig{}
			rt.cfg.Comms.Channels = []config.ChannelConfig{{Type: "whatsapp", Settings: map[string]string{"target_chat": c.target}}}
			if _, got := rt.operatorDM(); got != c.want {
				t.Errorf("operatorDM = %q, want %q", got, c.want)
			}
		})
	}
}

func TestPeopleSwitch(t *testing.T) {
	rt, _ := criticalRuntime(t, policy.Default())
	build := func(mode string, accounts ...string) error {
		p, err := newPeople(func(string) string { return mode }, identity.New("", accounts), rt.store, zap.NewNop())
		rt.people = p
		return err
	}
	if err := build("on"); !errors.Is(err, identity.ErrNoOperator) {
		t.Errorf("on, with no operator: %v", err)
	}
	// switches-same: an unknown value is off and said, and KARMAX starts.
	if err := build("maybe", testOperatorDM); err != nil || rt.people.Mode() != identity.ModeOff {
		t.Errorf("an unknown value: %v", err)
	}
	// A colleague writes in a group that is listed as an operator chat.
	evt := bus.NewEvent(bus.EventCommsMessage, "nexus", map[string]any{"channel_type": "whatsapp",
		"channel_id": testGroup, "sender_jid": testOutsider, "audience": "group", "content": "hello"})
	for mode, want := range map[string]bool{"": true, "shadow": true, "on": false} {
		if err := build(mode, testOperatorDM, testGroup); err != nil {
			t.Fatal(err)
		}
		if got := identity.FromOperator(evt, true, rt.people); got != want {
			t.Errorf("%q: %v, want %v", mode, got, want)
		}
		if !identity.FromOperator(bus.NewEvent("api.chat", "nexus", nil), false, rt.people) {
			t.Errorf("%q: the app is no longer the operator's", mode)
		}
	}
}

type fakeSlack struct{ *fakeWhatsApp }

func (fakeSlack) ID() string   { return "slack-main" }
func (fakeSlack) Type() string { return "slack" }

func TestARoleApprovalReachesTheMembersSlackID(t *testing.T) {
	rt, wa := criticalRuntime(t, policy.Default())
	slack := fakeSlack{&fakeWhatsApp{inbox: make(chan comms.Message, 1)}}
	if err := rt.comms.Register(slack, "nexus"); err != nil {
		t.Fatal(err)
	}
	if err := rt.store.MapMember(store.Member{ExternalKind: "slack", ExternalID: "U0ASHA", Member: "asha"}); err != nil {
		t.Fatal(err)
	}
	rt.askRole(context.Background(), "lead", []store.OrgMember{{Member: "asha"}}, "p1", "Leave", "two days", nil)
	if len(slack.targets) != 1 || slack.targets[0] != "U0ASHA" || len(wa.targets) != 0 {
		t.Errorf("slack got %v, whatsapp got %v", slack.targets, wa.targets)
	}
}

func TestOperatorChatsAreReadPerChannel(t *testing.T) {
	got := operatorChatsByChannel([]config.ChannelConfig{
		{ID: "wa", Type: "WhatsApp"}, {ID: "wa-2", Type: "whatsapp", Settings: map[string]string{"operator_chats": "ignored"}},
		{ID: "team", Type: "slack", Settings: map[string]string{"operator_chats": "D0RAM, D1RAM"}}, {ID: "hook", Type: "webhook"},
	}, []string{testOperatorDM})
	want := []operatorChannel{{channel: "wa", kind: "whatsapp", chats: []string{testOperatorDM}}, {channel: "wa-2", kind: "whatsapp", chats: []string{testOperatorDM}},
		{channel: "team", kind: "slack", chats: []string{"D0RAM", "D1RAM"}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}
