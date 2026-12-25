package comms

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// A run that slept with its claim, or whose clock jumped, finds it taken
// over when it wakes: it is not told to send.
func TestASleptRunDoesNotSendAClaimTakenOver(t *testing.T) {
	a, b, s := twoRuns(t)
	pa, err := a.Begin(context.Background(), owed)
	if err != nil {
		t.Fatal(err)
	}
	endRun(t, s, a) // asleep: its entry lapsed
	pb, err := b.Begin(context.Background(), owed)
	if err != nil {
		t.Fatalf("the claim of a lapsed run was not taken over: %v", err)
	}
	a.beat() // awake again
	if err := pa.Sending(); err == nil {
		t.Error("the run whose claim was taken over is told to send: sent twice")
	}
	if err := pb.Sending(); err != nil {
		t.Errorf("the run that took the claim over: %v", err)
	}
}

// A run that marks its send as at the provider just as another takes over
// its claim: the one who read the claim before the mark cannot take it.
func TestTheMarkAtTheProviderChangesTheClaim(t *testing.T) {
	a, _, s := twoRuns(t)
	pa, err := a.Begin(context.Background(), owed)
	if err != nil {
		t.Fatal(err)
	}
	before := pa.record.Claim
	if err := pa.Sending(); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.KVReplaceIf(sendsGroup, pa.key, before, "{}", time.Hour); ok {
		t.Error("a claim read before the send reached the provider still takes it")
	}
}

// A run that lapses while at the provider leaves its send unknown until the
// provider's limit has passed, even when the provider says it has nothing
// yet; then the provider decides.
func TestASendAtTheProviderIsNotFreeUntilItsLimit(t *testing.T) {
	a, b, s := twoRuns(t)
	o := owed
	o.Check = func(context.Context, time.Time) (bool, error) { return false, nil }
	pa, err := a.Begin(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if err := pa.Sending(); err != nil {
		t.Fatal(err)
	}
	endRun(t, s, a)
	if _, err := b.Begin(context.Background(), o); !errors.Is(err, ErrUnknownOutcome) {
		t.Fatalf("while the call may be open: %v, want ErrUnknownOutcome", err)
	}
	pastTheWire(t, s)
	if _, err := b.Begin(context.Background(), o); err != nil {
		t.Fatalf("after the limit, the provider has nothing: %v, want sent", err)
	}
}

// otherRun writes a run's entry as one on this host would.
func otherRun(t *testing.T, s *store.Store, id string, r runInfo) {
	t.Helper()
	if err := s.KVSet(runsGroup, id, mustJSON(t, r), time.Hour); err != nil {
		t.Fatal(err)
	}
}

// ownedBy hands the ledger's one claim to a run.
func ownedBy(t *testing.T, s *store.Store, id string) {
	t.Helper()
	rows, _ := s.KVList(sendsGroup)
	if len(rows) != 1 {
		t.Fatalf("%d ledger entries, want one", len(rows))
	}
	r := mustRecord(t, rows[0].Value)
	r.Owner = id
	if err := s.KVSet(sendsGroup, rows[0].Key, mustJSON(t, r), time.Hour); err != nil {
		t.Fatal(err)
	}
}

// A run's process decides only when its entry names this boot and this PID
// namespace and the process that started then: a PID alone never does.
func TestWhenAProcessDecidesARun(t *testing.T) {
	me := thisProcess()
	if me.Boot == "" || me.NS == "" || me.Start == "" {
		t.Skip("this system cannot name a process")
	}
	gone := exec.Command("true")
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}
	parent, _ := processStart(os.Getppid())
	for name, c := range map[string]struct {
		r     runInfo
		taken bool
	}{
		"this process under another run (a restart that kept its PID)": {runInfo{PID: me.PID, Boot: me.Boot, NS: me.NS, Start: me.Start}, true},
		"a process that has ended":                                     {runInfo{PID: gone.Process.Pid, Boot: me.Boot, NS: me.NS}, true},
		"a reused PID: another process started at another time":        {runInfo{PID: os.Getppid(), Boot: me.Boot, NS: me.NS, Start: parent + "0"}, true},
		"a live process": {runInfo{PID: os.Getppid(), Boot: me.Boot, NS: me.NS, Start: parent}, false},
		"another PID namespace (a container sharing the host name)": {runInfo{PID: gone.Process.Pid, Boot: me.Boot, NS: "pid:[1]"}, false},
		"another boot": {runInfo{PID: gone.Process.Pid, Boot: "another", NS: me.NS}, false},
		"a PID alone":  {runInfo{Host: "pc2", PID: gone.Process.Pid}, false},
	} {
		a, b, s := twoRuns(t)
		if _, err := a.Begin(context.Background(), owed); err != nil {
			t.Fatal(err)
		}
		ownedBy(t, s, "otherrun")
		otherRun(t, s, "otherrun", c.r)
		_, err := b.Begin(context.Background(), owed)
		if (err == nil) != c.taken {
			t.Errorf("%s: taken over %v, want %v (%v)", name, err == nil, c.taken, err)
		}
	}
}

// Two managers in one process share its PID; each lives while it runs.
func TestTwoRunsInOneProcess(t *testing.T) {
	a, b, _ := twoRuns(t)
	if _, err := a.Begin(context.Background(), owed); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Begin(context.Background(), owed); !errors.Is(err, ErrUnknownOutcome) {
		t.Fatalf("a live run in this process lost its claim: %v", err)
	}
}

// A run whose entry cannot be read keeps its claim: it may be alive.
func TestAnUnreadableRunKeepsItsClaim(t *testing.T) {
	a, b, s := twoRuns(t)
	if _, err := a.Begin(context.Background(), owed); err != nil {
		t.Fatal(err)
	}
	ownedBy(t, s, "otherrun")
	if err := s.KVSet(runsGroup, "otherrun", "{not json", time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Begin(context.Background(), owed); !errors.Is(err, ErrUnknownOutcome) {
		t.Fatalf("an unreadable run's claim was taken: %v", err)
	}
}

// shortRuns makes runs started from now beat and sweep fast.
func shortRuns(t *testing.T) {
	beat, lapse, sweep := runBeat, runLapse, sweepEvery
	runBeat, runLapse, sweepEvery = 300*time.Millisecond, 2*time.Second, 300*time.Millisecond
	t.Cleanup(func() { runBeat, runLapse, sweepEvery = beat, lapse, sweep })
}

// runWrittenAt is when the run's ledger entry was last written, and whether it
// is there at all.
func runWrittenAt(t *testing.T, s *store.Store, id string) (time.Time, bool) {
	t.Helper()
	es, err := s.KVList(runsGroup)
	if err != nil {
		t.Fatalf("list runs: %v", err)
	}
	for _, e := range es {
		if e.Key == id {
			return e.UpdatedAt, true
		}
	}
	return time.Time{}, false
}

// A live run renews its entry, so it outlives its lapse.
func TestARunRenewsItsEntry(t *testing.T) {
	shortRuns(t)
	a, _, s := twoRuns(t)
	id := a.runID()
	first, ok := runWrittenAt(t, s, id)
	if !ok {
		t.Fatal("a live run wrote no entry")
	}
	// Wait for a renewal to land — a write later than the first — rather than
	// for the entry to be present at one exact moment past its lapse, which a
	// beat delayed under load would fail. A run that stopped renewing never
	// writes again, so this times out for it.
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if at, ok := runWrittenAt(t, s, id); ok && at.After(first) {
			return
		}
	}
	t.Fatal("a live run's entry was not renewed")
}

// The ledger's sweep starts with the daemon, with no send needed, and tells
// the operator of a send its dead run left at the provider.
func TestTheSweepStartsWithTheDaemon(t *testing.T) {
	shortRuns(t)
	a, b, s := twoRuns(t)
	p, err := a.Begin(context.Background(), owed)
	if err != nil {
		t.Fatal(err)
	}
	_ = p.Sending()
	ownedBy(t, s, "a-run-that-died")
	pastTheWire(t, s)
	op := newFakeChannel("op", "slack")
	if err := b.Register(op, "agent"); err != nil {
		t.Fatal(err)
	}
	b.SetOperatorChats("op", []string{"D0123456789"})
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	if err := b.StartAll(ctx); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(op.sentSnapshot()) > 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("no notice: the sweep did not start with the daemon")
}

// lossy delivers but loses every answer.
type lossy struct {
	*fakeChannel
	tries int
}

func (f *lossy) Send(ctx context.Context, target, text string) error {
	f.mu.Lock()
	f.tries++
	f.mu.Unlock()
	return fmt.Errorf("answer lost: %w", ErrUnknownOutcome)
}

// unknownSend leaves a send of unknown outcome, past the provider's limit.
func unknownSend(t *testing.T, m *Manager, o Outgoing) {
	t.Helper()
	p, err := m.Begin(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	_ = p.Sending()
	p.Done(ErrUnknownOutcome)
	pastTheWire(t, m.store)
}

// A notice whose own answer is lost is tried once, then at most daily.
func TestANoticeWhoseAnswerIsLost(t *testing.T) {
	a, _, s := twoRuns(t)
	op := &lossy{fakeChannel: newFakeChannel("op", "slack")}
	if err := a.Register(op, "agent"); err != nil {
		t.Fatal(err)
	}
	a.SetOperatorChats("op", []string{"D0123456789"})
	unknownSend(t, a, owed)
	for i := 0; i < 12; i++ {
		a.SweepUnknown()
	}
	if op.tries != 1 {
		t.Fatalf("the notice was tried %d times in 12 sweeps, want once", op.tries)
	}
	rows, _ := s.KVList(sendsGroup)
	r := mustRecord(t, rows[0].Value)
	r.NoticeAt = r.NoticeAt.Add(-noticeAgain)
	_ = s.KVSet(sendsGroup, rows[0].Key, mustJSON(t, r), time.Hour)
	nextNotice(t, s)
	a.SweepUnknown()
	if op.tries != 2 {
		t.Fatalf("a day later the notice was tried %d times, want twice", op.tries)
	}
}

// After an outage many unknown sends make one notice per account.
func TestManyUnknownSendsMakeOneNotice(t *testing.T) {
	a, _, _ := twoRuns(t)
	op := newFakeChannel("op", "slack")
	if err := a.Register(op, "agent"); err != nil {
		t.Fatal(err)
	}
	a.SetOperatorChats("op", []string{"D0123456789"})
	for i := 0; i < 40; i++ {
		unknownSend(t, a, Outgoing{Service: "gmail", Account: "me@example.com", Target: fmt.Sprintf("p%d@example.com", i),
			Text: fmt.Sprintf("note %d about the order", i)})
	}
	a.SweepUnknown()
	a.SweepUnknown()
	sent := op.sentSnapshot()
	if len(sent) != 1 || !strings.Contains(sent[0].content, "40 messages") || !strings.Contains(sent[0].content, "37 more") {
		t.Fatalf("notices %+v, want one naming 40", sent)
	}
}

// checked can say what it delivered.
type checked struct {
	*fakeChannel
	has bool
}

func (f *checked) SentSince(context.Context, string, string, time.Time) (bool, error) {
	return f.has, nil
}

// A send the provider has after all is settled, not reported.
func TestTheSweepAsksTheProviderFirst(t *testing.T) {
	a, _, s := twoRuns(t)
	wa := &checked{fakeChannel: newFakeChannel("wa", "whatsapp"), has: true}
	op := newFakeChannel("op", "slack")
	for _, ch := range []Channel{wa, op} {
		if err := a.Register(ch, "agent"); err != nil {
			t.Fatal(err)
		}
	}
	a.SetOperatorChats("op", []string{"D0123456789"})
	unknownSend(t, a, Outgoing{Service: "whatsapp", Account: "wa", Target: "C1", Text: "your order shipped"})
	a.SweepUnknown()
	if sent := op.sentSnapshot(); len(sent) != 0 {
		t.Fatalf("told %+v though the provider has it", sent)
	}
	rows, _ := s.KVList(sendsGroup)
	if r := mustRecord(t, rows[0].Value); r.State != SendSent {
		t.Fatalf("entry %+v, want settled as sent", r)
	}
}

func (f *fakeChannel) sentSnapshot() []sentMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]sentMessage(nil), f.sent...)
}
