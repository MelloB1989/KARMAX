package comms

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// released has the operator release o's send of unknown outcome with the reply
// that its refusal names.
func released(t *testing.T, m *Manager, o Outgoing) {
	t.Helper()
	_, err := m.Begin(context.Background(), o)
	if err == nil {
		t.Fatal("sent again with nobody's word")
	}
	_, reply, ok := strings.Cut(err.Error(), "Reply: ")
	if !ok {
		t.Fatalf("the refusal names no reply: %v", err)
	}
	if r, ok := m.ReleaseSend(reply, time.Now().Add(time.Second)); !ok || r.Target != o.Target || r.Text != o.Text {
		t.Fatalf("%q releases %+v, %v", reply, r, ok)
	}
}

// nextNotice lets the hour of the last notice pass.
func nextNotice(t *testing.T, s *store.Store) {
	t.Helper()
	if err := s.KVDelete(noticeGroup, noticeKey); err != nil {
		t.Fatal(err)
	}
}

// Only the closed form releases a send; whatever else the operator says, with
// it or instead of it, does not.
func TestOnlyTheClosedFormReleases(t *testing.T) {
	for said, no := range map[string]int{
		"send again 2": 2, "Send again 2.": 2, "  SEND  AGAIN 2 ": 2, "send again 2 👍": 2, "👍 Send again 2": 2,
	} {
		if got, ok := sendAgain(said); !ok || got != no {
			t.Errorf("%q: %d, %v", said, got, ok)
		}
	}
	for _, said := range []string{"", "send again", "Send again.", "No.", "Thanks", "yes", "👍", "send it again", "send again?", "do not send again 2", "don't send again 2", "send again 2 no",
		"send again 2 and 3", "send again 2 👎", "send again 0", "send again -2", "> send again 2", "\"send again 2\"", "send again 2\nno wait", "resend 2", "sendagain 2"} {
		if no, ok := sendAgain(said); ok {
			t.Errorf("%q releases %d", said, no)
		}
	}
}

// After a lost send a repeat that is only marked is refused, at once and
// later; the operator's reply lets that one message go again, once.
func TestARepeatAfterALostSendNeedsTheOperatorsReply(t *testing.T) {
	m, _, s := twoRuns(t)
	p, err := m.Begin(context.Background(), owed)
	if err != nil {
		t.Fatal(err)
	}
	_ = p.Sending()
	p.Done(ErrUnknownOutcome)
	marked := WithRepeatFor(context.Background(), "the operator wants it")
	if _, err = m.Begin(marked, owed); err == nil || !strings.Contains(err.Error(), "do not send it again yet") || strings.Contains(err.Error(), "Reply:") {
		t.Errorf("at once: %v", err)
	}
	pastTheWire(t, s)
	if _, err = m.Begin(marked, owed); err == nil || !strings.HasSuffix(err.Error(), "Reply: send again 1") {
		t.Errorf("later: %v", err)
	}
	now := time.Now().Add(time.Second)
	for _, said := range []string{"No.", "Thanks", "send it again", "send again 2"} {
		if _, ok := m.ReleaseSend(said, now); ok {
			t.Errorf("%q releases it", said)
		}
	}
	if _, ok := m.ReleaseSend("send again 1", now.Add(-time.Minute)); ok {
		t.Error("said before it was asked, it releases it")
	}
	if _, err = m.Begin(marked, owed); err == nil {
		t.Fatal("sent again with nobody's word")
	}
	if _, ok := m.ReleaseSend("Send again 1 👍", now); !ok {
		t.Fatal("the operator's reply releases nothing")
	}
	other := owed
	other.Target = "spaces/B"
	unknownSend(t, m, other)
	if _, err = m.Begin(marked, other); err == nil {
		t.Error("the reply lets a message to somebody else go")
	}
	p, err = m.Begin(context.Background(), owed)
	if err != nil {
		t.Fatalf("released: %v", err)
	}
	_ = p.Sending()
	p.Done(ErrUnknownOutcome)
	pastTheWire(t, s)
	if _, err = m.Begin(marked, owed); err == nil {
		t.Error("one reply let it go twice")
	}
	if _, ok := m.ReleaseSend("send again 1", now); ok {
		t.Error("the used number releases it again")
	}
}

// The notice names the number, and only the number releases, also when one
// send alone is open. After a day it is void, and the send gets a new one.
func TestANumberIsNeededAndCountsForADay(t *testing.T) {
	m, _, s := twoRuns(t)
	op := operatorOf(t, m)
	unknownSend(t, m, owed)
	m.SweepUnknown()
	if sent := op.sentSnapshot(); len(sent) != 1 || !strings.Contains(sent[0].content, "\n- 1: to spaces/A ") || !strings.HasSuffix(sent[0].content, "\nReply: send again 1") {
		t.Fatalf("the notice says %+v", sent)
	}
	now := time.Now().Add(time.Second)
	if _, ok := m.ReleaseSend("Send again", now); ok {
		t.Error("released without its number")
	}
	if _, ok := m.ReleaseSend("send again 1", now.Add(25*time.Hour)); ok {
		t.Error("released by a reply of the day after")
	}
	rows, _ := s.KVList(sendsGroup)
	r := mustRecord(t, rows[0].Value)
	r.Asked = r.Asked.Add(-25 * time.Hour)
	if err := s.KVSet(sendsGroup, rows[0].Key, mustJSON(t, r), time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.ReleaseSend("send again 1", r.Asked.Add(time.Hour)); ok {
		t.Error("released by a day-old reply that comes only now")
	}
	if _, err := m.Begin(context.Background(), owed); err == nil || !strings.HasSuffix(err.Error(), "Reply: send again 2") {
		t.Errorf("asked again: %v", err)
	}
	if r, ok := m.ReleaseSend("send again 2", now.Add(time.Second)); !ok || r.Target != owed.Target {
		t.Errorf("by its new number: %+v, %v", r, ok)
	}
}

// The provider is asked first: what it has is not sent again even when
// released, and what it does not have needs no release.
func TestARepeatLooksFirst(t *testing.T) {
	for _, has := range []bool{true, false} {
		m, _, _ := twoRuns(t)
		o := owed
		unknownSend(t, m, o)
		if has {
			released(t, m, o)
		}
		o.Check = func(context.Context, time.Time) (bool, error) { return has, nil }
		_, err := m.Begin(WithRepeat(context.Background()), o)
		if has && !errors.Is(err, ErrDuplicateSend) || !has && err != nil {
			t.Errorf("the provider has it: %v; the repeat: %v", has, err)
		}
		if has && !strings.Contains(err.Error(), "reached "+o.Target+" at ") {
			t.Errorf("the refusal does not say when it went: %v", err)
		}
	}
}

// An outcome the ledger would not take is there after a restart.
func TestAnOutcomeTheLedgerRefusedOutlivesTheRun(t *testing.T) {
	a, b, s := twoRuns(t)
	dir := t.TempDir()
	a.SetSpool(dir)
	p, err := a.Begin(context.Background(), owed)
	if err != nil {
		t.Fatal(err)
	}
	_ = p.Sending()
	if _, err := s.DB().Exec(`ALTER TABLE kv_memory RENAME TO away`); err != nil {
		t.Fatal(err)
	}
	p.Done(nil)
	if _, err := s.DB().Exec(`ALTER TABLE away RENAME TO kv_memory`); err != nil {
		t.Fatal(err)
	}
	endRun(t, s, a)
	pastTheWire(t, s)
	op := operatorOf(t, b)
	b.SetSpool(dir)
	b.SweepUnknown()
	if sent := op.sentSnapshot(); len(sent) != 0 {
		t.Errorf("the operator is told %q of a message that went", sent[0].content)
	}
	rows, _ := s.KVList(sendsGroup)
	if len(rows) != 1 || mustRecord(t, rows[0].Value).State != SendSent {
		t.Errorf("the ledger holds %+v", rows)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Errorf("%d files left", len(left))
	}
}

// Whoever waits for an answer is named before those who do not.
func TestANoticeNamesWhoWaitsFirst(t *testing.T) {
	m, _, s := twoRuns(t)
	op := operatorOf(t, m)
	for _, to := range []string{"A", "B", "C", "D", "waits"} {
		o := owed
		o.Target = to
		unknownSend(t, m, o)
	}
	if err := s.SaveChannelMessage(store.StoredChannelMessage{ID: "q", ChannelID: "waits", ChannelType: "gchat", Direction: string(Inbound), Content: "when is it ready?"}); err != nil {
		t.Fatal(err)
	}
	m.SweepUnknown()
	sent := op.sentSnapshot()
	if len(sent) != 1 {
		t.Fatalf("%d notices", len(sent))
	}
	if _, list, _ := strings.Cut(sent[0].content, ": to "); !strings.HasPrefix(list, "waits ") {
		t.Errorf("the notice says %q", sent[0].content)
	}
}

// Only what is known to come before the send is a refusal. The refusals are
// the whole lines `wacli send` prints.
func TestOnlyKnownRefusalsAreRefusals(t *testing.T) {
	for words, refused := range map[string]bool{
		`send: no matches found for "Dev"`:   true,
		`send: reference is required`:        true,
		`send: reference "Dev" is ambiguous`: true,
		`send: reference "Dev" is ambiguous: Dev <1@s.whatsapp.net>, Dev Two <2@s.whatsapp.net>`:  true,
		"send: DND mode is off; automation is disabled":                                           true,
		"send: chat 15550009999@s.whatsapp.net is locked":                                         true,
		"send: text or media_path required":                                                       true,
		"send: read media file: open /tmp/x: no such file or directory":                           true,
		"send: upload media: failed to refresh media connection: timeout":                         true,
		"send: client is not connected":                                                           true,
		"send: WhatsApp client is not connected":                                                  true,
		`send: Post "http://127.0.0.1:1/send": dial tcp 127.0.0.1:1: connect: connection refused`: true,
		"DND mode is off; automation is disabled":                                                 true,
		"":                                     false,
		"send:":                                false,
		"send: database is locked":             false,
		"send: database table is locked":       false,
		"send: no space left on device":        false,
		"send: constraint failed: messages":    false,
		"send: something nobody has seen yet":  false,
		"send: request failed with status 500": false,
		`send: Post "http://127.0.0.1:1/send": context deadline exceeded`: false,
		"resend: chat 15550009999@s.whatsapp.net is locked":               false,
		"database is locked": false,
	} {
		if LostWords(words) == refused {
			t.Errorf("%q: a refusal %v, want %v", words, !refused, refused)
		}
	}
}

// KARMAX before accounts and chats were in an id stores a message under the
// provider's bare id. After a downgrade it finds that id taken.
func TestADowngradeToBareIDsKnowsARedelivery(t *testing.T) {
	chs, s, _ := accountsManager(t, false, "acct-a", "acct-b")
	chs[0].perChat = true
	deliverAll(t, chs[0], said("100.1", "ana", "pay the invoice", 0))
	deliverAll(t, chs[1], said("100.1", "ana", "pay the invoice", 0)) // the other account's own copy
	if n := inboundEvents(t, s); n != 2 {
		t.Errorf("%d turns, want one for each account", n)
	}
	err := s.SaveChannelMessage(store.StoredChannelMessage{ID: "100.1", ChannelID: "C1", ChannelType: "slack", Direction: string(Inbound), Content: "pay the invoice"})
	if err == nil || !isDuplicateMessage(err) {
		t.Errorf("the old KARMAX stores the redelivery as a new message: %v", err)
	}
	if rows, _ := s.ListChannelMessages("C1", 10); len(rows) != 2 {
		t.Errorf("the chat shows %d messages, want each account's copy and no mark", len(rows))
	}
}

// A bare id is marked only for a channel whose provider may deliver again, and
// for a week.
func TestABareIDIsMarkedOnlyWhereNeededAndForAWeek(t *testing.T) {
	chs, s, _ := accountsManager(t, false, "acct-a")
	marks := func() (n int) {
		if err := s.DB().QueryRow(`SELECT COUNT(*) FROM channel_messages WHERE channel_id = ''`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	chs[0].inbox <- said("1", "ana", "one", 0) // no Done: the channel has answered its provider
	for range 500 {
		if rows, _ := s.ListChannelMessages("C1", 10); len(rows) == 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if n := marks(); n != 0 {
		t.Errorf("%d marks for a message the provider has done with", n)
	}
	deliverAll(t, chs[0], said("2", "ana", "two", 0))
	if n := marks(); n != 1 {
		t.Errorf("%d marks, want 1", n)
	}
	if err := s.PruneMessageMarks(time.Now().Add(-markKept)); err != nil || marks() != 1 {
		t.Errorf("a new mark is pruned (%v)", err)
	}
	if err := s.PruneMessageMarks(time.Now().Add(time.Minute)); err != nil || marks() != 0 {
		t.Errorf("an old mark stays (%v)", err)
	}
	if rows, _ := s.ListChannelMessages("C1", 10); len(rows) != 2 {
		t.Errorf("%d messages left, want 2", len(rows))
	}
}
