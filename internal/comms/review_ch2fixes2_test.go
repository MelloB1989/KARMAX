package comms

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A lost send of this morning is open. In the evening the operator says "send
// again" about something else (a photo, a list): no number, no quote.
func TestReviewCh2F2SendAgainAboutSomethingElseReleasesALostSend(t *testing.T) {
	m, _, _ := twoRuns(t)
	op := operatorOf(t, m)
	unknownSend(t, m, owed)
	m.SweepUnknown()
	if len(op.sentSnapshot()) != 1 {
		t.Fatal("the operator is not told")
	}
	if r, ok := m.ReleaseSend("send again", time.Now().Add(9*time.Hour)); ok {
		t.Errorf("nine hours later a bare %q releases the message to %s; the notice asked for a number", "send again", r.Target)
	}
}

// The operator's reply is read twice: the turn is cut after the message went
// and run again, or they say it twice. The model marks the repeat they asked for.
func TestReviewCh2F2TheSameReplyReadTwiceSendsOnce(t *testing.T) {
	m, _, _ := twoRuns(t)
	unknownSend(t, m, owed)
	released(t, m, owed)
	p, err := m.Begin(context.Background(), owed)
	if err != nil {
		t.Fatal(err)
	}
	_ = p.Sending()
	p.Done(nil)
	if _, ok := m.ReleaseSend("send again 1", time.Now().Add(time.Minute)); ok {
		t.Error("a used number releases again")
	}
	if _, err := m.Begin(context.Background(), owed); err == nil {
		t.Error("sent twice, unmarked")
	}
	if _, err := m.Begin(WithRepeatFor(context.Background(), "the operator said: send again 1"), owed); err == nil {
		t.Error("one reply, read twice: marked as a repeat the message goes a second time")
	}
}

// A number stays its message's, however many are lost after it.
func TestReviewCh2F2AnOldNumberKeepsItsMessage(t *testing.T) {
	m, _, _ := twoRuns(t)
	var all []Outgoing
	for _, to := range []string{"spaces/A", "spaces/B", "spaces/C"} {
		o := owed
		o.Target = to
		unknownSend(t, m, o)
		if _, err := m.Begin(context.Background(), o); err == nil {
			t.Fatal("sent again")
		}
		all = append(all, o)
	}
	now := time.Now().Add(time.Second)
	if r, ok := m.ReleaseSend("send again 1", now); !ok || r.Target != all[0].Target {
		t.Fatalf("1 is %+v", r)
	}
	if p, err := m.Begin(context.Background(), all[0]); err != nil {
		t.Fatal(err)
	} else {
		_ = p.Sending()
		p.Done(nil)
	}
	if r, ok := m.ReleaseSend("send again 2", now); !ok || r.Target != all[1].Target {
		t.Errorf("2 is now %+v", r)
	}
	if _, err := m.Begin(context.Background(), all[2]); err == nil {
		t.Error("the third, with the same text, went on the second's word")
	}
}

// The process dies between writing the outcome file and naming it: the words
// of the message stay in the .part file, and no later run removes it.
func TestReviewCh2F2ACrashLeavesNoPrivateTextInAPartFile(t *testing.T) {
	m, _, _ := twoRuns(t)
	dir := t.TempDir()
	part := filepath.Join(dir, spoolPrefix+"dead.json.part")
	if err := os.WriteFile(part, []byte(`[{"Key":"k","Record":{"Text":"my door code is 4471B"`), 0o600); err != nil {
		t.Fatal(err)
	}
	m.SetSpool(dir)
	if _, err := os.Stat(part); err == nil {
		t.Error("the half-written file, with the message's text, is still there after the next start")
	}
}

// The file is the owner's alone, and gone once the ledger has the outcome.
func TestReviewCh2F2TheOutcomeFileIsPrivateAndShort(t *testing.T) {
	m, _, s := twoRuns(t)
	dir := t.TempDir()
	m.SetSpool(dir)
	p, err := m.Begin(context.Background(), owed)
	if err != nil {
		t.Fatal(err)
	}
	_ = p.Sending()
	for _, q := range []string{`ALTER TABLE kv_memory RENAME TO away`, `ALTER TABLE away RENAME TO kv_memory`} {
		if strings.HasPrefix(q, "ALTER TABLE away") {
			p.Done(nil)
			files, _ := os.ReadDir(dir)
			if len(files) != 1 {
				t.Fatalf("%d files", len(files))
			}
			if info, _ := files[0].Info(); info.Mode().Perm() != 0o600 {
				t.Errorf("mode %v", info.Mode())
			}
		}
		if _, err := s.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	m.SweepUnknown()
	if files, _ := os.ReadDir(dir); len(files) != 0 {
		t.Errorf("%d files left", len(files))
	}
}
