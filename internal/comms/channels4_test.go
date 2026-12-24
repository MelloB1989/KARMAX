package comms

import (
	"context"
	"testing"
	"time"
)

// A reply lets a message go once: not again in its own turn, nor in a turn
// that reads the reply once more. Asked for anew in another turn, it goes.
func TestAReleasedTextAskedForAnewGoes(t *testing.T) {
	m, _, _ := twoRuns(t)
	turn := func(id string) context.Context {
		return WithRepeatFor(WithTurn(context.Background(), id), "the operator asked")
	}
	unknownSend(t, m, owed)
	if _, err := m.Begin(turn("t0"), owed); err == nil {
		t.Fatal("it went without a reply")
	}
	if _, ok := m.ReleaseSend("send again 1", time.Now().Add(time.Second)); !ok {
		t.Fatal("the reply released nothing")
	}
	p, err := m.Begin(turn("t1"), owed)
	if err != nil {
		t.Fatal(err)
	}
	_ = p.Sending()
	p.Done(nil)
	if _, err := m.Begin(turn("t1"), owed); err == nil {
		t.Fatal("the reply's own turn sent it twice")
	}
	if _, ok := m.ReleaseSend("send again 1", time.Now().Add(time.Second)); ok {
		t.Fatal("a used reply released it once more")
	}
	if _, err := m.Begin(turn("t2"), owed); err == nil {
		t.Fatal("the same reply read in another turn sent it twice")
	}
	rows, err := m.store.KVList(sendsGroup)
	if err != nil || len(rows) != 1 {
		t.Fatalf("%d rows, %v", len(rows), err)
	}
	r := ledgerRecord(t, m.store)
	r.Replied = time.Time{}
	if err := m.store.KVSet(sendsGroup, rows[0].Key, mustJSON(t, r), time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Begin(WithTurn(context.Background(), "t3"), owed); err == nil {
		t.Fatal("an identical message went though nobody asked for it")
	}
	if _, err := m.Begin(turn("t3"), owed); err != nil {
		t.Errorf("asked for anew in another turn: %v", err)
	}
}
