package comms

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

// A lookup that fails is no answer: the deletion is neither held nor lost,
// but kept and taken again once the store answers.
func TestADeletionWhoseLookupFailsIsTakenAgain(t *testing.T) {
	ch, s, log := revisionRig(t)
	deliverAll(t, ch, said("m1", "ana", "pin 1234", time.Minute))
	if _, err := s.DB().Exec(`ALTER TABLE channel_messages RENAME TO away`); err != nil {
		t.Fatal(err)
	}
	err := handledBy(ch, deletion("d1", "m1", "ana", 2*time.Minute))
	if _, err := s.DB().Exec(`ALTER TABLE away RENAME TO channel_messages`); err != nil {
		t.Fatal(err)
	}
	if err != nil {
		t.Fatalf("not acknowledged once kept: %v", err)
	}
	if rows, _ := s.KVList(heldGroup); len(rows) != 0 {
		t.Errorf("a message that is there was held as not arrived: %d", len(rows))
	}
	if got := storedText(t, s, "m1"); got != "pin 1234" || len(log.all()) != 0 {
		t.Fatalf("taken while the store failed: %q, told %d", got, len(log.all()))
	}
	defaultManager.Load().retryRevisions()
	if got := storedText(t, s, "m1"); got != "(deleted)" {
		t.Errorf("stored %q after the retry", got)
	}
	if n := len(log.all()); n != 1 {
		t.Errorf("told %d times, want once", n)
	}
	if rows, _ := s.KVList(retryGroup); len(rows) != 0 {
		t.Errorf("%d revisions still kept after they were taken", len(rows))
	}
}

// A deletion made in the same instant as an edit follows it, whether both
// came after the message or before it.
func TestADeletionInTheInstantOfAnEditStands(t *testing.T) {
	ch, s, log := revisionRig(t)
	deliverAll(t, ch, said("m1", "ana", "pin 1234", time.Minute), edit("e1", "m1", "ana", "pin 12345", 2*time.Minute),
		deletion("d1", "m1", "ana", 2*time.Minute))
	if got := storedText(t, s, "m1"); got != "(deleted)" {
		t.Errorf("after: stored %q, told %d", got, len(log.all()))
	}
	deliverAll(t, ch, deletion("d2", "m2", "ana", 2*time.Minute), edit("e2", "m2", "ana", "pin 12345", 2*time.Minute),
		said("m2", "ana", "pin 1234", time.Minute))
	if got := storedText(t, s, "m2"); got != "(deleted)" {
		t.Errorf("before: stored %q", got)
	}
}

// Early revisions are held by who made them: a stranger's early deletion or
// later edit does not stand in for the author's, and is dropped when the
// message shows who wrote it.
func TestAStrangersEarlyRevisionDoesNotBlockTheAuthors(t *testing.T) {
	ch, s, log := revisionRig(t)
	deliverAll(t, ch, deletion("d0", "m1", "raj", 2*time.Minute), deletion("d1", "m1", "ana", 3*time.Minute),
		said("m1", "ana", "pin 1234", time.Minute))
	if got := storedText(t, s, "m1"); got != "(deleted)" {
		t.Errorf("deletion: stored %q", got)
	}
	deliverAll(t, ch, edit("e2", "m2", "ana", "at 5", 2*time.Minute), edit("e3", "m2", "raj", "at 9", 3*time.Minute),
		said("m2", "ana", "at 4", time.Minute))
	if got := storedText(t, s, "m2"); got != "at 5" {
		t.Errorf("edit: stored %q", got)
	}
	for _, r := range log.all() {
		if r.By == "raj" {
			t.Errorf("a stranger's revision reached memory: %+v", r)
		}
	}
}

// Of one author's early edits the latest stands, in whatever order they came.
func TestAnOlderHeldEditDoesNotReplaceANewer(t *testing.T) {
	ch, s, _ := revisionRig(t)
	deliverAll(t, ch, edit("e2", "m1", "ana", "at 6", 3*time.Minute), edit("e1", "m1", "ana", "at 5", 2*time.Minute),
		said("m1", "ana", "at 4", time.Minute))
	if got := storedText(t, s, "m1"); got != "at 6" {
		t.Errorf("stored %q, want the latest edit", got)
	}
}

// An edit applied by a run that stopped before memory was told is applied
// and told when it is delivered again, not taken for one that changes
// nothing.
func TestAnEditDeliveredAgainAfterACrashIsTold(t *testing.T) {
	ch, s, log := revisionRig(t)
	deliverAll(t, ch, said("m1", "ana", "at 4", time.Minute))
	e := edit("e1", "m1", "ana", "at 5", 2*time.Minute)
	// What takeEdit leaves when its run stops after applyEdit.
	if err := s.KVSet(applyingGroup, "acct-a/m1", e.Timestamp.UTC().Format(time.RFC3339Nano), time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := s.BlankChannelMessage("C1", []string{"acct-a/m1"}, "at 5"); err != nil {
		t.Fatal(err)
	}
	deliverAll(t, ch, e)
	if n := len(log.all()); n != 1 {
		t.Fatalf("told %d times, want once", n)
	}
	if _, found, _ := s.KVGet(applyingGroup, "acct-a/m1"); found {
		t.Error("still marked as being applied once told")
	}
	// An edit that changes nothing, with nothing being applied, stays a no-op.
	deliverAll(t, ch, edit("e2", "m1", "ana", "at 5", 3*time.Minute))
	if n := len(log.all()); n != 1 {
		t.Errorf("a no-op edit was told: %d", n)
	}
}

// flakyReviser refuses while down.
type flakyReviser struct {
	reviserLog
	down bool
}

func (f *flakyReviser) Revise(ctx context.Context, rev Revised) error {
	if f.down {
		return errors.New("memory is down")
	}
	return f.reviserLog.Revise(ctx, rev)
}

// An edit memory could not take, and that could not be kept owed either,
// is not marked done: it is kept and told when taken again.
func TestAnEditNeitherToldNorOwedIsTakenAgain(t *testing.T) {
	ch, s, _ := revisionRig(t)
	r := &flakyReviser{down: true}
	defaultManager.Load().SetReviser(r)
	deliverAll(t, ch, said("m1", "ana", "at 4", time.Minute))
	full := `CREATE TRIGGER full%s BEFORE %s ON kv_memory WHEN NEW.grp='comms.revisions.owed' BEGIN SELECT RAISE(FAIL,'database or disk is full'); END`
	for _, op := range []string{"INSERT", "UPDATE"} {
		if _, err := s.DB().Exec(fmt.Sprintf(full, op, op)); err != nil {
			t.Fatal(err)
		}
	}
	deliverAll(t, ch, edit("e1", "m1", "ana", "at 5", 2*time.Minute))
	for _, op := range []string{"INSERT", "UPDATE"} {
		if _, err := s.DB().Exec("DROP TRIGGER full" + op); err != nil {
			t.Fatal(err)
		}
	}
	r.down = false
	defaultManager.Load().retryRevisions()
	if got := r.all(); len(got) != 1 || got[0].Text != "at 5" {
		t.Errorf("told %+v, want the edit once", got)
	}
}
