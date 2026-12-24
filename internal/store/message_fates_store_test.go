package store

import (
	"errors"
	"testing"
)

// A fate written from a stale read is refused, and nothing of it is
// written: of two runs deciding one message, the second decides again.
func TestAFateWrittenFromAStaleReadIsRefused(t *testing.T) {
	s := newTestStore(t)
	k := MessageKey{Service: "slack", Account: "acct-a", Chat: "C1", ID: "m1"}
	ids := []string{"acct-a/m1"}
	first, err := s.ReadFate(k, ids)
	if err != nil {
		t.Fatal(err)
	}
	stale := first
	f := first.Fate
	f.Key, f.RowID, f.Deleted = k, "acct-a/m1", true
	if err := s.WriteFate(first, ids, FateWrite{Fate: &f}); err != nil {
		t.Fatal(err)
	}
	read, err := s.ReadFate(k, ids)
	if err != nil {
		t.Fatal(err)
	}
	edited := read.Fate
	edited.Deleted = false
	// Another run's write lands between this run's read and write.
	if err := s.WriteFate(read, ids, FateWrite{Fate: &read.Fate}); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteFate(read, ids, FateWrite{Fate: &edited}); !errors.Is(err, ErrFateRace) {
		t.Errorf("written from a stale read: %v", err)
	}
	if err := s.WriteFate(stale, ids, FateWrite{Fate: &edited}); !errors.Is(err, ErrFateRace) {
		t.Errorf("written from a read made before the fate existed: %v", err)
	}
	now, err := s.ReadFate(k, ids)
	if err != nil || !now.Fate.Deleted {
		t.Errorf("the deletion was undone: %+v %v", now.Fate, err)
	}
}

// A message whose fate says it is deleted reads as deleted, whatever its
// stored text says.
func TestAHiddenMessageReadsAsDeleted(t *testing.T) {
	s := newTestStore(t)
	if err := s.SaveChannelMessage(StoredChannelMessage{ID: "acct-a/m1", ChannelID: "C1", ChannelType: "slack", Direction: "inbound", Content: "pin 1234"}); err != nil {
		t.Fatal(err)
	}
	k := MessageKey{Service: "slack", Account: "acct-a", Chat: "C1", ID: "m1"}
	read, err := s.ReadFate(k, []string{"acct-a/m1"})
	if err != nil {
		t.Fatal(err)
	}
	f := read.Fate
	f.Key, f.RowID, f.Hide = k, "acct-a/m1", true
	if err := s.WriteFate(read, []string{"acct-a/m1"}, FateWrite{Fate: &f}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListChannelMessages("C1", 10)
	if err != nil || len(rows) != 1 || rows[0].Content != "(deleted)" {
		t.Errorf("listed %+v %v", rows, err)
	}
	one, found, err := s.ChannelMessageByID("C1", []string{"acct-a/m1"})
	if err != nil || !found || one.Content != "(deleted)" {
		t.Errorf("looked up %+v %v %v", one, found, err)
	}
}

// A message stored between a run's read and its write (an arrival that
// had no fate to write) makes the write stale too: a deletion is not held
// as early for a message that is there.
func TestAMessageStoredSinceTheReadMakesItStale(t *testing.T) {
	s := newTestStore(t)
	k := MessageKey{Service: "slack", Account: "acct-a", Chat: "C1", ID: "m1"}
	ids := []string{"acct-a/m1"}
	read, err := s.ReadFate(k, ids)
	if err != nil || read.Found {
		t.Fatalf("read %+v %v", read, err)
	}
	if err := s.SaveChannelMessage(StoredChannelMessage{ID: "acct-a/m1", ChannelID: "C1", ChannelType: "slack", Direction: "inbound", Content: "pin 1234"}); err != nil {
		t.Fatal(err)
	}
	f := read.Fate
	f.Key, f.RowID, f.Held = k, "acct-a/m1", `{"ana":{"Kind":"deleted"}}`
	if err := s.WriteFate(read, ids, FateWrite{Fate: &f}); !errors.Is(err, ErrFateRace) {
		t.Errorf("held as early for a message stored meanwhile: %v", err)
	}
}
