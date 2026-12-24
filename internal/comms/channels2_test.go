package comms

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
)

// A database from before ids named their chat: its rows keep their ids; a
// redelivery, an edit and a deletion find them, under either older form, and
// the same id in another chat is a message of its own.
func TestAnOlderDatabaseKeepsItsIDs(t *testing.T) {
	t.Setenv("KARMAX_COMMS_REVISIONS", "1")
	chs, s, _ := accountsManager(t, false, "acct-a")
	ch := chs[0]
	ch.perChat = true
	for _, id := range []string{"acct-a/100.1", "100.2"} {
		if err := s.SaveChannelMessage(store.StoredChannelMessage{ID: id, ChannelID: "C1", ChannelType: "slack", SenderID: "ana",
			Direction: string(Inbound), Content: "old " + id}); err != nil {
			t.Fatal(err)
		}
	}
	other := said("100.1", "bob", "another chat", 0)
	other.ChannelID = "C2"
	deliverAll(t, ch, said("100.1", "ana", "old acct-a/100.1", 0), said("100.2", "ana", "old 100.2", 0), other)
	if n := inboundEvents(t, s); n != 1 {
		t.Errorf("%d events: the two old messages were handled before, only the other chat's is new", n)
	}
	deliverAll(t, ch, edit("e1", "100.1", "ana", "new words", time.Minute), deletion("d1", "100.2", "ana", time.Minute))
	got := map[string]string{}
	for _, chat := range []string{"C1", "C2"} {
		rows, err := s.ListChannelMessages(chat, 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if !strings.HasSuffix(r.ID, "/d1") { // the deletion's own row
				got[r.ID] = r.Content
			}
		}
	}
	want := map[string]string{"acct-a/100.1": "new words", "100.2": "(deleted)", "acct-a/C2/100.1": "another chat"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("stored %v, want %v", got, want)
	}
}

// Where the provider's id is unique on its account, nothing changes.
func TestAnIDThatIsUniqueKeepsItsForm(t *testing.T) {
	chs, s, _ := accountsManager(t, false, "acct-a")
	deliverAll(t, chs[0], said("m1", "ana", "hi", 0))
	if got := rawText(t, s, "m1"); got != "hi" {
		t.Errorf("acct-a/m1 holds %q", got)
	}
}

// A deleted message's words are in no table and no log line written since,
// also when a turn writes them down after the deletion.
func TestADeletedWordIsNowhere(t *testing.T) {
	core, logs := observer.New(zapcore.DebugLevel)
	t.Setenv("KARMAX_COMMS_REVISIONS", "1")
	s, err := store.New(t.TempDir()+"/k.db", zap.New(core))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	m := NewManager(bus.NewLog(s, store.DefaultWorkspace, zap.New(core)), s, zap.New(core))
	m.SetReviser(&reviserLog{})
	ch := newFakeChannel("acct-a", "slack")
	ch.perChat = true
	_ = m.Register(ch, "agent")
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	if err := m.StartAll(ctx); err != nil {
		t.Fatal(err)
	}
	const word = "quokka773"
	first, edited := word+"1 is the door code", word+"2 is the new door code"
	turn := InboundEventID("acct-a", ownID(ch, "C1", "1.1"))
	late := func(when string) {
		if err := s.AppendChatMessage(store.StoredChatMessage{ID: when, AgentID: "agent", Role: "user", Content: "ana wrote: " + first, TurnID: turn}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.DB().Exec(`INSERT INTO work_notes (id, boundary, audience, event_id, rev, created_at, expires_at, doc) VALUES (?, 'acme', 'operator', ?, 1, 1, 1, ?)`,
			when, turn, `{"text":"`+edited+`"}`); err != nil {
			t.Fatal(err)
		}
	}
	deliverAll(t, ch, said("1.1", "ana", first, 0), edit("e1", "1.1", "ana", edited, time.Second))
	late("before")
	if in := tablesWith(t, s, word); len(in) < 4 {
		t.Fatalf("the test planted too little: %v", in)
	}
	d := deletion("d1", "1.1", "ana", time.Minute)
	d.Content = "[deleted] " + edited
	deliverAll(t, ch, d)
	if in := tablesWith(t, s, word); len(in) > 0 {
		t.Errorf("after the deletion the words are in %v", in)
	}
	late("after")
	m.retryRevisions()
	if in := tablesWith(t, s, word); len(in) > 0 {
		t.Errorf("written down after the deletion, the words are still in %v", in)
	}
	for _, e := range logs.All() {
		if strings.Contains(fmt.Sprint(e.Message, e.ContextMap()), word) {
			t.Errorf("logged: %s %v", e.Message, e.ContextMap())
		}
	}
}

// failsFor is a reviser that cannot take one account's revisions.
type failsFor struct {
	account string
	took    []Revised
	tried   int
}

func (f *failsFor) Revise(_ context.Context, r Revised) error {
	if r.Account == f.account {
		f.tried++
		return errors.New("down")
	}
	f.took = append(f.took, r)
	return nil
}

func owe(t *testing.T, s *store.Store, account, id string, kind RevisionKind, at int64) {
	t.Helper()
	k := store.MessageKey{Service: "slack", Account: account, Chat: "C1", ID: id}
	body := mustJSON(t, Revised{Service: "slack", Account: account, Chat: "C1", MessageID: id, Kind: kind})
	if err := s.WriteFate(store.FateRead{Fate: store.MessageFate{Key: k}}, nil, store.FateWrite{
		Fate:   &store.MessageFate{Key: k, RowID: account + "/" + id, EditAt: 1},
		Outbox: []store.RevisionOutboxRow{{ID: account + id, Seq: store.OutboxSeq(at, kind == RevisionDeleted), Body: string(body), CreatedAt: time.Now().UnixNano()}},
	}); err != nil {
		t.Fatal(err)
	}
}

// Deletions are told before every edit, then the accounts take turns; one
// that fails ends its own turn, not another's.
func TestMemoryIsToldFairly(t *testing.T) {
	_, s, _ := revisionRig(t)
	m := defaultManager.Load()
	for i := 0; i < 20; i++ {
		owe(t, s, "a-broken", fmt.Sprint("x", i), RevisionEdited, int64(i+1))
		owe(t, s, "b-busy", fmt.Sprint("b", i), RevisionEdited, int64(i+1))
	}
	owe(t, s, "c-quiet", "c", RevisionEdited, 1000)
	owe(t, s, "b-busy", "gone", RevisionDeleted, 2000)
	r := &failsFor{account: "a-broken"}
	m.SetReviser(r)
	m.tellMemory(nil)
	if len(r.took) != 22 || r.took[0].MessageID != "gone" {
		t.Fatalf("took %d, first %+v; want 22, the deletion first", len(r.took), r.took[:min(1, len(r.took))])
	}
	if r.took[2].Account != "c-quiet" {
		t.Errorf("the quiet account waited for the busy one: third was %s", r.took[2].Account)
	}
	if r.tried != outboxFails {
		t.Errorf("the failing account was tried %d times in one round, want %d", r.tried, outboxFails)
	}
}

// What belongs to an account that is gone is set aside, the operator told
// once, and taken up when it is back.
func TestAGoneAccountIsParkedOnceAndComesBack(t *testing.T) {
	_, s, _ := revisionRig(t)
	m := defaultManager.Load()
	op := operatorOf(t, m)
	held := heldRevisions{"ana": {Kind: RevisionDeleted, By: "ana", At: time.Now()}}
	old := time.Now().Add(-revisionKept - time.Hour).UnixNano()
	for i := 0; i < 3; i++ {
		k := store.MessageKey{Service: "slack", Account: "gone", Chat: "C1", ID: fmt.Sprint(i)}
		if err := s.WriteFate(store.FateRead{Fate: store.MessageFate{Key: k}}, nil, store.FateWrite{Fate: &store.MessageFate{
			Key: k, RowID: "gone/" + k.ID, Hide: true, Held: held.String(), FirstAt: old, NextAt: 1}}); err != nil {
			t.Fatal(err)
		}
	}
	due := func() int {
		fs, err := s.DueFates("gone", time.Now().Add(1000*time.Hour).UnixNano(), 10)
		if err != nil {
			t.Fatal(err)
		}
		return len(fs)
	}
	m.retryRevisions()
	m.retryRevisions()
	if n := len(op.sentSnapshot()); n != 1 || due() != 0 {
		t.Fatalf("operator told %d times, %d still due; want 1 and 0", n, due())
	}
	if err := m.Register(newFakeChannel("gone", "slack"), "agent"); err != nil {
		t.Fatal(err)
	}
	m.unpark(time.Now())
	if due() != 3 {
		t.Errorf("%d due after the account came back, want 3", due())
	}
}

// deletesFirst is one run's way to memory, in which an edit is overtaken: the
// message is deleted, and memory told, by another run before it arrives.
type deletesFirst struct {
	*reviserLog
	meanwhile func()
}

func (d *deletesFirst) Revise(ctx context.Context, r Revised) error {
	if r.Kind == RevisionEdited {
		d.meanwhile()
	}
	return d.reviserLog.Revise(ctx, r)
}

func TestADeletionTakenWhileAnEditIsOnItsWayIsToldLast(t *testing.T) {
	t.Setenv("KARMAX_COMMS_REVISIONS", "1")
	path := t.TempDir() + "/karmax.db"
	a, b := startRun(t, path), startRun(t, path)
	b.mgr.SetReviser(&deletesFirst{reviserLog: a.log, meanwhile: func() {
		if err := handledBy(a.ch, deletion("d1", "m1", "ana", 3*time.Minute)); err != nil {
			t.Error(err)
		}
	}})
	for _, m := range []Message{said("m1", "ana", "pin 1234", time.Minute), edit("e1", "m1", "ana", "pin 5678", 2*time.Minute)} {
		if err := handledBy(b.ch, m); err != nil {
			t.Fatal(err)
		}
	}
	told := a.log.all()
	if len(told) == 0 || told[len(told)-1].Kind != RevisionDeleted {
		t.Errorf("memory heard %+v; want the deletion last", told)
	}
}

// The same with revisions off, where only the ids tell a redelivery.
func TestAnOlderDatabaseKeepsItsIDsWithTheSwitchOff(t *testing.T) {
	t.Setenv("KARMAX_COMMS_REVISIONS", "")
	chs, s, _ := accountsManager(t, false, "acct-a")
	chs[0].perChat = true
	for _, id := range []string{"acct-a/100.1", "100.2"} {
		if err := s.SaveChannelMessage(store.StoredChannelMessage{ID: id, ChannelID: "C1", ChannelType: "slack", SenderID: "ana",
			Direction: string(Inbound), Content: "old " + id}); err != nil {
			t.Fatal(err)
		}
	}
	deliverAll(t, chs[0], said("100.1", "ana", "old acct-a/100.1", 0), said("100.2", "ana", "old 100.2", 0))
	rows, err := s.ListChannelMessages("C1", 10)
	if err != nil {
		t.Fatal(err)
	}
	if n := inboundEvents(t, s); n != 0 || len(rows) != 2 {
		t.Errorf("%d events and %d rows after a redelivery; want 0 and the 2 old rows", n, len(rows))
	}
}
