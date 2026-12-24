package comms

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// Sends that only look alike go out: one text in two threads of a chat, an
// updated file under its old name, an occurrence named by its own key. The
// same file again, and the same post in one thread without a key, do not.
func TestOnlyTheSameSendIsRefused(t *testing.T) {
	m, _, _ := onceManager(t)
	th := &threadedFake{fakeChannel: newFakeChannel("sl", "slack")}
	if err := m.Register(th, "agent"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	post := func(ctx context.Context, thread string) error {
		_, err := m.PostThread(ctx, "sl", "C1", thread, "still waiting for approval")
		return err
	}
	if err := post(ctx, "th1"); err != nil {
		t.Fatal(err)
	}
	if err := post(ctx, "th2"); err != nil {
		t.Fatalf("the same words in another thread: %v", err)
	}
	if err := post(ctx, "th1"); !errors.Is(err, ErrDuplicateSend) {
		t.Fatalf("the same post in one thread again: %v, want ErrDuplicateSend", err)
	}
	if err := post(WithSendKey(ctx, "reminder-2"), "th1"); err != nil {
		t.Fatalf("a reminder named by its own key: %v", err)
	}

	dir := t.TempDir()
	write := func(body string) string {
		p := filepath.Join(dir, "northwind-quarterly-revenue-forecast-europe-summary.pdf")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if err := m.SendFile("", "sl", "C1", write("v1")); err != nil {
		t.Fatal(err)
	}
	if err := m.SendFile("", "sl", "C1", write("v2")); err != nil {
		t.Fatalf("an updated file under its old name: %v", err)
	}
	if err := m.SendFile("", "sl", "C1", write("v2")); !errors.Is(err, ErrDuplicateSend) {
		t.Fatalf("the same file again: %v, want ErrDuplicateSend", err)
	}
}

// slowChannel holds every send at the provider until let go.
type slowChannel struct {
	*fakeChannel
	at, release chan struct{}
}

func (f *slowChannel) Send(ctx context.Context, target, text string) error {
	f.at <- struct{}{}
	<-f.release
	return f.fakeChannel.Send(ctx, target, text)
}

// Two processes over one database send the same message at once: the claim
// is in the database, so only one reaches the provider.
func TestTwoProcessesSendOnce(t *testing.T) {
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "1")
	path := filepath.Join(t.TempDir(), "k.db")
	f := &slowChannel{fakeChannel: newFakeChannel("wa", "whatsapp"), at: make(chan struct{}, 2), release: make(chan struct{})}
	var ms []*Manager
	for i := 0; i < 2; i++ {
		s, err := store.New(path, zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		m := NewManager(bus.NewLog(s, store.DefaultWorkspace, zap.NewNop()), s, zap.NewNop())
		if err := m.Register(f, "agent"); err != nil {
			t.Fatal(err)
		}
		ms = append(ms, m)
	}
	errs := make(chan error, 2)
	go func() { errs <- ms[0].Send("wa", "C1", "your order shipped") }()
	<-f.at
	go func() { errs <- ms[1].Send("wa", "C1", "your order shipped") }()
	select {
	case <-f.at:
		t.Fatal("the second process reached the provider while the first was sending")
	case err := <-errs:
		if err == nil {
			t.Fatal("the second process sent")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the second process neither sent nor refused")
	}
	close(f.release)
	if err := <-errs; err != nil {
		t.Fatal(err)
	}
	if len(f.sent) != 1 {
		t.Fatalf("sent %d times, want once", len(f.sent))
	}
}

// An unknown outcome is never resent by time alone: when the sent-message
// window has passed, the send is still refused, and the operator is told.
func TestAnUnknownOutcomeOutlivesTheWindow(t *testing.T) {
	m, s, _ := onceManager(t)
	ch := newFakeChannel("wa", "whatsapp")
	if err := m.Register(ch, "agent"); err != nil {
		t.Fatal(err)
	}
	ch.sendErr = ErrUnknownOutcome
	_ = m.Send("wa", "C1", "your order shipped")
	ch.sendErr = nil
	if err := s.KVClearGroup(sendsGroup); err != nil { // the window's entries lapse
		t.Fatal(err)
	}
	if err := m.Send("wa", "C1", "your order shipped"); !errors.Is(err, ErrUnknownOutcome) {
		t.Fatalf("after the window: %v, want ErrUnknownOutcome", err)
	}
	// Long after: still refused, and the operator is told once.
	rows, _ := s.KVList(unsettledGroup)
	if len(rows) != 1 {
		t.Fatalf("%d unsettled sends, want 1", len(rows))
	}
	r := mustRecord(t, rows[0].Value)
	r.At = time.Now().Add(-unknownKeep - time.Hour)
	_ = s.KVSet(unsettledGroup, rows[0].Key, mustJSON(t, r), 0)
	if err := m.Send("wa", "C1", "your order shipped"); !errors.Is(err, ErrUnknownOutcome) {
		t.Fatalf("long after: %v, want ErrUnknownOutcome", err)
	}
	rows, _ = s.KVList(unsettledGroup)
	if len(rows) != 1 || !mustRecord(t, rows[0].Value).Told {
		t.Fatalf("the operator was not marked told: %+v", rows)
	}
	if len(ch.sent) != 0 {
		t.Fatalf("resent blindly: %+v", ch.sent)
	}
}

// A message the old binary stored under its bare id, redelivered after the
// update, is known; messages the new binary stores keep one copy per account.
func TestARedeliveryAcrossTheUpdateIsKnown(t *testing.T) {
	chs, s, _ := accountsManager(t, false, "acct-a", "acct-b")
	sent := time.Now().Add(-time.Minute)
	if err := s.SaveChannelMessage(store.StoredChannelMessage{ID: "p1", ChannelID: "C1", ChannelType: "slack",
		Direction: string(Inbound), Content: "hi", CreatedAt: sent}); err != nil {
		t.Fatal(err)
	}
	before := inboundEvents(t, s)
	_ = handledBy(chs[0], Message{ID: "p1", ChannelID: "C1", Direction: Inbound, Content: "hi", Timestamp: sent})
	if n := inboundEvents(t, s) - before; n != 0 {
		t.Fatalf("a message stored before the update ran %d more turns, want 0", n)
	}
	for _, ch := range chs {
		_ = handledBy(ch, Message{ID: "p2", ChannelID: "C1", Direction: Inbound, Content: "hi", Timestamp: sent})
	}
	if n := inboundEvents(t, s) - before; n != 2 {
		t.Fatalf("a message both accounts got after the update ran %d turns, want 2", n)
	}
}

func mustRecord(t *testing.T, raw string) SendRecord {
	t.Helper()
	var r SendRecord
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// An unsettled send is not kept for ever: its entry expires 30 days after
// the send, and the store's purge then removes it.
func TestAnUnsettledSendIsClosedAfterThirtyDays(t *testing.T) {
	m, s, _ := onceManager(t)
	ch := newFakeChannel("wa", "whatsapp")
	if err := m.Register(ch, "agent"); err != nil {
		t.Fatal(err)
	}
	ch.sendErr = ErrUnknownOutcome
	_ = m.Send("wa", "C1", "your order shipped")
	rows, _ := s.KVList(unsettledGroup)
	if len(rows) != 1 || rows[0].ExpiresAt == nil {
		t.Fatalf("unsettled entries %+v, want one that expires", rows)
	}
	if left := time.Until(*rows[0].ExpiresAt); left < 29*24*time.Hour || left > 31*24*time.Hour {
		t.Fatalf("expires in %v, want about 30 days", left)
	}
	if got := keptFor(time.Now().Add(-40 * 24 * time.Hour)); got != time.Minute {
		t.Fatalf("a send 40 days old is kept %v more, want a minute", got)
	}
}
