package runtime

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/identity"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// alone runs a test in a process of its own, for New registers loops for good
// and so works once in each. It is false in the parent, which then has nothing
// left to do.
func alone(t *testing.T) bool {
	t.Helper()
	if os.Getenv("KARMAX_TEST_ALONE") == t.Name() {
		return true
	}
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.count=1")
	cmd.Env = append(os.Environ(), "KARMAX_TEST_ALONE="+t.Name())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("%v\n%s", err, out)
	}
	return false
}

// built is a runtime made by New itself, with its channels never started.
func built(t *testing.T, env map[string]string, before ...func(*store.Store)) (*KarmaxRuntime, error) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	for _, k := range []string{"KARMAX_PEOPLE", "WHATSAPP_OPERATOR_CHATS", "WHATSAPP_TARGET", "WHATSAPP_WEBHOOK_SECRET", "KARMAX_DB_URL"} {
		t.Setenv(k, env[k])
	}
	wacli := filepath.Join(dir, "wacli")
	if err := os.WriteFile(wacli, []byte("#!/bin/sh\necho '{\"success\":true,\"data\":{\"id\":\"M1\",\"sent\":true}}'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := &config.KarmaxConfig{}
	cfg.Karmax.DataDir = dir
	cfg.Agents = []config.AgentDefConfig{{ID: "nexus", Name: "Test agent", Provider: "none", Model: "none"}}
	cfg.Comms.Channels = []config.ChannelConfig{
		{ID: "wa", Type: "whatsapp", AgentID: "nexus", Settings: map[string]string{"wacli_path": wacli}},
		{ID: "team", Type: "webhook", AgentID: "nexus", Settings: map[string]string{"inbound_token": "t0ken", "operator_chats": "ram-direct"}},
	}
	for _, do := range before {
		if err := os.MkdirAll(filepath.Join(dir, "db"), 0o755); err != nil {
			t.Fatal(err)
		}
		s, err := store.New(cfg.DatabaseDSN(), zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		do(s)
		s.Close()
	}
	rt, err := New(cfg, zap.NewNop())
	if rt != nil {
		t.Cleanup(func() { rt.store.Close() })
	}
	return rt, err
}

func wrote(kind, channel, chat, sender string) bus.Event {
	return bus.NewEvent(bus.EventCommsMessage, "nexus", map[string]any{"channel_type": kind, "karmax_channel_id": channel,
		"channel_id": chat, "sender_id": identity.Bare(sender), "sender_jid": sender, "audience": "dm", "content": "hello"})
}

func TestNewWiresWhoTheOperatorIs(t *testing.T) {
	if !alone(t) {
		return
	}
	own := installOperator + "@s.whatsapp.net"
	rt, err := built(t, map[string]string{"WHATSAPP_OPERATOR_CHATS": installOperator + "," + testGroup, "WHATSAPP_WEBHOOK_SECRET": "s3cret"})
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		evt  bus.Event
		want bool
	}{
		"their WhatsApp":                 {wrote("whatsapp", "wa", own, own), true},
		"their webhook chat":             {wrote("webhook:generic", "team", "ram-direct", "u-7"), true},
		"another chat on the webhook":    {wrote("webhook:generic", "team", "general", "u-7"), false},
		"the same chat id on WhatsApp":   {wrote("whatsapp", "wa", "ram-direct", "u-7"), false},
		"a stranger's WhatsApp":          {wrote("whatsapp", "wa", testOutsider, testOutsider), false},
		"a message no agent answers for": {bus.NewEvent(bus.EventCommsMessage, "nobody", map[string]any{"channel_type": "whatsapp", "channel_id": own}), false},
	} {
		if got := rt.fromOperator(c.evt); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

// A message to an id learned as the operator's is no news to them.
func TestNewKnowsALearnedAccountOfTheOperators(t *testing.T) {
	if !alone(t) {
		return
	}
	const lid = "1000200030004@lid"
	rt, err := built(t, map[string]string{"WHATSAPP_OPERATOR_CHATS": installOperator, "WHATSAPP_WEBHOOK_SECRET": "s3cret"},
		func(s *store.Store) {
			if err := (identityAliases{s: s}).SaveAlias(lid, installOperator); err != nil {
				t.Fatal(err)
			}
		})
	if err != nil {
		t.Fatal(err)
	}
	for i, to := range []string{lid, testOutsider} {
		if err := rt.comms.SendFrom(comms.ProducerSystem, "wa", to, "hello"); err != nil {
			t.Fatal(err)
		}
		told := 0
		all, err := rt.store.ListNotifications(50)
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range all {
			if strings.HasPrefix(n.Title, "Sent to ") {
				told++
			}
		}
		if told != i {
			t.Errorf("after a message to %s: told %d times, want %d", to, told, i)
		}
	}
}

func TestNewJudgesBySenderWhenTheSwitchIsOn(t *testing.T) {
	if !alone(t) {
		return
	}
	rt, err := built(t, map[string]string{"WHATSAPP_OPERATOR_CHATS": installOperator + "," + testGroup, "WHATSAPP_WEBHOOK_SECRET": "s3cret", "KARMAX_PEOPLE": "on"}, wroteBefore(t))
	if err != nil {
		t.Fatal(err)
	}
	stranger := wrote("whatsapp", "wa", testGroup, testOutsider)
	stranger.Payload["audience"], stranger.Payload[comms.PayloadAddressedToUs] = "group", true
	if a, _ := rt.agents.Get("nexus"); a.FromOperator(stranger) || rt.fromOperator(stranger) {
		t.Error("a stranger in a listed group is the operator: the agent has no directory")
	}
	// What a routed message teaches.
	asha, err := rt.store.CreatePerson(store.Person{Name: "Asha", Role: "colleague"})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.store.LinkHandle(store.PersonHandle{Channel: "phone", ID: identity.Bare(testOutsider), PersonID: asha.ID}); err != nil {
		t.Fatal(err)
	}
	_ = rt.routeToAgent(wrote("whatsapp", "wa", testOutsider, testOutsider))
	if owner, ok, err := rt.store.HandleOwner("whatsapp", "", identity.Bare(testOutsider)); err != nil || !ok || owner.PersonID != asha.ID {
		t.Errorf("a routed message taught nothing: %+v %v %v", owner, ok, err)
	}
	// A message under an internal id nobody knows is told: it may be a lock-out.
	_ = rt.routeToAgent(wrote("whatsapp", "wa", "77@lid", "77@lid"))
	if open, _ := OpenSetupNotices(rt.store); !strings.Contains(strings.Join(open, " "), "77@lid") {
		t.Errorf("a possible lock-out is not told: %v", open)
	}
	// The operator's own direct message decides a proposal, before any model.
	_, key := proposal(t, rt.store, "U0ONE")
	confirm := wrote("whatsapp", "wa", ownJID, ownJID)
	confirm.Payload["content"] = "confirm " + key
	if err := rt.routeToAgent(confirm); err != nil {
		t.Error(err)
	}
	if owner, ok, _ := rt.store.HandleOwner("slack", "", "U0ONE"); !ok || owner.Verified != "operator" {
		t.Errorf("the command reached nobody: %+v", owner)
	}
}

func TestNewRefusesToStartWithNobodyAsTheOperator(t *testing.T) {
	if !alone(t) {
		return
	}
	if _, err := built(t, map[string]string{"KARMAX_PEOPLE": "on"}); !errors.Is(err, identity.ErrNoOperator) {
		t.Errorf("started, or failed for another reason: %v", err)
	}
}

// wroteBefore is an install where a direct message of the operator's was seen
// under their number.
func wroteBefore(t *testing.T) func(*store.Store) {
	return func(s *store.Store) {
		p, err := identity.NewPeople(identity.ModeShadow, identity.New("", []string{installOperator}), s, zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		own := installOperator + "@s.whatsapp.net"
		if err := p.NoteWhatsApp(own, own); err != nil {
			t.Fatal(err)
		}
	}
}

// A configured number may be written for people, and what is wrong or unnamed
// in the setup is told in the app.
func TestNewTellsWhatIsWrongInTheSetup(t *testing.T) {
	if !alone(t) {
		return
	}
	rt, err := built(t, map[string]string{"WHATSAPP_OPERATOR_CHATS": "+1 (555) 000-1111"})
	if err != nil {
		t.Fatal(err)
	}
	own := "15550001111@s.whatsapp.net"
	if !rt.fromOperator(wrote("whatsapp", "wa", own, own)) || !rt.who.IsOperator(own) || operatorChatOf(rt.operatorChats, "") != "15550001111" {
		t.Errorf("a number written with spaces is not theirs: %v", rt.operatorChats)
	}
	open, err := OpenSetupNotices(rt.store)
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(open, "\n")
	for _, want := range []string{"WHATSAPP_WEBHOOK_SECRET", "no longer sent on team"} {
		if !strings.Contains(all, want) {
			t.Errorf("nothing told about %q: %s", want, all)
		}
	}
	if told, _ := rt.store.ListNotifications(20); len(told) != len(open) {
		t.Errorf("%d in the app, %d open", len(told), len(open))
	}
}

func TestNewTellsWhyItRefusesToStart(t *testing.T) {
	if !alone(t) {
		return
	}
	var path string
	_, err := built(t, map[string]string{"WHATSAPP_OPERATOR_CHATS": installOperator, "WHATSAPP_WEBHOOK_SECRET": "s3cret", "KARMAX_PEOPLE": "on"},
		func(*store.Store) { path = os.Getenv("HOME") })
	if !errors.Is(err, identity.ErrNoWhatsAppID) {
		t.Fatalf("started with an operator who may be locked out: %v", err)
	}
	cfg := &config.KarmaxConfig{}
	cfg.Karmax.DataDir = path
	s, err := store.New(cfg.DatabaseDSN(), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if told, _ := s.ListNotifications(5); len(told) != 1 || !strings.Contains(told[0].Body, "@lid") {
		t.Errorf("told %+v", told)
	}
	if open, _ := OpenSetupNotices(s); len(open) != 1 {
		t.Errorf("doctor would list %v", open)
	}
}
