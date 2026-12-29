package memory

import (
	"context"
	"strings"
	"testing"
)

// words is how many rows of the outbox hold a text anywhere.
func (r *outRig) words(text string) (n int) {
	r.t.Helper()
	if err := r.db.DB().QueryRow(`SELECT COUNT(*) FROM memory_outbox WHERE entry LIKE ? OR was LIKE ? OR reason LIKE ?`,
		"%"+text+"%", "%"+text+"%", "%"+text+"%").Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

// A row that is done has no words, and its handle still names its fact.
func TestADoneRowKeepsNoWords(t *testing.T) {
	r := newOutRig(t)
	ctx := context.Background()
	got := r.save("kite", "The staging host of Kite is alder.")
	if r.words("alder") != 1 {
		t.Fatal("a queued row must keep its words until they are sent")
	}
	r.settle()
	if n := r.words("alder"); n != 0 {
		t.Errorf("%d done rows hold the words", n)
	}
	e, err := r.m.load(ctx, got.ID)
	if err != nil || e == nil || e.ID != got.ID || !strings.Contains(e.Content, "alder") {
		t.Fatalf("the handle finds %+v, %v", e, err)
	}
	if s := r.m.SourceOfFacts([]string{got.ID}); s.Audience != Internal("test").Audience || s.Channel != Internal("test").Channel {
		t.Errorf("where it came from is lost: %+v", s)
	}
	if err := r.m.Update(WithEveryMemory(ctx), got.ID, "The staging host of Kite is birch."); err != nil {
		t.Fatal(err)
	}
	r.settle()
	if r.stored("alder") != 0 || r.stored("birch") != 1 {
		t.Error("an edit by the handle of a done row did not replace its fact")
	}
	if n := r.words("alder") + r.words("birch"); n != 0 {
		t.Errorf("%d done rows hold the words", n)
	}
	if e, err := r.m.load(ctx, got.ID); err != nil || e != nil {
		t.Errorf("the handle of a replaced fact finds %+v, %v", e, err)
	}
}

// A row that never went out loses its words when a later one makes it moot.
func TestAMootRowKeepsNoWords(t *testing.T) {
	r := newOutRig(t)
	r.down(true)
	got := r.save("kite", "The staging host of Kite is alder.")
	if err := r.m.Forget(WithEveryMemory(context.Background()), got.ID); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := r.db.DB().QueryRow(`SELECT COUNT(*) FROM memory_outbox WHERE status = 'settled' AND entry || was LIKE '%alder%'`).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d settled rows hold the words, %v", left, err)
	}
}

// A deleted message leaves the queue at once, whether its fact was sent or
// not and though the store is away, and the store once it is back.
func TestADeletionReachesAQueuedRow(t *testing.T) {
	for _, sent := range []bool{false, true} {
		r := newFactsRig(t)
		if !sent {
			r.down(true)
		}
		said := r.message("ana", host("alder", KindStated))
		r.learn(said)
		if sent {
			r.settle()
			r.down(true)
		} else if r.pass(); r.words("alder") == 0 {
			t.Fatal("nothing is queued; the test needs it")
		}
		if err := r.m.Unsay(context.Background(), said.Source); err != nil {
			t.Fatal(err)
		}
		if n := r.words("alder"); n != 0 {
			t.Errorf("sent %v: %d rows hold a deleted message's words", sent, n)
		}
		r.down(false)
		r.clock.advance(day / 24)
		r.settle()
		if f := r.files(); len(f) != 0 {
			t.Errorf("sent %v: the store has %q", sent, f)
		}
		if n := r.words("alder"); n != 0 {
			t.Errorf("sent %v: %d rows hold the words after the flush", sent, n)
		}
	}
}
