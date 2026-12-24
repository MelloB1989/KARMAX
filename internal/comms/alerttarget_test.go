package comms

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

const (
	alertOperator = "15550001111@s.whatsapp.net"
	alertOutsider = "15550002222@s.whatsapp.net"
	alertGroup    = "15550003333-1600000000@g.us"
)

type brokenChannel struct{ *fakeChannel }

func (brokenChannel) Start(context.Context) error { return errors.New("no connection") }

type alertRig struct {
	mgr    *Manager
	events <-chan bus.Event
	ctx    context.Context
	logs   *observer.ObservedLogs
}

func newAlertRig(t *testing.T) *alertRig {
	t.Helper()
	s, err := store.New(filepath.Join(t.TempDir(), "karmax.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	core, logs := observer.New(zap.DebugLevel)
	b := bus.NewLog(s, store.DefaultWorkspace, zap.NewNop())
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return &alertRig{mgr: NewManager(b, s, zap.New(core)), events: consume(t, b, EventCommsMessage), ctx: ctx, logs: logs}
}

func (r *alertRig) add(t *testing.T, ch Channel, opts ChannelOptions, operatorChats ...string) {
	t.Helper()
	if err := r.mgr.RegisterWithOptions(ch, "agent-main", opts); err != nil {
		t.Fatal(err)
	}
	r.mgr.SetOperatorChats(ch.ID(), operatorChats)
}

func (r *alertRig) start(t *testing.T) {
	t.Helper()
	if err := r.mgr.StartAll(r.ctx); err != nil {
		t.Fatal(err)
	}
}

func (r *alertRig) receive(t *testing.T, ch *fakeChannel, id, chat, sender string) {
	t.Helper()
	ch.inbox <- Message{ID: id, ChannelID: chat, ChannelType: ch.typ, SenderID: sender,
		Direction: Inbound, Content: "hello", Timestamp: time.Now()}
	waitForEvent(t, r.events, EventCommsMessage)
}

func onlyTarget(t *testing.T, ch *fakeChannel, want string) {
	t.Helper()
	sent := ch.sentMessages()
	if len(sent) != 1 || sent[0].target != want {
		t.Fatalf("%s sent %+v, want one message to %s", ch.id, sent, want)
	}
}

// Each way the manager raises an alert, after the operator and then someone
// else (or a group) wrote last.
func TestAnAlertGoesToTheOperatorWhoeverWroteLast(t *testing.T) {
	paths := []struct {
		name  string
		raise func(t *testing.T, r *alertRig)
	}{
		{"channel failure", func(t *testing.T, r *alertRig) {
			r.add(t, brokenChannel{newFakeChannel("primary", "discord")}, ChannelOptions{})
			if err := r.mgr.StartAll(r.ctx); err == nil {
				t.Fatal("the broken channel started")
			}
		}},
		{"dnd", func(t *testing.T, r *alertRig) {
			r.add(t, newFakeChannel("primary", "discord"), ChannelOptions{DND: true})
			if err := r.mgr.Send("primary", "room", "hi"); err == nil {
				t.Fatal("a DND channel sent")
			}
		}},
		{"send failure", func(t *testing.T, r *alertRig) {
			p := newFakeChannel("primary", "discord")
			p.sendErr = errors.New("timeout")
			r.add(t, p, ChannelOptions{})
			if err := r.mgr.Send("primary", "room", "hi"); err == nil {
				t.Fatal("a failing channel sent")
			}
		}},
		{"escalation on the primary", func(t *testing.T, r *alertRig) {
			if err := r.mgr.RequestEscalation("agent-main", "wa", "may I?"); err != nil {
				t.Fatal(err)
			}
		}},
		{"escalation on another channel", func(t *testing.T, r *alertRig) {
			r.add(t, newFakeChannel("primary", "discord"), ChannelOptions{DND: true}, "operator-room")
			if err := r.mgr.RequestEscalation("agent-main", "primary", "may I?"); err != nil {
				t.Fatal(err)
			}
		}},
		{"critical alert", func(t *testing.T, r *alertRig) {
			if err := r.mgr.AlertAlternative("agent-main", "", "something broke"); err != nil {
				t.Fatal(err)
			}
		}},
	}
	last := []struct{ name, chat, sender string }{
		{"an outsider", alertOutsider, "15550002222"},
		{"the operator in a group", alertGroup, "15550001111"},
	}
	for _, p := range paths {
		for _, l := range last {
			t.Run(p.name+" after "+l.name, func(t *testing.T) {
				r := newAlertRig(t)
				wa := newFakeChannel("wa", "whatsapp")
				r.add(t, wa, ChannelOptions{}, alertOperator)
				r.start(t)
				r.receive(t, wa, "in-1", alertOperator, "15550001111")
				r.receive(t, wa, "in-2", l.chat, l.sender)
				p.raise(t, r)
				onlyTarget(t, wa, alertOperator)
			})
		}
	}
}

func TestAChannelWithNoOperatorChatIsSkippedForAlerts(t *testing.T) {
	// Repeated because the manager's channel order is a map's.
	for range 10 {
		r := newAlertRig(t)
		first, second := newFakeChannel("a", "whatsapp"), newFakeChannel("b", "slack")
		r.add(t, first, ChannelOptions{})
		r.add(t, second, ChannelOptions{}, "D0123456789")
		r.start(t)
		r.receive(t, first, "in-1", alertOutsider, "15550002222")
		if err := r.mgr.RequestEscalation("agent-main", "a", "may I?"); err != nil {
			t.Fatal(err)
		}
		if got := first.sentMessages(); len(got) != 0 {
			t.Fatalf("the channel with no operator chat sent %+v", got)
		}
		onlyTarget(t, second, "D0123456789")
	}
}

func TestWithNoOperatorChatAnAlertIsAnErrorAndSendsNothing(t *testing.T) {
	r := newAlertRig(t)
	wa, other := newFakeChannel("wa", "whatsapp"), newFakeChannel("b", "slack")
	r.add(t, wa, ChannelOptions{}, "", "  ")
	r.add(t, other, ChannelOptions{})
	r.start(t)
	r.receive(t, wa, "in-1", alertOutsider, "15550002222")
	r.receive(t, other, "in-2", "someone", "someone")
	if err := r.mgr.AlertAlternative("agent-main", "", "something broke"); err == nil {
		t.Error("AlertAlternative reported success")
	}
	if err := r.mgr.RequestEscalation("agent-main", "wa", "may I?"); err == nil {
		t.Error("RequestEscalation reported success")
	}
	for _, ch := range []*fakeChannel{wa, other} {
		if got := ch.sentMessages(); len(got) != 0 {
			t.Errorf("%s sent %+v", ch.id, got)
		}
	}
}

func TestAnAlertIsRefusedForAnyoneButTheOperator(t *testing.T) {
	r := newAlertRig(t)
	wa := newFakeChannel("wa", "whatsapp")
	r.add(t, wa, ChannelOptions{}, alertOperator)
	for _, target := range []string{alertOutsider, ""} {
		if err := r.mgr.sendAlert("wa", target, "something broke"); err == nil {
			t.Errorf("an alert to %q was not refused", target)
		}
	}
	if got := wa.sentMessages(); len(got) != 0 {
		t.Fatalf("sent %+v", got)
	}
	refusals := r.logs.FilterMessage("refusing an alert to a chat that is not the operator's").All()
	if len(refusals) != 2 {
		t.Fatalf("want 2 refusals logged, got %d", len(refusals))
	}
	for _, e := range refusals {
		for _, f := range e.Context {
			if f.String == alertOutsider {
				t.Errorf("the refusal logs the chat id in %q", f.Key)
			}
		}
	}
	if err := r.mgr.sendAlert("wa", alertOperator, "something broke"); err != nil {
		t.Fatal(err)
	}
	onlyTarget(t, wa, alertOperator)
}

func TestAnOrdinaryReplyToAnOutsiderStillGoesOut(t *testing.T) {
	r := newAlertRig(t)
	wa := newFakeChannel("wa", "whatsapp")
	r.add(t, wa, ChannelOptions{}, alertOperator)
	r.start(t)
	r.receive(t, wa, "in-1", alertOutsider, "15550002222")
	if err := r.mgr.Send("wa", alertOutsider, "yes, at five"); err != nil {
		t.Fatal(err)
	}
	onlyTarget(t, wa, alertOutsider)
}

// defaulting sends any chat but "known" to its default chat; "wrote" wrote there.
type defaulting struct{ *fakeChannel }

func (defaulting) FallsBack(target string) (bool, bool) { return target != "known", target == "wrote" }

func TestAnAlertNeverFallsBackToTheDefaultChat(t *testing.T) {
	r := newAlertRig(t)
	ch := defaulting{newFakeChannel("hook", "webhook")}
	r.add(t, ch, ChannelOptions{}, "wrote", "known")
	if err := r.mgr.sendAlert("hook", "wrote", "a private matter"); err == nil || len(ch.sentMessages()) != 0 {
		t.Errorf("%v, sent %+v", err, ch.sentMessages())
	}
	if err := r.mgr.sendAlert("hook", "known", "a private matter"); err != nil {
		t.Error(err)
	}
	onlyTarget(t, ch.fakeChannel, "known")
	for target, want := range map[string]bool{"known": false, "wrote": false, "other": true} {
		if got := r.mgr.SentToDefault("hook", target); got != want {
			t.Errorf("%s: %v, want %v", target, got, want)
		}
	}
}
