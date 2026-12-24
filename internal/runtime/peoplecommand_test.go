package runtime

import (
	"context"
	"github.com/MelloB1989/karmax/internal/tools"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/api"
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
	ownJID = installOperator + "@s.whatsapp.net"
	ownLID = "200000000000009@lid"
)

func peopleIn(t *testing.T, mode identity.Mode, accounts ...string) *identity.People {
	t.Helper()
	rt, _ := criticalRuntime(t, policy.Default())
	return peopleOver(t, rt.store, mode, append(accounts, installOperator)...)
}

func peopleOver(t *testing.T, s *store.Store, mode identity.Mode, accounts ...string) *identity.People {
	t.Helper()
	p, err := identity.NewPeople(mode, identity.New("", accounts), s, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func proposal(t *testing.T, s *store.Store, id string) (person, key string) {
	t.Helper()
	asha, err := s.CreatePerson(store.Person{Name: "Asha", Role: "colleague"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ProposeHandle(store.PersonProposal{Channel: "slack", ID: id, PersonID: asha.ID, Name: "Asha", Reason: "the same name"}); err != nil {
		t.Fatal(err)
	}
	open, err := s.ListPeopleProposals()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range open {
		if p.ID == id {
			return asha.ID, p.Key
		}
	}
	t.Fatal("no proposal")
	return "", ""
}

func TestOnlyTheOperatorsOwnDirectMessageConfirms(t *testing.T) {
	for _, mode := range []identity.Mode{identity.ModeShadow, identity.ModeOn} {
		rt, wa := criticalRuntime(t, policy.Default())
		// The group is listed as the operator's: others write there too.
		rt.people = peopleOver(t, rt.store, mode, installOperator, testGroup)
		_, key := proposal(t, rt.store, "U0ONE")
		in := func(chat, sender, audience, text string) bus.Event {
			evt := wrote("whatsapp", "wa", chat, sender)
			evt.Payload["audience"], evt.Payload["content"], evt.Payload[comms.PayloadAddressedToUs] = audience, text, true
			return evt
		}
		forged := in(ownJID, ownJID, "dm", "confirm "+key)
		forged.Payload[comms.PayloadSenderUnverified] = true
		for name, evt := range map[string]bus.Event{
			"a colleague in a listed group":  in(testGroup, testOutsider, "group", "confirm "+key),
			"a colleague's direct message":   in(testOutsider, testOutsider, "dm", "confirm "+key),
			"the operator in a group":        in(testGroup, ownJID, "group", "confirm "+key),
			"nobody proved it":               forged,
			"a quote":                        in(ownJID, ownJID, "dm", "> confirm "+key),
			"a quote with words of theirs":   in(ownJID, ownJID, "dm", "Asha wrote:\nconfirm "+key+"\nwhat is this?"),
			"inside a sentence":              in(ownJID, ownJID, "dm", "should I say confirm "+key),
			"an audience nobody established": in(ownJID, ownJID, "unknown", "confirm "+key),
		} {
			if rt.peopleCommandMessage(evt) {
				t.Errorf("%s: %s confirmed it", mode, name)
			}
		}
		if open, _ := rt.store.ListPeopleProposals(); len(open) != 1 || len(wa.targets) != 0 {
			t.Fatalf("%s: open %v, answered %v", mode, open, wa.targets)
		}
		own := in(ownJID, ownJID, "dm", " Confirm "+key+". ")
		for range 2 { // delivered twice
			if !rt.peopleCommandMessage(own) {
				t.Fatalf("%s: the operator's own command was not taken", mode)
			}
		}
		if owner, ok, _ := rt.store.HandleOwner("slack", "", "U0ONE"); !ok || owner.Verified != "operator" {
			t.Errorf("%s: not confirmed: %+v", mode, owner)
		}
		if len(wa.targets) != 1 || wa.targets[0] != ownJID {
			t.Errorf("%s: answered %v", mode, wa.targets)
		}
	}
}

func TestTheAppConfirms(t *testing.T) {
	rt, _ := criticalRuntime(t, policy.Default())
	rt.people = peopleOver(t, rt.store, identity.ModeShadow, installOperator)
	person, key := proposal(t, rt.store, "U0ONE")
	var said []string
	reply, err := rt.chatTurn(t.Context(), "c1", "confirm "+key, api.ChatTurnOptions{}, func(e api.ChatEvent) { said = append(said, e.Text) })
	if err != nil || !strings.Contains(reply, "Asha (colleague") || len(said) != 1 {
		t.Fatalf("%q %v %v", reply, said, err)
	}
	if hs, _ := rt.store.PersonHandles(person); len(hs) != 1 {
		t.Errorf("handles %v", hs)
	}
	if told, _ := rt.store.ListNotifications(10); len(told) != 1 {
		t.Errorf("told %+v, want the change reported once", told)
	}
	_, other := proposal(t, rt.store, "U0TWO")
	if reply, ok := rt.peopleCommand("reject " + other); !ok || !strings.Contains(reply, "not theirs") {
		t.Errorf("%q", reply)
	}
	if reply, ok := rt.peopleCommand("confirm " + other); !ok || !strings.Contains(reply, "no open proposal") {
		t.Errorf("%q", reply)
	}
	if _, ok := rt.peopleCommand("what does confirm " + other + " do?"); ok {
		t.Error("a question was a command")
	}
}

func TestAFaultThatComesBackIsToldAgain(t *testing.T) {
	rt, _ := criticalRuntime(t, policy.Default())
	fault := setupNotice{key: "k", title: "Your messages from wa are not taken as yours", body: "why"}
	told := func() int {
		n, err := rt.store.ListNotifications(20)
		if err != nil {
			t.Fatal(err)
		}
		return len(n)
	}
	for i, c := range []struct {
		now  []setupNotice
		want int
	}{{[]setupNotice{fault}, 1}, {[]setupNotice{fault}, 1}, {nil, 1}, {[]setupNotice{fault}, 2}} {
		rt.tellOperatorSetup("nexus", c.now)
		open, err := OpenSetupNotices(rt.store)
		if told() != c.want || err != nil || len(open) != len(c.now) {
			t.Errorf("start %d: told %d, want %d; open %v %v", i, told(), c.want, open, err)
		}
	}
}

func TestSetOperatorAloneStillNeedsTheSecret(t *testing.T) {
	rt, _ := criticalRuntime(t, policy.Default())
	channels := []config.ChannelConfig{{ID: "wa", Type: "whatsapp"},
		{ID: "team", Type: "webhook", Settings: map[string]string{"preset": "googlechat"}},
		{ID: "other", Type: "webhook", Settings: map[string]string{"preset": "googlechat"}},
		{ID: "work", Type: "slack", Settings: map[string]string{"operator_chats": "D0123456789"}}}
	op, err := rt.store.CreatePerson(store.Person{Name: "Ram", Role: "operator"})
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []store.PersonHandle{{Channel: "whatsapp", ID: installOperator}, {Channel: "gchat", Account: "team", ID: "users/1"}} {
		h.PersonID = op.ID
		if err := rt.store.LinkHandle(h); err != nil {
			t.Fatal(err)
		}
	}
	for _, mode := range []identity.Mode{identity.ModeOff, identity.ModeShadow, identity.ModeOn} {
		people := peopleOver(t, rt.store, mode)
		var got []string
		for _, n := range operatorNotices(channels, operatorChatsByChannel(channels, nil), nil, "", people) {
			got = append(got, strings.TrimPrefix(n.key, "operator-setup:"))
		}
		if strings.Join(got, " ") != "wa:unsigned team:no-token" {
			t.Errorf("%q: %v", mode, got)
		}
	}
}

func TestALockOutOnWhatsAppIsTold(t *testing.T) {
	rt, _ := criticalRuntime(t, policy.Default())
	rt.people = peopleOver(t, rt.store, identity.ModeOn, installOperator)
	from := func(chat, sender string) {
		evt := wrote("whatsapp", "wa", chat, sender)
		who, ok := identity.SenderFromEvent(evt)
		if !ok {
			t.Fatal("no sender")
		}
		rt.noteWhatsApp(evt, who)
	}
	open := func() []string { o, _ := OpenSetupNotices(rt.store); return o }
	from(testOutsider, testOutsider)
	if len(open()) != 0 {
		t.Fatalf("a stranger under a number: %v", open())
	}
	from(ownLID, ownLID)
	if o := open(); len(o) != 1 || !strings.Contains(o[0], ownLID) || !strings.Contains(o[0], "Only if you wrote") {
		t.Fatalf("a message under an unknown internal id: %v", o)
	}
	rt.tellOperatorSetup("nexus", nil) // the next start: still not fixed
	if len(open()) != 1 {
		t.Error("forgotten while still open")
	}
	from(ownJID, ownLID) // the channel gives the pair
	rt.tellOperatorSetup("nexus", nil)
	if len(open()) != 0 {
		t.Errorf("fixed, and still open: %v", open())
	}
	from("77@lid", "77@lid")
	if len(open()) != 0 {
		t.Errorf("a stranger, now that the operator's id is known: %v", open())
	}
}

func TestAWorkflowKnowsTheOperatorsChatterAsTheirs(t *testing.T) {
	f := newSourceFlow(t, "handle", 0.5)
	f.rt.people = peopleOver(t, f.db, identity.ModeOn, installOperator)
	for sender, want := range map[string]bool{ownJID: true, testOutsider: false} {
		evt := wrote("whatsapp", "wa", testGroup, sender)
		evt.Payload["audience"] = "group"
		k := &loopKit{rt: f.rt, agentID: "nexus", trigger: loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: evt.Payload}}
		if got := k.triggerFromOperator(); got != want {
			t.Errorf("%s: %v, want %v", sender, got, want)
		}
	}
}

// Nothing in the payload says who wrote: only the agent knows the chat.
func TestAModuleKnowsTheOperatorsChatThroughTheAgent(t *testing.T) {
	f := newSourceFlow(t, "handle", 0.5)
	f.a.SetOperatorChats([]string{installOperator})
	send := &sendRecorder{}
	f.rt.tools = tools.NewRegistry()
	f.rt.tools.Register(send)
	f.rt.loopDefaultAgent = "nexus"
	f.rt.taskHooks.decide = func(context.Context, any, loopkit.Questions) (*loopkit.Decision, error) {
		return &loopkit.Decision{Answers: map[string]loopkit.Answer{"treats_operator_as_other": {Noul: 0.95}}}, nil
	}
	w := &wasmKit{rt: f.rt, loop: "chat-monitor"}
	for chat, refused := range map[string]bool{ownJID: true, testOutsider: false} {
		w.run.Store(&loopRunState{})
		w.setTrigger(loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: map[string]any{
			"channel_id": chat, "channel_type": "whatsapp", "karmax_channel_id": "wa", "content": "hi"}})
		_, err := w.Tool(t.Context(), "whatsapp_send_message", map[string]any{"to": chat, "text": "They are away, I will let them know."})
		if (err != nil) != refused {
			t.Errorf("%s: %v, want refused %v", chat, err, refused)
		}
	}
}
