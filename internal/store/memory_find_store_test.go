package store

import (
	"path/filepath"
	"testing"

	"go.uber.org/zap"
)

// A deleted message's words leave the find index: the note that quotes them
// goes, its document is to be built again, and the other notes stay.
func TestADeletedMessageLeavesTheFindIndex(t *testing.T) {
	s, err := New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	doc := "facts/context/move.md"
	if err := s.PutFindDoc("ns", FindDoc{Doc: doc, Updated: 1700000000, IndexedAt: 1700000000}, []FindNote{
		{Doc: doc, Fact: "a", Body: "Ravi said the office move is on the 12th, keep it quiet."},
		{Doc: doc, Fact: "b", Body: "The office move needs boxes."},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ScrubWords(Scrub{Chat: "chat-1", Words: []string{"the office move is on the 12th, keep it quiet"}}); err != nil {
		t.Fatal(err)
	}
	notes, err := s.FindNotes("ns")
	if err != nil {
		t.Fatal(err)
	}
	if len(notes) != 1 || notes[0].Fact != "b" {
		t.Errorf("notes after the deletion: %+v", notes)
	}
	docs, _ := s.FindDocs("ns")
	if len(docs) != 1 || docs[0].Updated != 0 {
		t.Errorf("the document is not marked to be built again: %+v", docs)
	}
	held, err := s.FindNotesHeld("ns", doc, []string{"a", "b"})
	if err != nil || held["a"] || !held["b"] {
		t.Errorf("held %v, %v", held, err)
	}
}
