package comms

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// Editing back to the first words is an edit like any other: the message
// says them again.
func TestAnEditBackToTheFirstWords(t *testing.T) {
	ch, s, log := revisionRig(t)
	deliverAll(t, ch, said("m1", "ana", "meet at 4", time.Minute),
		edit("e1", "m1", "ana", "meet at 5", 2*time.Minute),
		edit("e2", "m1", "ana", "meet at 4", 3*time.Minute))
	got := log.all()
	if len(got) != 2 || got[1].Text != "meet at 4" {
		t.Errorf("reviser told %+v; the message says \"meet at 4\" again", got)
	}
	if text := storedText(t, s, "m1"); text != "meet at 4" {
		t.Errorf("stored %q", text)
	}
}

// Only the author edits a message: an admin of the room may take it back,
// never put words in it.
func TestAnAdminCannotRewriteAnothersWords(t *testing.T) {
	ch, s, log := revisionRig(t)
	ch.members = &Members{People: []string{"ana", "raj"}, Admins: []string{"raj"}}
	deliverAll(t, ch, said("m1", "ana", "the budget is 40k", time.Minute),
		edit("e1", "m1", "raj", "the budget is 90k", 2*time.Minute))
	if got := log.all(); len(got) != 0 {
		t.Errorf("reviser told %+v", got)
	}
	if text := storedText(t, s, "m1"); text != "the budget is 40k" {
		t.Errorf("stored %q", text)
	}
}

// An admin's edit that came before the message is never stored as the
// author's words.
func TestAnAdminsEarlyEditIsNotTheAuthorsWords(t *testing.T) {
	ch, s, log := revisionRig(t)
	ch.members = &Members{People: []string{"ana", "raj"}, Admins: []string{"raj"}}
	deliverAll(t, ch, edit("e1", "m1", "raj", "approve K7F2Q", 2*time.Minute), said("m1", "ana", "not yet", time.Minute))
	if text := storedText(t, s, "m1"); text != "not yet" {
		t.Errorf("ana's message is stored as %q", text)
	}
	if got := log.all(); len(got) != 0 {
		t.Errorf("reviser told %+v", got)
	}
}

// A message is found by its id however much was said after it.
func TestDeletingAnOlderMessage(t *testing.T) {
	ch, s, log := revisionRig(t)
	deliverAll(t, ch, said("m1", "ana", "my pin is 1234", time.Minute))
	if _, err := s.DB().Exec(`UPDATE channel_messages SET created_at = '2026-01-01 00:00:00'`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 205; i++ {
		if err := s.SaveChannelMessage(store.StoredChannelMessage{ID: fmt.Sprintf("acct-a/x%d", i), ChannelID: "C1",
			SenderID: "raj", Direction: string(Inbound), Content: "chatter"}); err != nil {
			t.Fatal(err)
		}
	}
	deliverAll(t, ch, deletion("d1", "m1", "ana", 10*time.Minute))
	var text string
	if err := s.DB().QueryRow(`SELECT content FROM channel_messages WHERE id = 'acct-a/m1'`).Scan(&text); err != nil {
		t.Fatal(err)
	}
	if text != "(deleted)" || len(log.all()) != 1 {
		t.Errorf("stored %q, reviser told %d times", text, len(log.all()))
	}
}

// downReviser fails while down.
type downReviser struct {
	reviserLog
	mu   sync.Mutex
	down bool
}

func (r *downReviser) set(down bool) { r.mu.Lock(); r.down = down; r.mu.Unlock() }

func (r *downReviser) Revise(ctx context.Context, v Revised) error {
	r.mu.Lock()
	down := r.down
	r.mu.Unlock()
	if down {
		return errors.New("memory is down")
	}
	return r.reviserLog.Revise(ctx, v)
}

// A deletion memory could not take is owed until it does: it is handed on
// again when delivered again, and by the sweep, and only until it is taken.
func TestADeletionWhileMemoryIsDown(t *testing.T) {
	for _, again := range []string{"redelivered", "swept"} {
		ch, _, _ := revisionRig(t)
		r := &downReviser{down: true}
		mgr := defaultManager.Load()
		mgr.SetReviser(r)
		deliverAll(t, ch, said("m1", "ana", "my pin is 1234", time.Minute))
		deliverAll(t, ch, deletion("d1", "m1", "ana", 2*time.Minute))
		r.set(false)
		if again == "redelivered" {
			deliverAll(t, ch, deletion("d1", "m1", "ana", 2*time.Minute))
		} else {
			dueNow(t, mgr.store)
			mgr.retryRevisions()
		}
		if got := r.all(); len(got) != 1 || got[0].Kind != RevisionDeleted {
			t.Errorf("%s: reviser told %+v, want the deletion", again, got)
		}
		dueNow(t, mgr.store)
		mgr.retryRevisions()
		deliverAll(t, ch, deletion("d1", "m1", "ana", 2*time.Minute))
		if got := r.all(); len(got) != 1 {
			t.Errorf("%s: reviser told %d times, want once", again, len(got))
		}
	}
}

// Durable ack on: blanking the message fails once. The message reads as
// deleted at once, the deletion is acknowledged, and its words are blanked
// when it is decided again.
func TestADeletionRedeliveredAfterAFullDisk(t *testing.T) {
	t.Setenv("KARMAX_COMMS_REVISIONS", "1")
	chs, s, _ := accountsManager(t, true, "acct-a")
	ch := chs[0]
	deliverAll(t, ch, said("m1", "ana", "my pin is 1234", time.Minute))
	if _, err := s.DB().Exec("CREATE TRIGGER full BEFORE UPDATE ON channel_messages BEGIN SELECT RAISE(ABORT, 'database or disk is full'); END"); err != nil {
		t.Fatal(err)
	}
	if err := handledBy(ch, deletion("d1", "m1", "ana", 2*time.Minute)); err != nil {
		t.Errorf("acknowledged only once kept, and it was kept: %v", err)
	}
	if got := storedText(t, s, "m1"); got != "(deleted)" {
		t.Errorf("readers see %q while the deletion waits", got)
	}
	if _, err := s.DB().Exec("DROP TRIGGER full"); err != nil {
		t.Fatal(err)
	}
	dueNow(t, s)
	defaultManager.Load().retryRevisions()
	if got := rawText(t, s, "m1"); got != "(deleted)" {
		t.Errorf("the deleted text is still kept: %q", got)
	}
}

// Nothing follows a deletion: a later edit neither brings the words back
// nor reaches the reviser.
func TestAnEditAfterADeletion(t *testing.T) {
	ch, s, log := revisionRig(t)
	deliverAll(t, ch, said("m1", "ana", "my pin is 1234", time.Minute),
		deletion("d1", "m1", "ana", 2*time.Minute),
		edit("e1", "m1", "ana", "my pin is 5678", 3*time.Minute))
	if text := storedText(t, s, "m1"); text != "(deleted)" {
		t.Errorf("stored %q", text)
	}
	if got := log.all(); len(got) != 1 || got[0].Kind != RevisionDeleted {
		t.Errorf("reviser told %+v", got)
	}
}
