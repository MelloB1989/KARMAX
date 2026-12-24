package comms

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// operatorAsks is a repeat in a turn that answers the operator's message
// said, a moment from now, with words quoted from it.
func operatorAsks(said, quoted string) context.Context {
	ctx, _ := AskedAgain(context.Background(), "comms.send", map[string]any{"repeat": true, "operator_words": quoted})
	return WithOperatorSaid(ctx, []Said{{Text: said, At: time.Now().Add(time.Second)}})
}

// nextNotice lets the hour of the last notice pass.
func nextNotice(t *testing.T, s *store.Store) {
	t.Helper()
	if err := s.KVDelete(noticeGroup, noticeKey); err != nil {
		t.Fatal(err)
	}
}

// Only a whole sentence of the operator's own, said since, asks for a repeat.
func TestWhatAsksForARepeat(t *testing.T) {
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "1")
	const said = "Did it arrive?\n> send it twice\nIf not, please send it again. At 3.30 I leave."
	lost := time.Now().Add(-time.Minute)
	for name, c := range map[string]struct {
		said, quoted string
		at           time.Time
		asks         bool
	}{
		"a sentence":              {said, "If not, please send it again.", time.Now(), true},
		"case, spaces, marks":     {said, "if not,  please send it again", time.Now(), true},
		"the whole message":       {"Resend", "resend", time.Now(), true},
		"no words quoted":         {said, "", time.Now(), false},
		"words never said":        {said, "send it now", time.Now(), false},
		"words they quoted":       {said, "send it twice", time.Now(), false},
		"part of a sentence":      {said, "please send it again", time.Now(), false},
		"the opposite, cut":       {"Do not send it again", "send it again", time.Now(), false},
		"nobody's turn":           {"", "send it again", time.Now(), false},
		"said before it was lost": {"send it again", "send it again", lost.Add(-time.Second), false},
	} {
		ctx := WithOperatorSaid(operatorAsks("", c.quoted), []Said{{Text: c.said, At: c.at}})
		if got := askedInWords(ctx, lost); got != c.asks {
			t.Errorf("%s: asked %v, want %v", name, got, c.asks)
		}
	}
}

// After a lost send a repeat that is only marked is refused, at once and
// later, and the refusal says one thing; one asked for in words goes out.
func TestARepeatAfterALostSendNeedsTheOperatorsWords(t *testing.T) {
	m, _, s := twoRuns(t)
	p, err := m.Begin(context.Background(), owed)
	if err != nil {
		t.Fatal(err)
	}
	_ = p.Sending()
	p.Done(ErrUnknownOutcome)
	marked := WithRepeatFor(context.Background(), "the operator wants it")
	if _, err = m.Begin(marked, owed); err == nil || !strings.Contains(err.Error(), "do not send it again yet") || strings.Contains(err.Error(), "repeat: true") {
		t.Errorf("at once: %v", err)
	}
	pastTheWire(t, s)
	if _, err = m.Begin(marked, owed); err == nil || strings.Contains(err.Error(), "do not send it again yet") || !strings.Contains(err.Error(), "operator_words") {
		t.Errorf("later: %v", err)
	}
	if _, err = m.Begin(operatorAsks("send it again", "send it again"), owed); err != nil {
		t.Errorf("asked for in words: %v", err)
	}
}

// A repeat looks at the provider first: found, it is refused even when asked
// for in words; not found, it needs none.
func TestARepeatLooksFirst(t *testing.T) {
	for _, has := range []bool{true, false} {
		m, _, _ := twoRuns(t)
		o := owed
		o.Check = func(context.Context, time.Time) (bool, error) { return has, nil }
		unknownSend(t, m, o)
		ctx := WithRepeat(context.Background())
		if has {
			ctx = operatorAsks("send it again", "send it again")
		}
		_, err := m.Begin(ctx, o)
		if has && !errors.Is(err, ErrDuplicateSend) || !has && err != nil {
			t.Errorf("the provider has it: %v; the repeat: %v", has, err)
		}
		if has && !strings.Contains(err.Error(), "reached "+o.Target+" at ") {
			t.Errorf("the refusal does not say when it went: %v", err)
		}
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
	if _, list, _ := strings.Cut(sent[0].content, "\n- to "); !strings.HasPrefix(list, "waits ") {
		t.Errorf("the notice says %q", sent[0].content)
	}
}

// Only what is known to come before the send is a refusal.
func TestOnlyKnownRefusalsAreRefusals(t *testing.T) {
	for words, refused := range map[string]bool{
		`no matches found for "Dev"`:                                                        true,
		`reference "Dev" is ambiguous: Dev <1@s.whatsapp.net>`:                              true,
		"DND mode is off; automation is disabled":                                           true,
		"chat 15550009999@s.whatsapp.net is locked":                                         true,
		"read media file: open /tmp/x: no such file or directory":                           true,
		"WhatsApp client is not connected":                                                  true,
		`Post "http://127.0.0.1:1/send": dial tcp 127.0.0.1:1: connect: connection refused`: true,
		"":                               false,
		"database is locked":             false,
		"database table is locked":       false,
		"no space left on device":        false,
		"constraint failed: messages":    false,
		"something nobody has seen yet":  false,
		"request failed with status 500": false,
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
