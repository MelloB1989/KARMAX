package comms

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// pausingChan pauses before its wire, as a paced channel does, and checks
// the claim there, as Pacer.Deliver does.
type pausingChan struct {
	*fakeChannel
	in, resume chan struct{}
}

func (f *pausingChan) Send(ctx context.Context, target, text string) error {
	f.in <- struct{}{}
	<-f.resume
	if err := AtWire(ctx); err != nil {
		return err
	}
	return f.fakeChannel.Send(ctx, target, text)
}

func (f *pausingChan) SentSince(context.Context, string, string, time.Time) (bool, error) {
	return len(f.sentSnapshot()) > 0, nil
}

// elapsed makes every check at the wire see mono and wall since the mark.
func elapsed(t *testing.T, mono, wall time.Duration) {
	t.Helper()
	was := sinceMarked
	sinceMarked = func(time.Time) (time.Duration, time.Duration) { return mono, wall }
	t.Cleanup(func() { sinceMarked = was })
}

func operatorOf(t *testing.T, m *Manager) *fakeChannel {
	t.Helper()
	op := newFakeChannel("op", "slack")
	if err := m.Register(op, "agent"); err != nil {
		t.Fatal(err)
	}
	m.SetOperatorChats("op", []string{"D0123456789"})
	return op
}

// A run that paused after marking its send, while another took the send
// over, does not send it too: the claim is checked at the wire.
func TestAPausedRunDoesNotSendWhatWasTakenOver(t *testing.T) {
	a, b, s := twoRuns(t)
	shared := newFakeChannel("wa", "whatsapp")
	ca := &pausingChan{shared, make(chan struct{}, 1), make(chan struct{})}
	cb := &pausingChan{shared, make(chan struct{}, 1), make(chan struct{})}
	close(cb.resume)
	_ = a.Register(ca, "agent")
	_ = b.Register(cb, "agent")
	elapsed(t, time.Minute, time.Minute)
	done := make(chan error, 1)
	go func() { done <- a.Send("wa", "C1", "your order shipped") }()
	<-ca.in
	endRun(t, s, a)
	pastTheWire(t, s)
	if err := b.Send("wa", "C1", "your order shipped"); err != nil {
		t.Fatalf("the run that took over: %v", err)
	}
	<-cb.in
	close(ca.resume)
	if err := <-done; !errors.Is(err, ErrDuplicateSend) {
		t.Errorf("the paused run: %v, want ErrDuplicateSend", err)
	}
	if n := len(shared.sentSnapshot()); n != 1 {
		t.Errorf("went out %d times", n)
	}
}

// A run that lost a little time (its clock ran ahead of its monotonic one)
// claims the send again at the wire, and the provider's limit starts anew.
func TestARunThatLostAMomentClaimsAgain(t *testing.T) {
	a, _, s := twoRuns(t)
	ch := &pausingChan{newFakeChannel("wa", "whatsapp"), make(chan struct{}, 1), make(chan struct{})}
	_ = a.Register(ch, "agent")
	done := make(chan error, 1)
	go func() { done <- a.Send("wa", "C1", "your order shipped") }()
	<-ch.in
	before := ledgerRecord(t, s)
	elapsed(t, time.Second, 40*time.Second)
	close(ch.resume)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	after := ledgerRecord(t, s)
	if after.Claim == before.Claim || !after.WireAt.After(before.WireAt) {
		t.Errorf("not claimed again: %+v → %+v", before, after)
	}
	if len(ch.sentSnapshot()) != 1 {
		t.Error("not sent")
	}
}

// A run that lost the provider's limit gives up: nothing went out, so the
// send is cleared and may be made again.
func TestARunThatLostTooMuchGivesUp(t *testing.T) {
	a, _, s := twoRuns(t)
	ch := &pausingChan{newFakeChannel("wa", "whatsapp"), make(chan struct{}, 1), make(chan struct{})}
	_ = a.Register(ch, "agent")
	done := make(chan error, 1)
	go func() { done <- a.Send("wa", "C1", "your order shipped") }()
	<-ch.in
	elapsed(t, time.Second, wireLimit+time.Minute)
	close(ch.resume)
	if err := <-done; err == nil || !errors.Is(err, errAbandoned) {
		t.Fatalf("got %v, want the send abandoned", err)
	}
	if len(ch.sentSnapshot()) != 0 {
		t.Error("sent after losing the limit")
	}
	if rows, _ := s.KVList(sendsGroup); len(rows) != 0 {
		t.Errorf("an abandoned send left %d entries", len(rows))
	}
}

// ledgerRecord is the ledger's one entry.
func ledgerRecord(t *testing.T, s *store.Store) SendRecord {
	t.Helper()
	rows, err := s.KVList(sendsGroup)
	if err != nil || len(rows) != 1 {
		t.Fatalf("ledger: %d entries, %v", len(rows), err)
	}
	var r SendRecord
	if err := json.Unmarshal([]byte(rows[0].Value), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

// The ledger would not take a send's unknown outcome: it is kept here,
// written by the next sweep, and the operator is told once the limit passed.
func TestAnOutcomeTheLedgerWouldNotTakeIsWrittenAndTold(t *testing.T) {
	a, _, s := twoRuns(t)
	op := operatorOf(t, a)
	tries := ledgerTries
	ledgerTries = []time.Duration{0, 0}
	t.Cleanup(func() { ledgerTries = tries })
	p, err := a.Begin(context.Background(), owed)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Sending(); err != nil {
		t.Fatal(err)
	}
	lock := `CREATE TRIGGER lk BEFORE UPDATE ON kv_memory WHEN NEW.grp='comms.sends' BEGIN SELECT RAISE(FAIL,'database is locked'); END`
	if _, err := s.DB().Exec(lock); err != nil {
		t.Fatal(err)
	}
	p.Done(ErrUnknownOutcome)
	if ledgerRecord(t, s).State != SendPending {
		t.Fatal("the lock did not hold")
	}
	// Still locked, and the limit passed: told from memory.
	a.unsettledMu.Lock()
	for k, u := range a.unsettled {
		u.record.At, u.record.WireAt = u.record.At.Add(-2*wireLimit), u.record.WireAt.Add(-2*wireLimit)
		a.unsettled[k] = u
	}
	a.unsettledMu.Unlock()
	a.SweepUnknown()
	if n := len(op.sentSnapshot()); n != 1 {
		t.Fatalf("told %d times while the ledger is locked", n)
	}
	a.SweepUnknown()
	if n := len(op.sentSnapshot()); n != 1 {
		t.Errorf("told %d times, want once", n)
	}
	// Unlocked: the next sweep writes it down, as told, and says nothing more.
	if _, err := s.DB().Exec(`DROP TRIGGER lk`); err != nil {
		t.Fatal(err)
	}
	a.SweepUnknown()
	if r := ledgerRecord(t, s); r.State != SendUnknown || !r.Told {
		t.Errorf("ledger after the lock: %+v", r)
	}
	if n := len(op.sentSnapshot()); n != 1 {
		t.Errorf("told %d times, want once", n)
	}
	if _, err := a.Begin(context.Background(), owed); !errors.Is(err, ErrUnknownOutcome) {
		t.Errorf("sending it again: %v, want ErrUnknownOutcome", err)
	}
}

// A run that claimed a send and died before the provider sent nothing: the
// operator is told it was not sent, once, and it may be sent again.
func TestAClaimNeverSentIsToldAsNotSent(t *testing.T) {
	a, b, s := twoRuns(t)
	op := operatorOf(t, b)
	if _, err := a.Begin(context.Background(), owed); err != nil {
		t.Fatal(err)
	}
	endRun(t, s, a)
	b.SweepUnknown()
	if n := len(op.sentSnapshot()); n != 0 {
		t.Fatalf("told within the limit: %d", n)
	}
	pastTheWire(t, s)
	b.SweepUnknown()
	b.SweepUnknown()
	sent := op.sentSnapshot()
	if len(sent) != 1 || !strings.Contains(sent[0].content, "was not sent") {
		t.Fatalf("notices: %+v", sent)
	}
	if strings.Contains(sent[0].content, "may or may not") {
		t.Errorf("a send never made is told as unknown: %q", sent[0].content)
	}
	if _, err := b.Begin(context.Background(), owed); err != nil {
		t.Errorf("sending it again: %v", err)
	}
}
