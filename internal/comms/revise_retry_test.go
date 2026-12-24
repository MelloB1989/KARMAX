package comms

import (
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// A lookup that fails is no answer: the deletion is neither held as not
// arrived nor lost; the message reads as deleted at once, and the deletion
// is decided once the store answers.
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
	if got := storedText(t, s, "m1"); got != "(deleted)" {
		t.Errorf("readers see %q while the deletion waits", got)
	}
	if got := rawText(t, s, "m1"); got != "pin 1234" || len(log.all()) != 0 {
		t.Fatalf("taken while the store failed: %q, told %d", got, len(log.all()))
	}
	dueNow(t, s)
	defaultManager.Load().retryRevisions()
	if got := rawText(t, s, "m1"); got != "(deleted)" {
		t.Errorf("stored %q after the retry", got)
	}
	if n := len(log.all()); n != 1 {
		t.Errorf("told %d times, want once", n)
	}
	if due, _ := s.DueFates("acct-a", time.Now().Add(time.Hour).UnixNano(), 10); len(due) != 0 {
		t.Errorf("%d revisions still waiting after they were taken", len(due))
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

// A run that stopped after an edit was written and before memory was told:
// the next run tells memory from the queue written with it, once.
func TestAnEditWrittenButNotToldIsToldAfterARestart(t *testing.T) {
	ch, s, _ := revisionRig(t)
	r := &downReviser{down: true}
	mgr := defaultManager.Load()
	mgr.SetReviser(r)
	deliverAll(t, ch, said("m1", "ana", "at 4", time.Minute), edit("e1", "m1", "ana", "at 5", 2*time.Minute))
	if got := storedText(t, s, "m1"); got != "at 5" {
		t.Fatalf("stored %q", got)
	}
	r.set(false)
	dueNow(t, s)
	mgr.retryRevisions()
	mgr.retryRevisions()
	if got := r.all(); len(got) != 1 || got[0].Text != "at 5" {
		t.Errorf("told %+v, want the edit once", got)
	}
	// Delivered again: nothing more to tell.
	deliverAll(t, ch, edit("e1", "m1", "ana", "at 5", 2*time.Minute))
	if n := len(r.all()); n != 1 {
		t.Errorf("told %d times, want once", n)
	}
}

// dueNow makes every waiting revision, and everything memory is owed, due.
func dueNow(t *testing.T, s *store.Store) {
	t.Helper()
	for _, q := range []string{`UPDATE message_fates SET next_at = 1 WHERE next_at > 0`, `UPDATE revision_outbox SET next_at = 0`} {
		if _, err := s.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
}

// rawText is a message's stored text as it is in the table, whatever its
// fate says readers see.
func rawText(t *testing.T, s *store.Store, id string) string {
	t.Helper()
	var c string
	if err := s.DB().QueryRow(`SELECT content FROM channel_messages WHERE id = ?`, "acct-a/"+id).Scan(&c); err != nil {
		return "<none>"
	}
	return c
}
