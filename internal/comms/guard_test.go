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

// An unknown outcome is never resent by time alone: its entry outlives the
// sent-message window by far, and the operator is told by the sweep, once,
// with a notice that failed tried again.
func TestAnUnknownOutcomeOutlivesTheWindow(t *testing.T) {
	m, s, _ := onceManager(t)
	ch := newFakeChannel("wa", "whatsapp")
	if err := m.Register(ch, "agent"); err != nil {
		t.Fatal(err)
	}
	m.SetOperatorChats("wa", []string{"operator-chat"})
	ch.sendErr = ErrUnknownOutcome
	_ = m.Send("wa", "C1", "your order shipped")
	if err := m.Send("wa", "C1", "your order shipped"); !errors.Is(err, ErrUnknownOutcome) {
		t.Fatalf("again: %v, want ErrUnknownOutcome", err)
	}
	rows, _ := s.KVList(sendsGroup)
	if len(rows) != 1 || rows[0].ExpiresAt == nil || time.Until(*rows[0].ExpiresAt) < 29*24*time.Hour {
		t.Fatalf("entry %+v, want one kept about 30 days", rows)
	}
	ch.sendErr = errors.New("the operator's channel is down")
	pastTheWire(t, s)
	rows, _ = s.KVList(sendsGroup)
	m.SweepUnknown() // the notice fails: not marked told
	if mustRecord(t, rows[0].Value).Told {
		t.Fatal("marked told before any notice")
	}
	if r, _ := m.ledger(rows[0].Key); r.Told {
		t.Fatal("a failed notice was marked delivered")
	}
	ch.sendErr = nil
	m.SweepUnknown()
	m.SweepUnknown()
	notices := 0
	for _, sm := range ch.sent {
		if sm.target == "operator-chat" {
			notices++
		} else {
			t.Fatalf("resent blindly: %+v", sm)
		}
	}
	if notices != 1 {
		t.Fatalf("%d notices, want one", notices)
	}
	if r, _ := m.ledger(rows[0].Key); !r.Told || r.State != SendUnknown {
		t.Fatalf("entry %+v, want unknown and told", r)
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

// pastTheWire moves every send in the ledger to before the provider's limit.
func pastTheWire(t *testing.T, s *store.Store) {
	t.Helper()
	rows, err := s.KVList(sendsGroup)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		r := mustRecord(t, row.Value)
		r.At, r.WireAt = r.At.Add(-2*wireLimit), r.wireAt().Add(-2*wireLimit)
		if err := s.KVSet(sendsGroup, row.Key, mustJSON(t, r), time.Hour); err != nil {
			t.Fatal(err)
		}
	}
}
