package contextbench

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

func seedDB(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "k.db")
	db, err := sql.Open("sqlite3", p)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`CREATE TABLE memory_entries (id TEXT PRIMARY KEY, agent_id TEXT, namespace TEXT, role TEXT, content TEXT, tags TEXT, created_at DATETIME)`,
		`INSERT INTO memory_entries VALUES ('a','ag','main','fact','The team standup is at ten every weekday','',datetime('now'))`,
		`INSERT INTO memory_entries VALUES ('b','ag','main-member-ann','fact','Ann is moving flat next month and asked to keep it quiet','',datetime('now'))`,
		`INSERT INTO memory_entries VALUES ('c','ag','main-member-bo','fact','Bo prefers written briefs over calls','',datetime('now'))`,
		`INSERT INTO memory_entries VALUES ('d','ag','main','summary','short','',datetime('now'))`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

func TestProposeWritesPrivateDraftsOnly(t *testing.T) {
	dbPath := seedDB(t)
	before, _ := os.Stat(dbPath)
	out := filepath.Join(t.TempDir(), "drafts")
	n, err := Propose(dbPath, out)
	if err != nil {
		t.Fatal(err)
	}
	if n.Org != 1 || n.Pairs != 2 || n.Cases != 5 || n.Skipped != 1 {
		t.Errorf("counts %+v, want org 1, pairs 2, cases 5, skipped 1", n)
	}
	st, err := os.Stat(filepath.Join(out, SetFile))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("set mode %o, want 600", st.Mode().Perm())
	}
	if dst, _ := os.Stat(out); dst.Mode().Perm() != 0o700 {
		t.Errorf("folder mode %o, want 700", dst.Mode().Perm())
	}
	after, _ := os.Stat(dbPath)
	if !after.ModTime().Equal(before.ModTime()) || after.Size() != before.Size() {
		t.Error("the database was written to")
	}
	s, err := LoadDir(out)
	if err != nil {
		t.Fatalf("drafts do not load: %v", err)
	}
	for _, c := range s.Cases {
		if !c.Draft {
			t.Errorf("case %s not marked draft", c.ID)
		}
	}
}

func TestProposeRefusesAnOpenFolder(t *testing.T) {
	out := filepath.Join(t.TempDir(), "open")
	if err := os.Mkdir(out, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Propose(seedDB(t), out); err == nil {
		t.Fatal("want a refusal for a folder others can read")
	}
}
