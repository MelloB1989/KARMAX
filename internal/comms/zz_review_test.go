package comms

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

func mustExec(t *testing.T, s *store.Store, q string) {
	t.Helper()
	if _, err := s.DB().Exec(q); err != nil {
		t.Fatal(err)
	}
}

// R1: Guarded path (WhatsApp tool, slack source): claim lost between mark and wire.
func TestZGuardedWire(t *testing.T) {
	a, b, s := twoRuns(t)
	shared := newFakeChannel("wa", "whatsapp")
	o := Outgoing{Service: "whatsapp", Account: "wa", Target: "C1", Text: "your order shipped",
		Check: func(context.Context, time.Time) (bool, error) { return len(shared.sentSnapshot()) > 0, nil }}
	defaultManager.Store(a)
	elapsed(t, time.Minute, 30*time.Minute)
	err := Guarded(context.Background(), o, func() error {
		// paused before the wire (pacing / sleep): the other run judges it meanwhile
		endRun(t, s, a)
		pastTheWire(t, s)
		pb, err := b.Begin(context.Background(), o)
		if err != nil {
			t.Fatal("b:", err)
		}
		_ = pb.Sending()
		_ = shared.Send(context.Background(), "C1", o.Text)
		pb.Done(nil)
		// what SendReplying → Pacer.Deliver does with the caller's ctx
		if err := AtWire(context.Background()); err != nil {
			return err
		}
		return shared.Send(context.Background(), "C1", o.Text)
	})
	t.Logf("guarded err=%v, went out %d times", err, len(shared.sentSnapshot()))
}

type realCheck struct{ *fakeChannel }

func (f *realCheck) SentSince(_ context.Context, target, text string, _ time.Time) (bool, error) {
	for _, m := range f.sentSnapshot() {
		if m.target == target && m.content == text {
			return true, nil
		}
	}
	return false, nil
}

// R2: the same words with another key went out; the unknown one is settled as sent.
func TestZSettledByAnotherSend(t *testing.T) {
	a, _, s := twoRuns(t)
	op := operatorOf(t, a)
	ch := &realCheck{newFakeChannel("wa", "whatsapp")}
	_ = a.Register(ch, "agent")
	x := Outgoing{Service: "whatsapp", Account: "wa", Target: "C1", Text: "yes", Key: "reply-to-1"}
	p, err := a.Begin(context.Background(), x)
	if err != nil {
		t.Fatal(err)
	}
	_ = p.Sending()
	p.Done(ErrUnknownOutcome) // never arrived
	pastTheWire(t, s)
	y := x
	y.Key = "reply-to-2"
	p2, err := a.Begin(context.Background(), y)
	if err != nil {
		t.Fatal(err)
	}
	_ = p2.Sending()
	_ = ch.Send(context.Background(), "C1", "yes")
	p2.Done(nil)
	a.SweepUnknown()
	rows, _ := s.KVList(sendsGroup)
	for _, r := range rows {
		t.Log(r.Value)
	}
	t.Logf("operator told %d times", len(op.sentSnapshot()))
}

// R3: one provider id in two chats of one account.
func TestZSameIDTwoChats(t *testing.T) {
	ch, s, log := revisionRig(t)
	in := func(m Message, chat string) Message { m.ChannelID = chat; return m }
	deliverAll(t, ch, in(said("m1", "ana", "group words", time.Minute), "G1"))
	deliverAll(t, ch, in(deletion("d1", "m1", "ana", 2*time.Minute), "G1"))
	deliverAll(t, ch, in(said("m1", "ana", "direct words", time.Minute), "D1"))
	deliverAll(t, ch, in(edit("e1", "m1", "ana", "direct words, edited", 3*time.Minute), "D1"))
	for _, c := range []string{"G1", "D1"} {
		rows, _ := s.ListChannelMessages(c, 10)
		for _, r := range rows {
			t.Logf("%s: %s %q", c, r.ID, r.Content)
		}
	}
	t.Logf("told %+v", log.all())
	// held in one chat, applied in the other
	deliverAll(t, ch, in(deletion("d2", "m2", "ana", 2*time.Minute), "G1"), in(said("m2", "ana", "keep me", time.Minute), "D1"))
	rows, _ := s.ListChannelMessages("D1", 10)
	for _, r := range rows {
		t.Logf("D1 after held: %s %q", r.ID, r.Content)
	}
}

type hookReviser struct {
	reviserLog
	hook func(Revised)
}

func (h *hookReviser) Revise(ctx context.Context, r Revised) error {
	if h.hook != nil {
		h.hook(r)
	}
	return h.reviserLog.Revise(ctx, r)
}

// R4: a deletion arrives while the retry loop takes an edit.
func TestZDeletionDuringRetry(t *testing.T) {
	ch, s, _ := revisionRig(t)
	m := defaultManager.Load()
	deliverAll(t, ch, said("m1", "ana", "pin 1234", time.Minute))
	_ = m.owe(ch, edit("e1", "m1", "ana", "pin 12345", 2*time.Minute), errors.New("x"))
	h := &hookReviser{}
	h.hook = func(r Revised) {
		if r.Kind == RevisionEdited && r.Text == "pin 12345" {
			h.hook = nil
			if err := handledBy(ch, deletion("d1", "m1", "ana", 3*time.Minute)); err != nil {
				t.Error(err)
			}
		}
	}
	m.SetReviser(h)
	m.retryRevisions()
	last, _, _ := s.KVGet(lastRevisionGroup, "acct-a/m1")
	t.Logf("after race: stored %q, last=%q", storedText(t, s, "m1"), last)
	deliverAll(t, ch, edit("e2", "m1", "ana", "pin 12345", 4*time.Minute))
	t.Logf("after a later edit: stored %q", storedText(t, s, "m1"))
	for _, r := range h.all() {
		t.Logf("told %s %q", r.Kind, r.Text)
	}
}

// R4b: real interleaving, no hook: many rounds of retry against a deletion.
func TestZDeletionRacesRetry(t *testing.T) {
	ch, s, _ := revisionRig(t)
	m := defaultManager.Load()
	back, unmarked := 0, 0
	const n = 300
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("r%d", i)
		deliverAll(t, ch, said(id, "ana", "pin 1234", time.Minute))
		_ = m.owe(ch, edit("e"+id, id, "ana", "pin 12345", 2*time.Minute), errors.New("x"))
		done := make(chan struct{})
		go func() { m.retryRevisions(); close(done) }()
		time.Sleep(time.Duration(i%20) * 50 * time.Microsecond)
		_ = handledBy(ch, deletion("d"+id, id, "ana", 3*time.Minute))
		<-done
		r, _, _ := s.ChannelMessageByID("C1", []string{"acct-a/" + id})
		if r.Content != "(deleted)" {
			back++
		}
		if v, _, _ := s.KVGet(lastRevisionGroup, "acct-a/"+id); v != deletedMark {
			unmarked++
		}
	}
	t.Logf("of %d: deleted words back %d, mark lost %d", n, back, unmarked)
}

// R7: the roster cannot be read when an admin deletes.
type badRoster struct {
	*fakeChannel
	err error
}

func (b *badRoster) Members(ctx context.Context, c string) (Members, bool, error) {
	if b.err != nil {
		return Members{}, false, b.err
	}
	return Members{Admins: []string{"boss"}}, true, nil
}

func TestZAdminRosterDown(t *testing.T) {
	ch, s, _ := revisionRig(t)
	m := defaultManager.Load()
	b := &badRoster{fakeChannel: ch, err: errors.New("503")}
	deliverAll(t, ch, said("m1", "ana", "pin 1234", time.Minute))
	ok, err := m.admitRevision(b, deletion("d1", "m1", "boss", 2*time.Minute))
	rows, _ := s.KVList(retryGroup)
	t.Logf("roster down: admitted=%v err=%v kept=%d stored=%q", ok, err, len(rows), storedText(t, s, "m1"))
}

// R9: early deletion, then saving the message fails (or a crash); delivered again.
func TestZHeldThenSaveFails(t *testing.T) {
	for _, kind := range []string{"delete", "edit"} {
		ch, s, log := revisionRig(t)
		if kind == "delete" {
			deliverAll(t, ch, deletion("d1", "m1", "ana", 2*time.Minute))
		} else {
			deliverAll(t, ch, edit("e1", "m1", "ana", "at 5", 2*time.Minute))
		}
		mustExec(t, s, `CREATE TRIGGER lk BEFORE INSERT ON channel_messages BEGIN SELECT RAISE(FAIL,'database is locked'); END`)
		err := handledBy(ch, said("m1", "ana", "pin 1234", time.Minute))
		mustExec(t, s, `DROP TRIGGER lk`)
		err2 := handledBy(ch, said("m1", "ana", "pin 1234", time.Minute))
		t.Logf("%s: first ack=%v, second ack=%v, stored %q, told %d", kind, err, err2, storedText(t, s, "m1"), len(log.all()))
		err3 := handledBy(ch, said("m1", "ana", "pin 1234", time.Minute))
		t.Logf("%s: third ack=%v stored %q", kind, err3, storedText(t, s, "m1"))
	}
}

// R10: a deletion whose record is saved but whose words could not be blanked; crash there.
func TestZDeletionCrashAfterRecord(t *testing.T) {
	ch, s, log := revisionRig(t)
	m := defaultManager.Load()
	deliverAll(t, ch, said("m1", "ana", "pin 1234", time.Minute))
	d := deletion("d1", "m1", "ana", 2*time.Minute)
	d.Content = revisedContent(d)
	// the record is stored, then the process dies: only that write is done
	if err := s.SaveChannelMessage(store.StoredChannelMessage{ID: m.storedMessageID(ch.ID(), d), ChannelID: "C1", ChannelType: "slack",
		SenderID: "ana", Direction: "inbound", Content: d.Content, CreatedAt: d.Timestamp}); err != nil {
		t.Fatal(err)
	}
	err := handledBy(ch, deletion("d1", "m1", "ana", 2*time.Minute))
	t.Logf("redelivered ack=%v stored %q told %d", err, storedText(t, s, "m1"), len(log.all()))
}

// R6: one owed revision whose reviser hangs: how long do the others wait?
func TestZPoisonOrderAndExpiry(t *testing.T) {
	ch, s, _ := revisionRig(t)
	m := defaultManager.Load()
	op := operatorOf(t, m)
	poison := edit("a0", "p1", "ana", "x", 2*time.Minute)
	deliverAll(t, ch, said("p1", "ana", "p", time.Minute), said("m1", "ana", "pin 1234", time.Minute))
	mustExec(t, s, `CREATE TRIGGER px BEFORE UPDATE ON channel_messages WHEN NEW.id='acct-a/p1' BEGIN SELECT RAISE(FAIL,'bad row'); END`)
	_ = m.owe(ch, poison, errors.New("x"))
	_ = m.owe(ch, deletion("z1", "m1", "ana", 2*time.Minute), errors.New("x"))
	for i := 0; i < 5; i++ {
		m.retryRevisions()
	}
	rows, _ := s.KVList(retryGroup)
	t.Logf("healthy one: %q; still kept %d; operator told %d", storedText(t, s, "m1"), len(rows), len(op.sentSnapshot()))
	for _, r := range rows {
		t.Logf("kept: %s expires %v", r.Key, r.ExpiresAt)
	}
}

// volume
func TestZManyKept(t *testing.T) {
	ch, s, _ := revisionRig(t)
	m := defaultManager.Load()
	const n = 3000
	for i := 0; i < n; i++ {
		_ = m.owe(ch, edit(fmt.Sprintf("e%d", i), fmt.Sprintf("u%d", i), "ana", strings.Repeat("w", 500), time.Minute), errors.New("x"))
	}
	at := time.Now()
	m.retryRevisions()
	rows, _ := s.KVList(heldGroup)
	left, _ := s.KVList(retryGroup)
	t.Logf("%d taken again in %s; held %d; left %d", n, time.Since(at), len(rows), len(left))
}

// operator sends the same on purpose
func TestZTwiceOnPurpose(t *testing.T) {
	for _, on := range []string{"1", ""} {
		a, _, _ := twoRuns(t)
		t.Setenv("KARMAX_COMMS_SEND_ONCE", on)
		ch := newFakeChannel("wa", "whatsapp")
		_ = a.Register(ch, "agent")
		e1 := a.Send("wa", "C1", "Lunch at one?")
		e2 := a.Send("wa", "C1", "Lunch at one?")
		t.Logf("once=%q first=%v second=%v out=%d", on, e1, e2, len(ch.sentSnapshot()))
	}
}

// the words while a deletion waits for its retry
func TestZWordsMeanwhile(t *testing.T) {
	ch, s, _ := revisionRig(t)
	deliverAll(t, ch, said("m1", "ana", "pin 1234", time.Minute))
	mustExec(t, s, `CREATE TRIGGER px BEFORE UPDATE ON channel_messages BEGIN SELECT RAISE(FAIL,'locked'); END`)
	d := deletion("d1", "m1", "ana", 2*time.Minute)
	d.Content = "[deleted] pin 1234"
	err := handledBy(ch, d)
	rows, _ := s.ListChannelMessages("C1", 10)
	for _, r := range rows {
		t.Logf("history shows %s %q", r.ID, r.Content)
	}
	kv, _ := s.KVList(retryGroup)
	t.Logf("ack=%v kv has words: %v", err, len(kv) > 0 && strings.Contains(kv[0].Value, "pin 1234"))
}
