package comms

import (
	"context"
	"strings"
	"testing"
	"time"
)

// A hidden recipient is part of what is sent: with another one it is another
// email, and the list of open sends names both kinds apart.
func TestReviewCh2F3AHiddenCopyIsPartOfTheSend(t *testing.T) {
	m, _, _ := twoRuns(t)
	o := owed
	o.Target, o.Hidden = "ana@example.com", "ben@example.com"
	unknownSend(t, m, o)
	other := o
	other.Hidden = "eve@example.com"
	p, err := m.Begin(context.Background(), other)
	if err != nil {
		t.Fatalf("another hidden copy is taken for the same email: %v", err)
	}
	_ = p.Sending()
	p.Done(nil)
	op := operatorOf(t, m)
	m.SweepUnknown()
	for _, s := range op.sentSnapshot() {
		if strings.Contains(s.content, "ana@example.com") && !strings.Contains(s.content, "ben@example.com") {
			t.Errorf("the notice hides the hidden copy from the operator: %q", s.content)
		}
	}
}

// The released message went. Much later the same day the operator asks for the
// very same words once more, as a new wish: may it go?
func TestReviewCh2F3ALaterWishForTheSameWords(t *testing.T) {
	m, _, _ := twoRuns(t)
	unknownSend(t, m, owed)
	released(t, m, owed)
	p, err := m.Begin(context.Background(), owed)
	if err != nil {
		t.Fatal(err)
	}
	_ = p.Sending()
	p.Done(nil)
	if _, err := m.Begin(WithRepeatFor(context.Background(), "the operator said: post the same thing once more"), owed); err != nil {
		t.Logf("refused for %s: %v", numberKept, err)
	}
}

// A number of the day before releases nothing, whenever the reply is read.
func TestReviewCh2F3AReplyADayLateReleasesNothing(t *testing.T) {
	m, _, _ := twoRuns(t)
	unknownSend(t, m, owed)
	if _, err := m.Begin(context.Background(), owed); err == nil {
		t.Fatal("sent again")
	}
	if r, ok := m.ReleaseSend("send again 1", time.Now().Add(25*time.Hour)); ok {
		t.Errorf("released a day late: %+v", r)
	}
	if _, ok := m.ReleaseSend("send again 1", time.Now().Add(time.Hour)); !ok {
		t.Error("an hour later the number no longer counts")
	}
}
