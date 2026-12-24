package comms

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// rosterDown cannot say who runs a room until it is back.
type rosterDown struct {
	*fakeChannel
	down bool
}

func (r *rosterDown) Members(ctx context.Context, chat string) (Members, bool, error) {
	if r.down {
		return Members{}, false, errors.New("the provider is down")
	}
	return Members{Admins: []string{"boss"}}, true, nil
}

// A roster that cannot be read is no answer: an admin's deletion is kept,
// the message reads as deleted meanwhile, and it is decided once the roster
// answers again.
func TestARosterErrorIsNoAnswer(t *testing.T) {
	t.Setenv("KARMAX_COMMS_REVISIONS", "1")
	ch := &rosterDown{fakeChannel: newFakeChannel("acct-a", "whatsapp")}
	mgr, s, log := revisionRigOn(t, ch)
	deliverAll(t, ch.fakeChannel, said("m1", "ana", "pin 1234", time.Minute))
	ch.down = true
	deliverAll(t, ch.fakeChannel, deletion("d1", "m1", "boss", 2*time.Minute))
	if got := storedText(t, s, "m1"); got != "(deleted)" {
		t.Errorf("readers see %q while the admin's deletion waits", got)
	}
	if got := rawText(t, s, "m1"); got != "pin 1234" {
		t.Fatalf("decided while the roster was down: %q", got)
	}
	ch.down = false
	dueNow(t, s)
	mgr.retryRevisions()
	if got := rawText(t, s, "m1"); got != "(deleted)" {
		t.Errorf("stored %q once the roster answered", got)
	}
	if got := log.all(); len(got) != 1 || got[0].Kind != RevisionDeleted {
		t.Errorf("told %+v", got)
	}
}

// What memory could not take for revisionKept is given up, and the
// operator is told once.
func TestARevisionGivenUpIsToldOnce(t *testing.T) {
	ch, s, _ := revisionRig(t)
	mgr := defaultManager.Load()
	op := operatorOf(t, mgr)
	r := &downReviser{down: true}
	mgr.SetReviser(r)
	deliverAll(t, ch, said("m1", "ana", "at 4", time.Minute), edit("e1", "m1", "ana", "at 5", 2*time.Minute))
	old := time.Now().Add(-revisionKept - time.Hour).UnixNano()
	if _, err := s.DB().Exec(`UPDATE revision_outbox SET created_at = ?`, old); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		dueNow(t, s)
		mgr.retryRevisions()
	}
	var told int
	for _, m := range op.sentSnapshot() {
		if strings.Contains(m.content, "given up") {
			told++
		}
	}
	if told != 1 {
		t.Errorf("told %d times of a revision given up, want once", told)
	}
	// Settled once told: not tried again once the window for doubles ends.
	var left int
	if err := s.DB().QueryRow(`SELECT COUNT(*) FROM revision_outbox`).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d revisions still owed after being given up and told (%v)", left, err)
	}
}

// revisionRigOn is revisionRig with a channel of the test's own.
func revisionRigOn(t *testing.T, ch Channel) (*Manager, *store.Store, *reviserLog) {
	t.Helper()
	t.Setenv("KARMAX_COMMS_REVISIONS", "1")
	s, err := store.New(filepath.Join(t.TempDir(), "karmax.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	mgr := NewManager(bus.NewLog(s, store.DefaultWorkspace, zap.NewNop()), s, zap.NewNop())
	if err := mgr.Register(ch, "agent"); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	if err := mgr.StartAll(ctx); err != nil {
		t.Fatal(err)
	}
	log := &reviserLog{}
	mgr.SetReviser(log)
	return mgr, s, log
}

// A deleted message delivered again after its row was purged is stored
// without its words.
func TestADeletedMessageDeliveredAfterAPurgeIsStoredBlank(t *testing.T) {
	ch, s, _ := revisionRig(t)
	deliverAll(t, ch, said("m1", "ana", "pin 1234", time.Minute), deletion("d1", "m1", "ana", 2*time.Minute))
	if _, err := s.DB().Exec(`DELETE FROM channel_messages WHERE id = 'acct-a/m1'`); err != nil {
		t.Fatal(err)
	}
	deliverAll(t, ch, said("m1", "ana", "pin 1234", time.Minute))
	if got := rawText(t, s, "m1"); strings.Contains(got, "1234") {
		t.Errorf("a deleted message's words were stored again: %q", got)
	}
}

// An edit memory was not yet told of when the message was deleted is not
// told after: the deletion takes its words too.
func TestAnEditNotYetToldIsMootOnceDeleted(t *testing.T) {
	ch, _, _ := revisionRig(t)
	mgr := defaultManager.Load()
	r := &downReviser{down: true}
	mgr.SetReviser(r)
	deliverAll(t, ch, said("m1", "ana", "at 4", time.Minute), edit("e1", "m1", "ana", "pin 5678", 2*time.Minute),
		deletion("d1", "m1", "ana", 3*time.Minute))
	r.set(false)
	dueNow(t, mgr.store)
	mgr.retryRevisions()
	for _, x := range r.all() {
		if strings.Contains(x.Text, "5678") {
			t.Errorf("memory was told the words of a deleted message: %+v", x)
		}
	}
	if got := r.all(); len(got) != 1 || got[0].Kind != RevisionDeleted {
		t.Errorf("told %+v, want the deletion alone", got)
	}
}
