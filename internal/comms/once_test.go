package comms

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

func onceManager(t *testing.T) (*Manager, *store.Store, string) {
	t.Helper()
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "1")
	path := filepath.Join(t.TempDir(), "karmax.db")
	s, err := store.New(path, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return NewManager(bus.NewLog(s, store.DefaultWorkspace, zap.NewNop()), s, zap.NewNop()), s, path
}

var mail = Outgoing{Service: "gmail", Account: "me@example.com", Target: "ana@example.com", Text: "The figures are attached."}

// A message sent once is refused the second time, by a retry, a re-run turn
// or a second agent alike; a different message to the same person is not.
func TestAMessageIsSentOnce(t *testing.T) {
	m, _, _ := onceManager(t)
	ctx := context.Background()
	p, err := m.Begin(ctx, mail)
	if err != nil {
		t.Fatal(err)
	}
	p.Done(nil)
	if _, err := m.Begin(ctx, mail); !errors.Is(err, ErrDuplicateSend) {
		t.Fatalf("second send: %v, want ErrDuplicateSend", err)
	}
	other := mail
	other.Text = "Thanks, see you Monday."
	if p, err := m.Begin(ctx, other); err != nil {
		t.Fatalf("a different message: %v", err)
	} else {
		p.Done(nil)
	}
}

// Two callers racing with the same message: one sends, the other is refused.
func TestTwoAgentsDoingTheSameStepSendOnce(t *testing.T) {
	m, _, _ := onceManager(t)
	p, err := m.Begin(context.Background(), mail)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Begin(context.Background(), mail); !errors.Is(err, ErrDuplicateSend) {
		t.Fatalf("while the first is in flight: %v, want ErrDuplicateSend", err)
	}
	p.Done(nil)
}

// A send that failed for certain may be tried again.
func TestAFailedSendMayBeRetried(t *testing.T) {
	m, _, _ := onceManager(t)
	p, _ := m.Begin(context.Background(), mail)
	p.Done(ErrRejected)
	p, err := m.Begin(context.Background(), mail)
	if err != nil {
		t.Fatalf("retry after a failure: %v", err)
	}
	p.Done(nil)
}

// A send whose outcome is unknown is never repeated blindly: without a way to
// look it up, the caller is told plainly; with one, the provider decides.
func TestAnUnknownOutcomeIsNeverResentBlindly(t *testing.T) {
	m, _, _ := onceManager(t)
	p, _ := m.Begin(context.Background(), mail)
	p.Done(ErrUnknownOutcome)
	if _, err := m.Begin(context.Background(), mail); !errors.Is(err, ErrUnknownOutcome) {
		t.Fatalf("resend without a lookup: %v, want ErrUnknownOutcome", err)
	}
	looked := mail
	looked.Check = func(context.Context, time.Time) (bool, error) { return false, nil }
	if _, err := m.Begin(context.Background(), looked); !errors.Is(err, ErrUnknownOutcome) {
		t.Fatalf("resend within the provider's limit: %v, want ErrUnknownOutcome", err)
	}
	pastTheWire(t, m.store)
	looked.Check = func(context.Context, time.Time) (bool, error) { return true, nil }
	if _, err := m.Begin(context.Background(), looked); !errors.Is(err, ErrDuplicateSend) {
		t.Fatalf("resend the provider has: %v, want ErrDuplicateSend", err)
	}

	m2, _, _ := onceManager(t)
	p, _ = m2.Begin(context.Background(), mail)
	p.Done(ErrUnknownOutcome)
	pastTheWire(t, m2.store)
	looked.Check = func(context.Context, time.Time) (bool, error) { return false, nil }
	p, err := m2.Begin(context.Background(), looked)
	if err != nil {
		t.Fatalf("resend the provider does not have: %v", err)
	}
	p.Done(nil)
}

// A crash between writing the send down and hearing back leaves it pending,
// which after a restart counts as unknown.
func TestACrashMidSendIsUnknownAfterARestart(t *testing.T) {
	m, s, path := onceManager(t)
	if _, err := m.Begin(context.Background(), mail); err != nil {
		t.Fatal(err)
	} // never Done: the process died here
	s.Close()
	s2, err := store.New(path, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	m2 := NewManager(bus.NewLog(s2, store.DefaultWorkspace, zap.NewNop()), s2, zap.NewNop())
	if _, err := m2.Begin(context.Background(), mail); !errors.Is(err, ErrUnknownOutcome) {
		t.Fatalf("after a crash mid-send: %v, want ErrUnknownOutcome", err)
	}
}

// A turn's sends are written down under its id before the provider is called.
func TestATurnsSendsAreRecordedUnderItsID(t *testing.T) {
	m, _, _ := onceManager(t)
	p, err := m.Begin(WithTurn(context.Background(), "turn-7"), mail)
	if err != nil {
		t.Fatal(err)
	}
	got := m.SendsOfTurn("turn-7")
	if len(got) != 1 || got[0].State != SendPending || got[0].Target != mail.Target {
		t.Fatalf("before the provider answers: %+v", got)
	}
	p.Done(nil)
	if got := m.SendsOfTurn("turn-7"); len(got) != 1 || got[0].State != SendSent {
		t.Fatalf("after: %+v", got)
	}
}

// Off, nothing changes: the same message goes through every time.
func TestWithTheSwitchOffEverySendGoesThrough(t *testing.T) {
	m, _, _ := onceManager(t)
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "")
	for i := 0; i < 2; i++ {
		p, err := m.Begin(context.Background(), mail)
		if err != nil {
			t.Fatalf("send %d: %v", i+1, err)
		}
		p.Done(nil)
	}
}

// The package's Begin reaches the manager, so a tool that does not hold one
// is guarded the same way.
func TestThePackageBeginUsesTheManager(t *testing.T) {
	onceManager(t)
	p, err := Begin(context.Background(), mail)
	if err != nil {
		t.Fatal(err)
	}
	p.Done(nil)
	if _, err := Begin(context.Background(), mail); !errors.Is(err, ErrDuplicateSend) {
		t.Fatalf("second send through the package: %v", err)
	}
}

// threadedFake is a channel that posts in threads, as Slack and Google Chat do.
type threadedFake struct {
	*fakeChannel
	posts int
}

func (f *threadedFake) PostThread(_ context.Context, target, thread, text string) (string, error) {
	f.posts++
	return thread, nil
}

// Through the manager: a timed-out send is not repeated after a restart, a
// thread post and a file go through the same guard.
func TestEveryManagerPathGoesThroughTheGuard(t *testing.T) {
	m, _, _ := onceManager(t)
	ch := newFakeChannel("wa", "whatsapp")
	if err := m.Register(ch, "agent"); err != nil {
		t.Fatal(err)
	}
	ch.sendErr = ErrUnknownOutcome
	if err := m.SendFrom("loop", "wa", "chat-1", "The report is ready."); !errors.Is(err, ErrUnknownOutcome) {
		t.Fatalf("first send: %v", err)
	}
	ch.sendErr = nil
	if err := m.SendFrom("loop", "wa", "chat-1", "The report is ready."); !errors.Is(err, ErrUnknownOutcome) {
		t.Fatalf("resend after an unknown outcome: %v, want ErrUnknownOutcome", err)
	}
	if len(ch.sent) != 0 {
		t.Fatalf("resent blindly: %+v", ch.sent)
	}

	th := &threadedFake{fakeChannel: newFakeChannel("sl", "slack")}
	if err := m.Register(th, "agent"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		_, _, _ = m.PostThreadID(context.Background(), "sl", "C1", "T1", "Still waiting on the invoice.")
	}
	if th.posts != 1 {
		t.Fatalf("thread post went out %d times, want once", th.posts)
	}

	path := filepath.Join(t.TempDir(), "deck.pdf")
	if err := os.WriteFile(path, []byte("deck"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.SendFile("task", "wa", "chat-1", path); err != nil {
		t.Fatal(err)
	}
	if err := m.SendFile("task", "wa", "chat-1", path); !errors.Is(err, ErrDuplicateSend) {
		t.Fatalf("same file twice: %v, want ErrDuplicateSend", err)
	}
}

type netTimeout struct{}

func (netTimeout) Error() string   { return "i/o timeout" }
func (netTimeout) Timeout() bool   { return true }
func (netTimeout) Temporary() bool { return true }

// Guarded runs a path's send under the guard: a network timeout leaves the
// outcome unknown, so the same send is not made again blindly.
func TestAGuardedSendThatTimedOutIsNotResent(t *testing.T) {
	m, _, _ := onceManager(t)
	defaultManager.Store(m)
	calls := 0
	send := func(context.Context) error { calls++; return fmt.Errorf("post: %w", netTimeout{}) }
	if err := Guarded(context.Background(), mail, send); err == nil {
		t.Fatal("the timeout was not returned")
	}
	if err := Guarded(context.Background(), mail, send); !errors.Is(err, ErrUnknownOutcome) {
		t.Fatalf("second try: %v, want ErrUnknownOutcome", err)
	}
	if calls != 1 {
		t.Fatalf("the provider was called %d times, want once", calls)
	}
}
