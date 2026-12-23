package runtime

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/policy"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

const testOperatorDM = "15550001111@s.whatsapp.net"

// fakeWhatsApp is a channel that records what it was asked to send.
type fakeWhatsApp struct {
	mu      sync.Mutex
	sent    []string
	targets []string
	inbox   chan comms.Message
}

func (f *fakeWhatsApp) ID() string                             { return "wa" }
func (f *fakeWhatsApp) Type() string                           { return "whatsapp" }
func (f *fakeWhatsApp) Start(context.Context) error            { return nil }
func (f *fakeWhatsApp) Stop() error                            { return nil }
func (f *fakeWhatsApp) IncomingMessages() <-chan comms.Message { return f.inbox }
func (f *fakeWhatsApp) SendEmbed(context.Context, string, comms.Embed) error {
	return nil
}
func (f *fakeWhatsApp) SendFile(context.Context, string, string, []byte) error { return nil }
func (f *fakeWhatsApp) Send(_ context.Context, target string, content string) error {
	f.mu.Lock()
	f.sent = append(f.sent, content)
	f.targets = append(f.targets, target)
	f.mu.Unlock()
	return nil
}
func (f *fakeWhatsApp) all() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.sent...)
}

func criticalRuntime(t *testing.T, p policy.Policy) (*KarmaxRuntime, *fakeWhatsApp) {
	t.Helper()
	db, err := store.New(filepath.Join(t.TempDir(), "t.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	b := bus.NewLog(db, "test", zap.NewNop())
	mgr := comms.NewManager(b, db, zap.NewNop())
	wa := &fakeWhatsApp{inbox: make(chan comms.Message, 4)}
	if err := mgr.Register(wa, "nexus"); err != nil {
		t.Fatal(err)
	}
	setAlertChats(mgr, []string{testOperatorDM}, "")
	return &KarmaxRuntime{store: db, log: zap.NewNop(), bus: b, comms: mgr, policy: p}, wa
}

func criticalEvent() bus.Event {
	return bus.NewEvent(bus.EventSystemCritical, "nexus", map[string]any{
		"severity": "critical", "message": "agent error streak reached restart threshold"})
}

// A critical alert is urgent by nature, so the default policy sends it — and
// it is always on record in the app, which it was not.
func TestACriticalAlertIsUrgent(t *testing.T) {
	rt, wa := criticalRuntime(t, policy.Default())
	if err := rt.raiseCritical(criticalEvent()); err != nil {
		t.Fatal(err)
	}
	if got := wa.all(); len(got) != 1 {
		t.Fatalf("WhatsApp got %v, want the alert", got)
	}
	if notes, _ := rt.store.ListNotifications(5); len(notes) != 1 {
		t.Errorf("the alert is not on record in the app: %+v", notes)
	}
}

// An operator who keeps urgent items off WhatsApp gets the alert in the app.
func TestACriticalAlertFollowsThePolicy(t *testing.T) {
	rt, wa := criticalRuntime(t, policy.New(policy.Config{WhatsApp: []string{"approvals"}}))
	if err := rt.raiseCritical(criticalEvent()); err != nil {
		t.Fatal(err)
	}
	if got := wa.all(); len(got) != 0 {
		t.Fatalf("WhatsApp got %v against the policy", got)
	}
	if notes, _ := rt.store.ListNotifications(5); len(notes) != 1 {
		t.Errorf("the alert is not on record in the app: %+v", notes)
	}
}

// writeFrom has each chat write in turn and waits until the manager has seen it.
func writeFrom(t *testing.T, rt *KarmaxRuntime, wa *fakeWhatsApp, chats ...string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	seen := make(chan struct{}, len(chats))
	rt.bus.Consume(ctx, "test-inbound", []bus.EventKind{comms.EventCommsMessage}, func(context.Context, bus.Event) error {
		seen <- struct{}{}
		return nil
	})
	if err := rt.comms.StartAll(ctx); err != nil {
		t.Fatal(err)
	}
	for _, chat := range chats {
		wa.inbox <- comms.Message{ChannelID: chat, ChannelType: "whatsapp", SenderID: chat,
			Direction: comms.Inbound, Content: "hello", Timestamp: time.Now()}
		select {
		case <-seen:
		case <-time.After(5 * time.Second):
			t.Fatal("the inbound message was not seen")
		}
	}
}

func TestACriticalAlertGoesToTheOperatorWhoeverWroteLast(t *testing.T) {
	for name, last := range map[string]string{
		"an outsider": "15550002222@s.whatsapp.net",
		"a group":     "15550003333-1600000000@g.us",
	} {
		t.Run(name, func(t *testing.T) {
			rt, wa := criticalRuntime(t, policy.Default())
			writeFrom(t, rt, wa, testOperatorDM, last)
			if err := rt.raiseCritical(criticalEvent()); err != nil {
				t.Fatal(err)
			}
			if len(wa.targets) != 1 || wa.targets[0] != testOperatorDM {
				t.Fatalf("the alert went to %v", wa.targets)
			}
		})
	}
}

func TestACriticalAlertWithNoOperatorChatIsAnErrorAndOnRecordInTheApp(t *testing.T) {
	rt, wa := criticalRuntime(t, policy.Default())
	setAlertChats(rt.comms, nil, "15550002222@s.whatsapp.net")
	writeFrom(t, rt, wa, "15550002222@s.whatsapp.net")
	if err := rt.raiseCritical(criticalEvent()); err == nil {
		t.Error("an alert nobody got was reported as delivered")
	}
	if len(wa.targets) != 0 {
		t.Fatalf("the alert went to %v", wa.targets)
	}
	if notes, _ := rt.store.ListNotifications(5); len(notes) != 1 {
		t.Errorf("the alert is not on record in the app: %+v", notes)
	}
}

// The channel's target_chat is preferred when it is the operator's and never used when it is not.
func TestAlertChatsUseTheTargetChatOnlyWhenItIsTheOperators(t *testing.T) {
	const second = "15550004444@s.whatsapp.net"
	for _, c := range []struct{ name, target, want string }{
		{"the operator's", "15550004444", second},
		{"someone else's", "15550002222", testOperatorDM},
		{"none", "", testOperatorDM},
	} {
		t.Run(c.name, func(t *testing.T) {
			rt, wa := criticalRuntime(t, policy.Default())
			setAlertChats(rt.comms, []string{testOperatorDM, second}, c.target)
			if err := rt.raiseCritical(criticalEvent()); err != nil {
				t.Fatal(err)
			}
			if len(wa.targets) != 1 || wa.targets[0] != c.want {
				t.Fatalf("the alert went to %v, want %s", wa.targets, c.want)
			}
		})
	}
}
