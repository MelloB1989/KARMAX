package ledger

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// A ledger from before attached files is opened, keeps its messages and takes files.
func TestReviewALedgerFromBeforeFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "l.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`DROP TABLE files`, `DROP TABLE file_places`, `DROP TABLE file_grants`, `ALTER TABLE agent_chat_messages DROP COLUMN files`,
		`INSERT INTO agent_chat_messages(chat, role, text, at) VALUES('agent-1', 'user', 'old', 1)`} {
		if _, err := db.sql.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	db.Close()
	for range 2 {
		if db, err = Open(path); err != nil {
			t.Fatal(err)
		}
		ms, err := db.ChatMessages("agent-1", 0, 10)
		if err != nil || ms[0].Text != "old" || len(ms[0].Files) != 0 {
			t.Fatalf("%+v %v", ms, err)
		}
		if err := db.AddFile(File{ID: "f-" + time.Now().String(), Owner: "ram", State: FileNew, At: time.Now()}); err != nil {
			t.Fatal(err)
		}
		db.Close()
	}
}

// fleetd stopped after a chat's first message was filed, and before its file was marked: it is not given up.
func TestAFileThatItsMessageHasIsNotGivenUp(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "l.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	old := time.Now().Add(-48 * time.Hour)
	for _, id := range []string{"f-1", "f-2"} {
		if err := db.AddFile(File{ID: id, Owner: "ram", State: FileReady, At: old}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.AddChat("agent-1", "ram", func(int64) any { return nil }, &ChatMessage{Role: "user", At: old, Files: []fleetapi.ChatFile{{ID: "f-1"}}}, nil); err != nil {
		t.Fatal(err)
	}
	if n, err := db.DropUnsentFiles(time.Now().Add(-24 * time.Hour)); err != nil || n != 1 {
		t.Errorf("%d %v", n, err)
	}
	if f, _ := db.File("f-1"); !f.Sent || f.Chat != "agent-1" || f.State != FileReady {
		t.Errorf("%+v", f)
	}
}
