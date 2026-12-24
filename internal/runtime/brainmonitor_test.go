package runtime

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/harness"
	"github.com/MelloB1989/karmax/internal/store"
)

// fakeBrainSender stands in for *harness.Supervisor: just enough to drive
// brain-monitor's health check without a real CLI process.
type fakeBrainSender struct {
	turn harness.Turn
	err  error
	// kinds records every kind the monitor asked for, so a test can assert it
	// never spends an operator-priority tier on a health check.
	kinds []string
}

func (f *fakeBrainSender) Send(ctx context.Context, key, kind, text string) (harness.Turn, error) {
	f.kinds = append(f.kinds, kind)
	return f.turn, f.err
}

type fakeOutageStore struct {
	mu   sync.Mutex
	rows map[string]store.AttentionHealth
}

func (f *fakeOutageStore) AttentionHealthDown() ([]store.AttentionHealth, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []store.AttentionHealth
	for _, r := range f.rows {
		out = append(out, r)
	}
	return out, nil
}
func (f *fakeOutageStore) PutAttentionHealth(h store.AttentionHealth) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rows[h.Component] = h
	return nil
}
func (f *fakeOutageStore) DeleteAttentionHealth(c string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.rows, c)
	return nil
}

// watchRig is a brainWatch on a fake clock, store and WhatsApp, flushing inline.
type watchRig struct {
	w      *brainWatch
	st     *fakeOutageStore
	at     time.Time
	sent   []string // confirmed sends
	tries  int
	fail   int    // sends still to fail unconfirmed
	during func() // runs while a send is in flight
}

func newWatchRig() *watchRig {
	r := &watchRig{st: &fakeOutageStore{rows: map[string]store.AttentionHealth{}}, at: time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)}
	r.w = r.watch()
	return r
}

func (r *watchRig) watch() *brainWatch {
	w := newBrainWatch(r.st, func(_ context.Context, text string) (string, error) {
		r.tries++
		if f := r.during; f != nil {
			r.during = nil
			f()
		}
		if r.fail > 0 {
			r.fail--
			return "", errors.New("wacli did not confirm the send with a message id")
		}
		r.sent = append(r.sent, text)
		return fmt.Sprintf("3EB0%d", len(r.sent)), nil
	}, nil, nil)
	w.now = func() time.Time { return r.at }
	w.kick = func() { w.flush(context.Background()) }
	return w
}

func (r *watchRig) turn(err error, after time.Duration) {
	r.at = r.at.Add(after)
	r.w.onTurn("api/summary", "summary", err)
}

var errHarness = errors.New("harness stdin closed: write |1: broken pipe")

func TestOneOutageGivesOneAlertAndOneRecovery(t *testing.T) {
	r := newWatchRig()
	for i := 0; i < 10; i++ {
		r.turn(errHarness, 30*time.Second)
	}
	if len(r.sent) != 1 {
		t.Fatalf("sent %d alerts for one outage: %q", len(r.sent), r.sent)
	}
	if !strings.Contains(r.sent[0], "broken pipe") || !strings.Contains(r.sent[0], "Claude Code") {
		t.Fatalf("the alert does not say what failed: %q", r.sent[0])
	}
	r.w.flush(context.Background()) // a monitor tick mid-outage
	for i := 0; i < 3; i++ {
		r.turn(nil, time.Minute)
	}
	r.w.flush(context.Background())
	if len(r.sent) != 2 || !strings.Contains(r.sent[1], "answering again") {
		t.Fatalf("want exactly one alert and one recovery, sent %q", r.sent)
	}
}

func TestABlipIsNotAnOutage(t *testing.T) {
	r := newWatchRig()
	for i := 0; i < 3; i++ {
		r.turn(errHarness, 5*time.Second)
	}
	r.turn(nil, time.Second)
	if r.tries != 0 {
		t.Fatalf("three failures in fifteen seconds paged the operator: %q", r.sent)
	}
}

func TestAnUnconfirmedAlertIsSentAgainAndOnlyOnceConfirmed(t *testing.T) {
	r := newWatchRig()
	r.fail = 1
	for i := 0; i < 4; i++ {
		r.turn(errHarness, 30*time.Second)
	}
	if len(r.sent) != 0 || r.tries != 1 {
		t.Fatalf("tries = %d, sent = %q", r.tries, r.sent)
	}
	r.w.flush(context.Background()) // the next tick
	r.w.flush(context.Background())
	if len(r.sent) != 1 || r.tries != 2 {
		t.Fatalf("an unconfirmed alert was not retried exactly once: tries = %d, sent = %q", r.tries, r.sent)
	}
}

func TestABrainBackWhileTheAlertIsSendingStillGetsItsRecovery(t *testing.T) {
	r := newWatchRig()
	r.w.kick = func() {} // flushes run when the test says
	for i := 0; i < 4; i++ {
		r.turn(errHarness, 30*time.Second)
	}
	r.during = func() { r.turn(nil, time.Minute) }
	r.w.flush(context.Background())
	r.w.flush(context.Background())
	if len(r.sent) != 2 || !strings.Contains(r.sent[1], "answering again") {
		t.Fatalf("the operator heard it was down and never that it was back: %q", r.sent)
	}
}

func TestNoRecoveryForAnAlertThatNeverWentOut(t *testing.T) {
	r := newWatchRig()
	r.fail = 100
	for i := 0; i < 4; i++ {
		r.turn(errHarness, 30*time.Second)
	}
	r.fail = 0
	r.turn(nil, time.Minute)
	r.w.flush(context.Background())
	if len(r.sent) != 0 {
		t.Fatalf("told the operator it recovered from an outage they never heard of: %q", r.sent)
	}
}

func TestARestartMidOutageDoesNotAlertAgain(t *testing.T) {
	r := newWatchRig()
	for i := 0; i < 4; i++ {
		r.turn(errHarness, 30*time.Second)
	}
	r.w = r.watch() // the daemon restarted; the outage is on record
	for i := 0; i < 4; i++ {
		r.turn(errHarness, 30*time.Second)
	}
	r.w.flush(context.Background())
	if len(r.sent) != 1 {
		t.Fatalf("a restart repeated the alert: %q", r.sent)
	}
	r.turn(nil, time.Minute)
	if len(r.sent) != 2 || !strings.Contains(r.sent[1], "answering again") {
		t.Fatalf("no recovery after the restart: %q", r.sent)
	}
}

// The account refusing turns is the brain being out, whatever the cause.
func TestARefusingAccountIsAnOutage(t *testing.T) {
	r := newWatchRig()
	for i := 0; i < 4; i++ {
		r.turn(harness.ErrBreakerOpen{Reason: "the account refused: rejected"}, 30*time.Second)
	}
	if len(r.sent) != 1 || !strings.Contains(r.sent[0], "the account refused: rejected") {
		t.Fatalf("sent %q", r.sent)
	}
}

func TestBusyOrAbandonedTurnsAreNotFailures(t *testing.T) {
	r := newWatchRig()
	for _, err := range []error{harness.ErrSessionBusy, harness.ErrTurnNotSent, context.Canceled,
		fmt.Errorf("%w: %w", harness.ErrSessionBusy, context.DeadlineExceeded)} {
		for i := 0; i < 3; i++ {
			r.turn(err, time.Minute)
		}
	}
	if r.tries != 0 {
		t.Fatalf("a busy session paged the operator: %q", r.sent)
	}
}

func TestTheMonitorsPingIsCountedOnce(t *testing.T) {
	r := newWatchRig()
	h := &fakeBrainSender{err: errHarness}
	for i := 0; i < 3; i++ {
		r.at = r.at.Add(10 * time.Minute)
		r.w.probe(context.Background(), h)
		r.w.onTurn(brainMonitorKey, brainMonitorKind, errHarness) // the same ping, heard through OnTurn
	}
	if len(r.sent) != 1 {
		t.Fatalf("sent %q", r.sent)
	}
	r.w.mu.Lock()
	streak := r.w.streak
	r.w.mu.Unlock()
	if streak != 3 {
		t.Fatalf("streak = %d, want each ping counted once", streak)
	}
}

func TestAnEmptyReplyIsAFailure(t *testing.T) {
	r := newWatchRig()
	h := &fakeBrainSender{turn: harness.Turn{Text: "  "}}
	for i := 0; i < 3; i++ {
		r.at = r.at.Add(10 * time.Minute)
		r.w.probe(context.Background(), h)
	}
	if len(r.sent) != 1 {
		t.Fatalf("sent %q", r.sent)
	}
}

// The health check must never spend an operator-priority kind — that would
// bill a person's own conversation quota for a background health check.
func TestBrainMonitorPingsOnTheCheapestKind(t *testing.T) {
	r := newWatchRig()
	h := &fakeBrainSender{turn: harness.Turn{Text: "OK"}}
	r.w.probe(context.Background(), h)
	if len(h.kinds) != 1 {
		t.Fatalf("Send called %d times, want 1", len(h.kinds))
	}
	for _, operatorKind := range []string{"chat", "agent", "task"} {
		if h.kinds[0] == operatorKind {
			t.Fatalf("kind = %q, must not be the operator-priority kind %q", h.kinds[0], operatorKind)
		}
	}
}

func TestOnlyASendWithAMessageIDIsConfirmed(t *testing.T) {
	if id, err := sentMessageID([]byte(`{"ok": true, "resolved_to": {"jid": "x"}, "message": {"id": "3EB0AAA"}}`)); err != nil || id != "3EB0AAA" {
		t.Fatalf("id = %q, err = %v", id, err)
	}
	for _, answer := range []string{`{"ok": true}`, `{"ok": false, "error": "not connected"}`, ``, `sent`} {
		if _, err := sentMessageID([]byte(answer)); err == nil {
			t.Fatalf("%q was taken as a confirmed send", answer)
		}
	}
}

// An outage the agent told the operator of itself, with what waits for it, is
// not told a second time from here: not its beginning, and not its end.
func TestAnOutageTheAgentToldOfIsNotToldTwice(t *testing.T) {
	for name, c := range map[string]struct {
		before, after bool // the agent has told of it when it is noticed here, and when it ends
		want          int
	}{
		"it has not":                   {false, false, 2},
		"it has":                       {true, true, 0},
		"its outage ended just before": {true, false, 0},
		"it told later":                {false, true, 1},
	} {
		t.Run(name, func(t *testing.T) {
			r := newWatchRig()
			told := c.before
			r.w.covered = func() bool { return told }
			for range 5 {
				r.turn(errHarness, 30*time.Second)
			}
			told = c.after
			r.turn(nil, time.Minute)
			r.w.flush(context.Background())
			if len(r.sent) != c.want {
				t.Fatalf("sent %q", r.sent)
			}
			told = false
			for range 5 {
				r.turn(errHarness, 30*time.Second)
			}
			if len(r.sent) != c.want+1 {
				t.Fatalf("the next outage: sent %q", r.sent)
			}
		})
	}
}

// The first turn that works after one that failed is news for whoever waits.
func TestTheBrainsRecoveryIsPassedOn(t *testing.T) {
	r := newWatchRig()
	back := make(chan bool, 10)
	r.w.onBack = func() { back <- true }
	r.turn(nil, time.Second)
	r.turn(errHarness, time.Second)
	r.turn(nil, time.Second)
	r.turn(nil, time.Second)
	select {
	case <-back:
	case <-time.After(5 * time.Second):
		t.Fatal("nobody was told")
	}
	time.Sleep(20 * time.Millisecond)
	if len(back) != 0 {
		t.Fatal("told again of the same recovery")
	}
}
