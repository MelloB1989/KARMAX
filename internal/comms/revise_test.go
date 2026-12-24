package comms

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

type reviserLog struct {
	mu  sync.Mutex
	got []Revised
}

func (r *reviserLog) Revise(_ context.Context, rev Revised) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, rev)
	return nil
}

func (r *reviserLog) all() []Revised {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Revised(nil), r.got...)
}

// revisionRig runs one channel with revisions on and a reviser listening.
func revisionRig(t *testing.T) (*fakeChannel, *store.Store, *reviserLog) {
	t.Helper()
	t.Setenv("KARMAX_COMMS_REVISIONS", "1")
	chs, s, _ := accountsManager(t, false, "acct-a")
	log := &reviserLog{}
	defaultManager.Load().SetReviser(log)
	return chs[0], s, log
}

var t0 = time.Now().Add(-time.Hour)

func said(id, by, text string, at time.Duration) Message {
	return Message{ID: id, ChannelID: "C1", SenderID: by, Direction: Inbound, Content: text, Timestamp: t0.Add(at)}
}

func edit(id, of, by, text string, at time.Duration) Message {
	m := said(id, by, text, at)
	m.Revision = Revision{Kind: RevisionEdited, Of: of}
	return m
}

func deletion(id, of, by string, at time.Duration) Message {
	m := said(id, by, "(deleted)", at)
	m.Revision = Revision{Kind: RevisionDeleted, Of: of}
	return m
}

func deliverAll(t *testing.T, ch *fakeChannel, ms ...Message) {
	t.Helper()
	for _, m := range ms {
		if err := handledBy(ch, m); err != nil {
			t.Fatal(err)
		}
	}
}

func storedText(t *testing.T, s *store.Store, id string) string {
	t.Helper()
	rows, err := s.ListChannelMessages("C1", 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.ID == "acct-a/"+id {
			return r.Content
		}
	}
	return "<none>"
}

// An edit that arrives before its message waits for it: the message is then
// kept with its edited text, and memory is told once.
func TestAnEditBeforeItsMessageIsAppliedWhenItArrives(t *testing.T) {
	ch, s, log := revisionRig(t)
	deliverAll(t, ch, edit("e1", "m1", "ana", "meet at 5", 2*time.Minute), said("m1", "ana", "meet at 4", time.Minute))
	if got := storedText(t, s, "m1"); got != "meet at 5" {
		t.Fatalf("message kept as %q, want the edited text", got)
	}
	if got := log.all(); len(got) != 1 || got[0].Kind != RevisionEdited || got[0].Text != "meet at 5" || got[0].MessageID != "m1" {
		t.Fatalf("reviser told %+v", got)
	}
}

// Two edits out of order: the later one stands, the older is dropped.
func TestTwoEditsOutOfOrderKeepTheLater(t *testing.T) {
	ch, _, log := revisionRig(t)
	deliverAll(t, ch, said("m1", "ana", "meet at 4", time.Minute),
		edit("e2", "m1", "ana", "meet at 6", 3*time.Minute),
		edit("e1", "m1", "ana", "meet at 5", 2*time.Minute))
	if got := log.all(); len(got) != 1 || got[0].Text != "meet at 6" {
		t.Fatalf("reviser told %+v, want only the later edit", got)
	}
}

// A deletion of a message never seen tells nobody and stores nothing; if the
// message comes later it arrives deleted.
func TestADeletionOfAnUnknownMessageIsHeld(t *testing.T) {
	ch, s, log := revisionRig(t)
	deliverAll(t, ch, deletion("d1", "m9", "ana", 2*time.Minute))
	if got := log.all(); len(got) != 0 {
		t.Fatalf("reviser told %+v about a message nobody has", got)
	}
	if got := storedText(t, s, "d1"); got != "<none>" {
		t.Fatalf("the deletion was stored: %q", got)
	}
	deliverAll(t, ch, said("m9", "ana", "my pin is 1234", time.Minute))
	if got := storedText(t, s, "m9"); got == "my pin is 1234" {
		t.Fatal("a message deleted before it arrived was kept")
	}
	if got := log.all(); len(got) != 1 || got[0].Kind != RevisionDeleted {
		t.Fatalf("reviser told %+v, want the deletion", got)
	}
}

// Somebody who neither wrote a message nor runs its room cannot take it back.
func TestADeletionByAStrangerIsDropped(t *testing.T) {
	ch, s, log := revisionRig(t)
	deliverAll(t, ch, said("m1", "ana", "the budget is 40k", time.Minute), deletion("d1", "m1", "raj", 2*time.Minute))
	if got := log.all(); len(got) != 0 {
		t.Fatalf("reviser told %+v", got)
	}
	if got := storedText(t, s, "m1"); got != "the budget is 40k" {
		t.Fatalf("message now %q", got)
	}
	// Nor can an unsigned one, even from the author.
	un := deletion("d2", "m1", "ana", 3*time.Minute)
	un.SenderUnverified = true
	deliverAll(t, ch, un)
	if got := log.all(); len(got) != 0 {
		t.Fatalf("an unsigned deletion was passed on: %+v", got)
	}
}

// An old edit delivered again changes nothing.
func TestAReplayedEditChangesNothing(t *testing.T) {
	ch, _, log := revisionRig(t)
	e := edit("e1", "m1", "ana", "meet at 5", 2*time.Minute)
	deliverAll(t, ch, said("m1", "ana", "meet at 4", time.Minute), e,
		edit("e2", "m1", "ana", "meet at 6", 3*time.Minute))
	e.ID = "e1-again"
	deliverAll(t, ch, e)
	if got := log.all(); len(got) != 2 || got[1].Text != "meet at 6" {
		t.Fatalf("reviser told %+v, want the two edits once each", got)
	}
}

// An admin of the room may take anyone's message back.
func TestAnAdminMayDelete(t *testing.T) {
	ch, _, log := revisionRig(t)
	ch.members = &Members{People: []string{"ana", "raj"}, Admins: []string{"raj"}}
	deliverAll(t, ch, said("m1", "ana", "off topic", time.Minute), deletion("d1", "m1", "raj", 2*time.Minute))
	if got := log.all(); len(got) != 1 || got[0].By != "raj" {
		t.Fatalf("reviser told %+v", got)
	}
}

// An edit that leaves the words as they were (a link preview) runs no turn
// and tells nobody.
func TestAnEditWithTheSameWordsDoesNothing(t *testing.T) {
	ch, s, log := revisionRig(t)
	before := inboundEvents(t, s)
	deliverAll(t, ch, said("m1", "ana", "see https://example.com", time.Minute),
		edit("e1", "m1", "ana", "see https://example.com", 2*time.Minute))
	if got := log.all(); len(got) != 0 {
		t.Fatalf("reviser told %+v", got)
	}
	if n := inboundEvents(t, s) - before; n != 1 {
		t.Fatalf("%d turns, want 1: the preview is not a message", n)
	}
}
