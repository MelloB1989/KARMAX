package comms

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// Each test here states what should hold; a failing one is a finding of the
// review of the once-only sends and revisions.

// A paced reply stopped before it was handed over went nowhere: the retry the
// agent makes at once goes out, with the guard on as with it off.
func TestReviewAStoppedReplyIsSentOnTheRetry(t *testing.T) {
	for _, on := range []string{"", "1"} {
		t.Run("once="+on, func(t *testing.T) {
			m, _, _ := onceManager(t)
			t.Setenv("KARMAX_COMMS_SEND_ONCE", on)
			ch := newFakeChannel("wa", "whatsapp")
			_ = m.Register(ch, "agent")
			ch.sendErr = &StoppedError{Cause: context.DeadlineExceeded}
			if err := m.Send("wa", "C1", "your order shipped"); err == nil {
				t.Fatal("a stopped send reported as sent")
			}
			ch.sendErr = nil
			if err := m.Send("wa", "C1", "your order shipped"); err != nil {
				t.Errorf("the retry of a reply that never left: %v", err)
			}
			if n := len(ch.sentSnapshot()); n != 1 {
				t.Errorf("%d messages reached the person, want 1", n)
			}
		})
	}
}

// Once told that an earlier try may have gone, the operator who asks for it
// again in words gets it.
func TestReviewARepeatAskedForAfterAnUnknownOutcomeGoesOut(t *testing.T) {
	m, s, _ := onceManager(t)
	p, err := m.Begin(context.Background(), mail)
	if err != nil {
		t.Fatal(err)
	}
	p.Done(ErrUnknownOutcome)
	pastTheWire(t, s)
	if _, err := m.Begin(operatorAsks("Please send it again", "please send it again"), mail); err != nil {
		t.Errorf("asked for again on purpose, 30 minutes later: %v", err)
	}
}

// A connection lost after the provider took the message is an unknown
// outcome, not a failure to try again.
func TestReviewAConnectionLostAfterTheSendIsNotResent(t *testing.T) {
	m, _, _ := onceManager(t)
	went := 0
	send := func(context.Context) error { went++; return fmt.Errorf("post: %w", io.ErrUnexpectedEOF) }
	defaultManager.Store(m)
	_ = Guarded(context.Background(), mail, send)
	_ = Guarded(context.Background(), mail, send)
	if went != 1 {
		t.Errorf("the provider was handed the message %d times, want 1", went)
	}
}

// One provider id in two chats of one account is two messages.
func TestReviewOneIDInTwoChatsIsTwoMessages(t *testing.T) {
	for _, on := range []string{"", "1"} {
		t.Run("revisions="+on, func(t *testing.T) {
			t.Setenv("KARMAX_COMMS_REVISIONS", on)
			chs, s, _ := accountsManager(t, false, "acct-a")
			chs[0].perChat = true
			a, b := said("1700.0001", "ana", "first chat", 0), said("1700.0001", "bob", "second chat", 0)
			b.ChannelID = "C2"
			deliverAll(t, chs[0], a, b)
			rows, err := s.ListChannelMessages("C2", 5)
			if err != nil {
				t.Fatal(err)
			}
			if n := inboundEvents(t, s); len(rows) != 1 || n != 2 {
				t.Errorf("second chat keeps %d messages and %d were handed to the agent, want 1 and 2", len(rows), n)
			}
		})
	}
}

// tablesWith names every table that holds word.
func tablesWith(t *testing.T, s *store.Store, word string) []string {
	t.Helper()
	names, err := s.DB().Query(`SELECT name FROM sqlite_master WHERE type = 'table'`)
	if err != nil {
		t.Fatal(err)
	}
	var all, out []string
	for names.Next() {
		var n string
		if err := names.Scan(&n); err != nil {
			t.Fatal(err)
		}
		all = append(all, n)
	}
	names.Close()
	for _, n := range all {
		rows, err := s.DB().Query(`SELECT * FROM "` + n + `"`)
		if err != nil {
			continue
		}
		cols, _ := rows.Columns()
		hit := false
		for rows.Next() {
			vals := make([]any, len(cols))
			for i := range vals {
				vals[i] = new(any)
			}
			if rows.Scan(vals...) != nil {
				continue
			}
			for _, v := range vals {
				x := *(v.(*any))
				if b, ok := x.([]byte); ok {
					x = string(b)
				}
				hit = hit || strings.Contains(fmt.Sprint(x), word)
			}
		}
		rows.Close()
		if hit {
			out = append(out, n)
		}
	}
	return out
}

// After a deletion no table holds the words.
func TestReviewDeletedWordsAreInNoTable(t *testing.T) {
	ch, s, _ := revisionRig(t)
	deliverAll(t, ch, said("m1", "ana", "pin 4321", 0), deletion("d1", "m1", "ana", time.Minute))
	if in := tablesWith(t, s, "4321"); len(in) > 0 {
		t.Errorf("deleted words are still in %v", in)
	}
}

// Slack sends a deletion with the deleted words ("[deleted] …"); one that is
// held does not write them down.
func TestReviewAHeldDeletionDoesNotKeepTheWords(t *testing.T) {
	ch, s, _ := revisionRig(t)
	d := deletion("d1", "never-stored", "ana", time.Minute)
	d.Content = "[deleted] pin 4321"
	deliverAll(t, ch, d)
	if in := tablesWith(t, s, "4321"); len(in) > 0 {
		t.Errorf("the deletion wrote the deleted words into %v", in)
	}
}

// Revisions held for an account that is gone do not keep a live account's
// from being decided.
func TestReviewAGoneAccountDoesNotStarveALiveOne(t *testing.T) {
	ch, s, _ := revisionRig(t)
	deliverAll(t, ch, said("m1", "ana", "hello", 0))
	add := func(account, id string, next int64) {
		held := heldRevisions{"ana": {Kind: RevisionDeleted, By: "ana", At: time.Now()}}
		k := store.MessageKey{Service: "slack", Account: account, Chat: "C1", ID: id}
		if err := s.WriteFate(store.FateRead{Fate: store.MessageFate{Key: k}}, nil, store.FateWrite{Fate: &store.MessageFate{
			Key: k, RowID: account + "/" + id, Hide: true, Held: held.String(), FirstAt: time.Now().UnixNano(), NextAt: next}}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 200; i++ {
		add("removed", fmt.Sprint("x", i), 1)
	}
	add("acct-a", "m1", 2)
	for i := 0; i < 5; i++ {
		defaultManager.Load().retryRevisions()
	}
	if got := rawText(t, s, "m1"); got != deletedText {
		t.Errorf("after five rounds the live account's deletion is undecided; stored text %q", got)
	}
}

// What memory cannot take for some chats does not keep other deletions from it.
func TestReviewAFullQueueDoesNotStarveANewDeletion(t *testing.T) {
	ch, s, log := revisionRig(t)
	later := time.Now().Add(time.Hour).UnixNano()
	for i := 0; i < 1000; i++ {
		if _, err := s.DB().Exec(`INSERT INTO revision_outbox (id, service, account, chat, message_id, seq, body, tries, next_at, created_at)
			VALUES (?, 'gchat', 'g', 'S', ?, ?, '{}', 3, ?, ?)`, fmt.Sprint("q", i), fmt.Sprint(i), i, later, time.Now().UnixNano()); err != nil {
			t.Fatal(err)
		}
	}
	deliverAll(t, ch, said("m1", "ana", "hello", 0), deletion("d1", "m1", "ana", time.Minute))
	defaultManager.Load().retryRevisions()
	if len(log.all()) != 1 {
		t.Error("memory was not told of the deletion: 1000 older rows wait in front of it")
	}
}

// A deletion of a message KARMAX never stored is told to memory, which reads
// chats itself, or to the operator: never dropped without a word.
func TestReviewADeletionOfAnUnstoredMessageIsNotDroppedSilently(t *testing.T) {
	ch, s, log := revisionRig(t)
	m := defaultManager.Load()
	op := operatorOf(t, m)
	deliverAll(t, ch, deletion("d1", "m0", "ana", time.Minute))
	if _, err := s.DB().Exec(`UPDATE message_fates SET first_at = ?, next_at = 1`, time.Now().Add(-revisionKept-time.Hour).UnixNano()); err != nil {
		t.Fatal(err)
	}
	m.retryRevisions()
	if len(log.all()) == 0 && len(op.sentSnapshot()) == 0 {
		t.Error("the deletion was given up and neither memory nor the operator was told")
	}
}

// Two deliveries, two processes: a paused run and a dead run never send twice,
// and a write lost at the ledger is not a second send. These hold.
func TestReviewAClaimTakenOverIsNotSentTwice(t *testing.T) {
	a, b, s := twoRuns(t)
	p, err := a.Begin(context.Background(), owed)
	if err != nil {
		t.Fatal(err)
	}
	endRun(t, s, a)
	q, err := b.Begin(context.Background(), owed)
	if err != nil {
		t.Fatal(err)
	}
	if err := q.Sending(); err != nil {
		t.Fatal(err)
	}
	if err := p.Sending(); !errors.Is(err, ErrDuplicateSend) {
		t.Errorf("the paused run: %v, want ErrDuplicateSend", err)
	}
	p.Done(ErrDuplicateSend)
	q.Done(nil)
	rows, _ := s.KVList(sendsGroup)
	var r SendRecord
	if len(rows) != 1 || json.Unmarshal([]byte(rows[0].Value), &r) != nil || r.State != SendSent {
		t.Errorf("ledger %+v, want one sent entry", rows)
	}
}

// Reading a long chat costs about what it did before fates.
func TestReviewReadingALongChatWithTheSwitchOff(t *testing.T) {
	_, s, _ := onceManager(t)
	tx, err := s.DB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100000; i++ {
		if _, err := tx.Exec(`INSERT INTO channel_messages (id, channel_id, channel_type, sender_id, sender_name, direction, content, reply_to_id, metadata, created_at)
			VALUES (?, 'C1', 'slack', 'ana', 'Ana', 'inbound', 'some words of a usual length for a chat', '', '{}', datetime('now', ?))`,
			fmt.Sprint("m", i), fmt.Sprintf("-%d seconds", 100000-i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	before := func() {
		rows, err := s.DB().Query(`SELECT id, channel_id, channel_type, sender_id, sender_name, direction, content, reply_to_id, metadata, created_at
			FROM channel_messages WHERE channel_id = 'C1' ORDER BY created_at DESC LIMIT 20`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
		}
		rows.Close()
	}
	best := func(f func()) time.Duration {
		d := time.Hour
		for i := 0; i < 5; i++ {
			at := time.Now()
			f()
			d = min(d, time.Since(at))
		}
		return d
	}
	was := best(before)
	is := best(func() { _, _ = s.ListChannelMessages("C1", 20) })
	t.Logf("100,000 messages: before %v, now %v", was, is)
	if is > 2*was {
		t.Errorf("reading the last 20 messages takes %v, was %v", is, was)
	}
}
