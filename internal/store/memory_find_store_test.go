package store

import (
	"path/filepath"
	"strings"
	"testing"

	"go.uber.org/zap"
)

// A deleted message leaves the find index by its link: the note said in it
// goes and its document is to be built again; a note that only repeats its
// words, with no link to it, stays.
func TestADeletedMessageLeavesTheFindIndex(t *testing.T) {
	s, err := New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	words := "the office move is on the 12th, keep it quiet"
	put := func(doc string, notes ...FindNote) {
		if err := s.PutFindDoc("ns", FindDoc{Doc: doc, Updated: 1700000000, IndexedAt: 1700000000}, notes); err != nil {
			t.Fatal(err)
		}
	}
	put("facts/context/move.md",
		FindNote{Fact: "a", Body: "Ravi said " + words + ".", Links: []string{"comms:wa:m9", "comms:wa:chat-1/m9"}},
		FindNote{Fact: "b", Body: "The office move needs boxes.", Links: []string{"comms:wa:m10"}})
	put("facts/context/other.md", FindNote{Fact: "c", Body: "Someone else wrote: " + words + "."})
	put("facts/context/near.md", FindNote{Fact: "d", Body: "A later message.", Links: []string{"comms:wa:m99"}})
	if err := s.ScrubWords(Scrub{Chat: "chat-1", EventIDs: []string{"comms:wa:m9"}, Words: []string{words}}); err != nil {
		t.Fatal(err)
	}
	notes, err := s.FindNotes("ns")
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	for _, n := range notes {
		kept = append(kept, n.Fact)
	}
	if strings.Join(kept, ",") != "b,d,c" && strings.Join(kept, ",") != "b,c,d" {
		t.Errorf("notes after the deletion: %v", kept)
	}
	docs, _ := s.FindDocs("ns")
	for _, d := range docs {
		if (d.Updated == 0) != (d.Doc == "facts/context/move.md") {
			t.Errorf("%s: updated %d", d.Doc, d.Updated)
		}
	}
	held, err := s.FindNotesHeld("ns", "facts/context/move.md", []string{"a", "b"})
	if err != nil || held["a"] || !held["b"] {
		t.Errorf("held %v, %v", held, err)
	}
}
