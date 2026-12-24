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

// A message stored by the new binary, delivered again to the old one after a
// downgrade (which knows no chat in an id), is handled twice.
func TestReviewCh2ADowngradeHandlesARedeliveryTwice(t *testing.T) {
	chs, s, _ := accountsManager(t, false, "acct-a")
	ch := chs[0]
	ch.perChat = true
	deliverAll(t, ch, said("100.1", "ana", "pay the invoice", 0))
	ch.perChat = false // the old binary's ids
	deliverAll(t, ch, said("100.1", "ana", "pay the invoice", 0))
	if n := inboundEvents(t, s); n != 1 {
		t.Errorf("one message, %d turns after a downgrade", n)
	}
	gone := deletion("d1", "100.1", "ana", time.Minute)
	deliverAll(t, ch, gone)
	rows, _ := s.ListChannelMessages("C1", 10)
	for _, r := range rows {
		if r.Content == "pay the invoice" {
			t.Errorf("deleted under the old binary, row %s keeps its words", r.ID)
		}
	}
}

// With the switches off: a redelivery, an edit and a deletion of a message
// the old binary stored find it, in its own chat only.
func TestReviewCh2OldRowsWithTheSwitchesOff(t *testing.T) {
	chs, s, _ := accountsManager(t, false, "acct-a")
	ch := chs[0]
	deliverAll(t, ch, said("100.1", "ana", "old words", 0))
	ch.perChat = true
	other := said("100.1", "bob", "another chat", 0)
	other.ChannelID = "C2"
	deliverAll(t, ch, said("100.1", "ana", "old words", 0), other)
	if n := inboundEvents(t, s); n != 2 {
		t.Errorf("%d turns, want one for each chat's message", n)
	}
	deliverAll(t, ch, deletion("d1", "100.1", "ana", time.Minute))
	rows, _ := s.ListChannelMessages("C1", 10)
	for _, r := range rows {
		if strings.Contains(r.Content, "old words") {
			t.Errorf("row %s keeps the deleted words", r.ID)
		}
	}
	if rows, _ = s.ListChannelMessages("C2", 10); len(rows) != 1 || rows[0].Content != "another chat" {
		t.Errorf("the other chat holds %+v", rows)
	}
}

// Right after a send whose answer was lost, a session that only wants to try
// again sets repeat, as the refusal itself suggests.
func TestReviewCh2ARetryWithRepeatDoublesAMessageStillUnderWay(t *testing.T) {
	m, _, _ := twoRuns(t)
	p, err := m.Begin(context.Background(), owed)
	if err != nil {
		t.Fatal(err)
	}
	_ = p.Sending()
	p.Done(ErrUnknownOutcome)
	_, err = m.Begin(context.Background(), owed)
	if err == nil {
		t.Fatal("the retry was not refused")
	}
	if strings.Contains(err.Error(), "do not send it again yet") && strings.Contains(err.Error(), "repeat: true") {
		t.Errorf("one refusal says both: %v", err)
	}
	if _, err = m.Begin(WithRepeatFor(context.Background(), "retry, the first one failed"), owed); err == nil {
		t.Error("a repeat went out seconds after the lost send, with no look at the provider")
	}
}

// An hour in which one send in five minutes is lost, on one account.
func TestReviewCh2NoticesInABadHour(t *testing.T) {
	m, _, s := twoRuns(t)
	op := operatorOf(t, m)
	fiveMinutes := func() {
		if _, err := s.DB().Exec(`UPDATE channel_messages SET created_at = datetime(created_at, '-5 minutes')`); err != nil {
			t.Fatal(err)
		}
		if _, err := s.DB().Exec(`UPDATE kv_memory SET expires_at = datetime(expires_at, '-5 minutes') WHERE grp = ?`, noticeGroup); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 12 {
		fiveMinutes()
		o := owed
		o.Text = fmt.Sprintf("report %d is ready", i)
		unknownSend(t, m, o)
		m.SweepUnknown()
	}
	for range 3 {
		fiveMinutes()
		m.SweepUnknown()
	}
	// One notice at once, for the first; an hour later one for the other 11:
	// their count, three of them, and where all are listed.
	sent := op.sentSnapshot()
	if len(sent) != 2 {
		t.Fatalf("%d notices, want one now and one an hour later", len(sent))
	}
	last := sent[1].content
	if !strings.Contains(last, "11 messages") || strings.Count(last, "\n- to ") != 3 || !strings.Contains(last, "8 more") || !strings.Contains(last, "karmax sends") {
		t.Errorf("the second notice says %q", last)
	}
	all, err := UnsettledSends(s)
	if err != nil || len(all) != 12 {
		t.Fatalf("%d of 12 lost sends listed (%v)", len(all), err)
	}
	for _, r := range all {
		if !r.Told {
			t.Errorf("%q is counted in no notice", r.Text)
		}
	}
}

// A command line client that failed after WhatsApp took the message.
func TestReviewCh2AFullDiskAfterTheSendIsNoRefusal(t *testing.T) {
	for _, s := range []string{"database or disk is full", "disk I/O error", "attempt to write a readonly database"} {
		if !LostWords(s) {
			t.Errorf("%q is taken for a refusal", s)
		}
	}
}

// Through the manager: a stranger's own message, deleted by the stranger.
func TestReviewCh2AStrangerCanBlankAStandingJob(t *testing.T) {
	t.Setenv("KARMAX_COMMS_REVISIONS", "1")
	chs, s, _ := accountsManager(t, false, "acct-a")
	const words = "Send the monthly statement to the accountant"
	if _, err := s.DB().Exec(`INSERT INTO scheduled_jobs (id, name, cron, agent_id, payload) VALUES ('j', 'n', '0 9 1 * *', 'a', ?)`, `{"prompt":"`+words+`"}`); err != nil {
		t.Fatal(err)
	}
	deliverAll(t, chs[0], said("m1", "stranger", words, 0), deletion("d1", "m1", "stranger", time.Minute))
	var got string
	if err := s.DB().QueryRow(`SELECT payload FROM scheduled_jobs`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, words) {
		t.Errorf("the operator's job now reads %s", got)
	}
}

// The ledger still knows a send after its words were scrubbed out of it.
func TestReviewCh2AScrubbedLedgerStillRefusesADouble(t *testing.T) {
	m, _, s := twoRuns(t)
	o := owed
	o.Text = "The report for Example Traders is ready."
	p, err := m.Begin(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	_ = p.Sending()
	p.Done(ErrUnknownOutcome)
	if err := s.ScrubWords(store.Scrub{Chat: "C1", Words: []string{o.Text}, Since: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Begin(context.Background(), o); !errors.Is(err, ErrUnknownOutcome) {
		t.Errorf("after a scrub the same send gets %v", err)
	}
}
