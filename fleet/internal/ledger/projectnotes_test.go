package ledger

import (
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func TestProjectNotesAreOfOneProjectAndStay(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "fleet.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Unix(1790000000, 0)
	for _, n := range []ProjectNote{
		{Project: "shop", Kind: NoteStep, Ref: "T1", Text: "The cart keeps prices in paise.", By: "agent-02", At: at},
		{Project: "shop", Kind: NoteStep, Ref: "T1", Text: "The cart keeps prices in cents.", By: "agent-02", At: at.Add(time.Hour)},
		{Project: "shop", Kind: NoteAnswer, Ref: "1", Text: "The login page is blue.", By: "lead-shop", At: at},
		{Project: "bank", Kind: NoteStep, Ref: "T1", Text: "The cart of the bank keeps prices in gold.", By: "agent-03", At: at},
	} {
		if err := db.PutProjectNote(n); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	if db, err = Open(path); err != nil { // a fleetd that starts again
		t.Fatal(err)
	}
	defer db.Close()
	got, err := db.SearchProjectNotes("shop", "in which unit are the prices of the cart?", 2, 10)
	if err != nil || len(got) != 1 || got[0].Text != "The cart keeps prices in cents." || got[0].By != "agent-02" {
		t.Fatalf("%+v %v", got, err)
	}
	for _, q := range [][2]string{{"", "cart prices"}, {"shop", ""}, {"shop", "the and"}, {"web", "cart prices"}, {"shop", "gold bank"}} {
		if got, err := db.SearchProjectNotes(q[0], q[1], 1, 10); err != nil || len(got) != 0 {
			t.Errorf("%q: %+v %v", q, got, err)
		}
	}
}

func TestASearchLooksAtTheNewestNotes(t *testing.T) {
	t.Parallel()
	db, err := Open(filepath.Join(t.TempDir(), "fleet.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for i := range notesSearched + 1 {
		n := ProjectNote{Project: "shop", Kind: NoteStep, Ref: strconv.Itoa(i), Text: "filler", By: "agent-02", At: time.Unix(int64(1790000000+i), 0)}
		if i <= 1 {
			n.Text = "kestrel " + strconv.Itoa(i)
		}
		if err := db.PutProjectNote(n); err != nil {
			t.Fatal(err)
		}
	}
	got, err := db.SearchProjectNotes("shop", "kestrel", 1, 10)
	if notesSearched != 500 || err != nil || len(got) != 1 || got[0].Ref != "1" {
		t.Fatalf("%+v %v", got, err)
	}
}
