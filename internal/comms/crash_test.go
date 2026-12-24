package comms

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// Every write is a crash point: the store stops taking writes after write
// n, for every n, as a process that died there would; then a new run starts
// on the same database, the provider delivers everything again, and the
// retry loop runs. At the end no deleted word is readable, nothing deleted
// is told back to memory as standing, and a message in another chat is
// untouched.

// crashAfter makes every write to the tables these paths touch fail after
// the first n.
func crashAfter(t *testing.T, s *store.Store, n int) {
	t.Helper()
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS crash_count (n INTEGER NOT NULL)`,
		`DELETE FROM crash_count`,
		`INSERT INTO crash_count (n) VALUES (0)`,
	}
	for _, tbl := range []string{"channel_messages", "message_fates", "revision_outbox", "kv_memory"} {
		for _, op := range []string{"INSERT", "UPDATE", "DELETE"} {
			stmts = append(stmts, fmt.Sprintf(`CREATE TRIGGER crash_%s_%s BEFORE %s ON %s BEGIN
				UPDATE crash_count SET n = n + 1;
				SELECT RAISE(ABORT, 'crashed') WHERE (SELECT n FROM crash_count) > %d;
			END`, tbl, op, op, tbl, n))
		}
	}
	for _, q := range stmts {
		if _, err := s.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
}

// restarted lets writes through again and says how many were made (a
// write that failed is rolled back with its count).
func restarted(t *testing.T, s *store.Store) int {
	t.Helper()
	var got int
	if err := s.DB().QueryRow(`SELECT n FROM crash_count`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	for _, tbl := range []string{"channel_messages", "message_fates", "revision_outbox", "kv_memory"} {
		for _, op := range []string{"INSERT", "UPDATE", "DELETE"} {
			if _, err := s.DB().Exec(fmt.Sprintf(`DROP TRIGGER crash_%s_%s`, tbl, op)); err != nil {
				t.Fatal(err)
			}
		}
	}
	return got
}

// noCrash is a crash point past every write.
const noCrash = 1 << 30

// aRun is one process: a manager on the database, with its channel.
type aRun struct {
	mgr  *Manager
	ch   *fakeChannel
	log  *reviserLog
	stop context.CancelFunc
}

func startRun(t *testing.T, path string) *aRun {
	t.Helper()
	s, err := store.New(path, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	mgr := NewManager(bus.NewLog(s, store.DefaultWorkspace, zap.NewNop()), s, zap.NewNop())
	mgr.durableAck = true
	ch := newFakeChannel("acct-a", "slack")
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
	return &aRun{mgr: mgr, ch: ch, log: log, stop: stop}
}

// inChat is said in another chat.
func inChat(m Message, chat string) Message {
	m.ChannelID = chat
	return m
}

// theDay is what the provider delivers, in its order: words, an edit of
// them, their deletion; a deletion before its message; and a message in
// another chat. (Its id differs: channel_messages keys a row by account and
// provider id alone, so one id in two chats of one account is one row, as it
// was before fates.)
func theDay() []Message {
	return []Message{
		said("m1", "ana", "pin 1234", time.Minute),
		edit("e1", "m1", "ana", "pin 5678", 2*time.Minute),
		deletion("d2", "m2", "ana", 3*time.Minute),
		deletion("d1", "m1", "ana", 4*time.Minute),
		edit("e3", "m1", "ana", "pin 9999", 5*time.Minute),
		said("m2", "ana", "code 4242", time.Minute),
		inChat(said("m7", "bo", "hello there", time.Minute), "C2"),
	}
}

var deletedWords = []string{"1234", "5678", "9999", "4242"}

func TestEveryWriteIsACrashPoint(t *testing.T) {
	t.Setenv("KARMAX_COMMS_REVISIONS", "1")
	writes := noCrash
	for n := 0; n <= writes; n++ {
		path := filepath.Join(t.TempDir(), "karmax.db")
		first := startRun(t, path)
		at := n
		if n == writes || writes == noCrash {
			at = noCrash // the whole day, uncrashed: it counts the writes
		}
		crashAfter(t, first.mgr.store, at)
		for _, m := range theDay() {
			_ = handledBy(first.ch, m) // fails once crashed
		}
		first.stop()
		made := restarted(t, first.mgr.store)
		if writes == noCrash {
			writes, n = made, -1
			t.Logf("the day makes %d writes", made)
			continue
		}

		again := startRun(t, path)
		for _, m := range theDay() {
			if err := handledBy(again.ch, m); err != nil {
				t.Fatalf("crash after write %d: delivered again: %v", n, err)
			}
		}
		dueNow(t, again.mgr.store)
		again.mgr.retryRevisions()
		checkTheDay(t, n, again.mgr.store, append(first.log.all(), again.log.all()...))
	}
}

func checkTheDay(t *testing.T, n int, s *store.Store, told []Revised) {
	t.Helper()
	for _, chat := range []string{"C1", "C2"} {
		rows, err := s.ListChannelMessages(chat, 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			for _, w := range deletedWords {
				if strings.Contains(r.Content, w) {
					t.Errorf("crash after write %d: %s %s reads %q", n, chat, r.ID, r.Content)
				}
			}
		}
	}
	raw, err := s.DB().Query(`SELECT id, content FROM channel_messages`)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	other := false
	for raw.Next() {
		var id, content string
		if err := raw.Scan(&id, &content); err != nil {
			t.Fatal(err)
		}
		for _, w := range deletedWords {
			if strings.Contains(content, w) {
				t.Errorf("crash after write %d: %s still stores %q", n, id, content)
			}
		}
		other = other || content == "hello there"
	}
	if !other {
		t.Errorf("crash after write %d: the other chat's message is gone", n)
	}
	last := map[string]Revised{}
	for _, r := range told {
		if r.Chat == "C2" {
			t.Errorf("crash after write %d: told of the other chat's message: %+v", n, r)
		}
		last[r.MessageID] = r
	}
	for _, id := range []string{"m1", "m2"} {
		if r, ok := last[id]; !ok || r.Kind != RevisionDeleted {
			t.Errorf("crash after write %d: memory last heard of %s: %+v", n, id, r)
		}
	}
}

// Two runs on one database take the same day at once, each delivering
// everything: the end is the same as one run's.
func TestTwoRunsTakeOneDay(t *testing.T) {
	t.Setenv("KARMAX_COMMS_REVISIONS", "1")
	path := filepath.Join(t.TempDir(), "karmax.db")
	a, b := startRun(t, path), startRun(t, path)
	b.mgr.SetReviser(a.log) // one log: what memory heard, in the order it did
	var wg sync.WaitGroup
	for _, r := range []*aRun{a, b} {
		wg.Add(1)
		go func(r *aRun) {
			defer wg.Done()
			for _, m := range theDay() {
				_ = handledBy(r.ch, m)
			}
		}(r)
	}
	wg.Wait()
	for _, r := range []*aRun{a, b} {
		for _, m := range theDay() {
			if err := handledBy(r.ch, m); err != nil {
				t.Fatalf("delivered again: %v", err)
			}
		}
	}
	dueNow(t, a.mgr.store)
	a.mgr.retryRevisions()
	b.mgr.retryRevisions()
	checkTheDay(t, -1, a.mgr.store, a.log.all())
}

// Every write of a send is a crash point: after a restart and the same
// send asked for again, and a sweep, it went out at most once, and when it
// did not go out again the operator was told.
func TestEverySendWriteIsACrashPoint(t *testing.T) {
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "1")
	writes := noCrash
	for n := 0; n <= writes; n++ {
		path := filepath.Join(t.TempDir(), "karmax.db")
		first := startRun(t, path)
		at := n
		if n == writes || writes == noCrash {
			at = noCrash
		}
		crashAfter(t, first.mgr.store, at)
		sent := 0
		send := func(m *Manager) error {
			p, err := m.Begin(context.Background(), owed)
			if err != nil {
				return err
			}
			if err := p.Sending(); err != nil {
				p.Done(err)
				return err
			}
			if err := AtWire(p.Wire(context.Background())); err != nil {
				p.Done(err)
				return err
			}
			sent++
			p.Done(nil)
			return nil
		}
		_ = send(first.mgr)
		first.stop()
		made := restarted(t, first.mgr.store)
		if writes == noCrash {
			writes, n = made, -1
			t.Logf("a send makes %d writes", made)
			continue
		}
		if err := first.mgr.store.KVDelete(runsGroup, first.mgr.runID()); err != nil {
			t.Fatal(err)
		}
		pastTheWire(t, first.mgr.store)

		again := startRun(t, path)
		op := operatorOf(t, again.mgr)
		errAgain := send(again.mgr)
		pastTheWire(t, again.mgr.store)
		again.mgr.SweepUnknown()
		if sent > 1 {
			t.Errorf("crash after write %d: sent %d times", n, sent)
		}
		if sent == 0 && len(op.sentSnapshot()) == 0 {
			t.Errorf("crash after write %d: never sent, nobody told (%v)", n, errAgain)
		}
	}
}
