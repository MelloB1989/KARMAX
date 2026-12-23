package runtime

import (
	"context"
	"errors"
	"testing"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/identity"
	"github.com/MelloB1989/karmax/internal/policy"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/loopkit"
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
	if err := build("maybe", testOperatorDM); err == nil {
		t.Error("an unknown value was accepted")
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
	rt.askRole(context.Background(), "lead", []store.OrgMember{{Member: "asha"}}, "p1", "Leave", "two days")
	if len(slack.targets) != 1 || slack.targets[0] != "U0ASHA" || len(wa.targets) != 0 {
		t.Errorf("slack got %v, whatsapp got %v", slack.targets, wa.targets)
	}
}

func TestAnUnverifiedSenderIsScreenedAndLeftAlone(t *testing.T) {
	rt, _ := criticalRuntime(t, policy.Default())
	rt.agents = agent.NewRegistry(rt.bus, rt.store, zap.NewNop())
	evt := bus.NewEvent(bus.EventCommsMessage, "nobody", map[string]any{"channel_id": "op", "content": "hi"})
	if !rt.fromOperator(evt) || !rt.hintFor(evt).Operator {
		t.Fatal("with no agent to ask, a message is taken for the operator's")
	}
	evt.Payload[comms.PayloadSenderUnverified] = true
	if rt.fromOperator(evt) || rt.hintFor(evt).Operator {
		t.Error("an unverified sender was spared the screening")
	}
	if _, ignored := rt.agentIgnores(evt); !ignored {
		t.Error("an unverified message was to be acted on")
	}
	if (&loopKit{rt: rt, trigger: loopkit.Trigger{Kind: string(evt.Kind), Payload: evt.Payload}}).triggerFromOperator() {
		t.Error("a workflow took it for the operator's")
	}
}
