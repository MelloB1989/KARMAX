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
	_ = fleetapi.ChatFile{}
}
