package access_test

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

func TestMain(m *testing.M) {
	code := m.Run()
	if tmpl.dir != "" {
		os.RemoveAll(tmpl.dir)
	}
	os.Exit(code)
}

// tmpl is an empty ledger made once: its schema is a hundred commits, each
// an fsync, so each test copies it rather than make its own.
var tmpl struct {
	once sync.Once
	dir  string
	err  error
}

// openLedger opens a new ledger at path, a copy of tmpl.
func openLedger(t *testing.T, path string) *ledger.DB {
	t.Helper()
	tmpl.once.Do(func() {
		if tmpl.dir, tmpl.err = os.MkdirTemp("", "fleet-ledger-"); tmpl.err != nil {
			return
		}
		db, err := ledger.Open(filepath.Join(tmpl.dir, "fleet.db"))
		if err != nil {
			tmpl.err = err
			return
		}
		tmpl.err = db.Close() // checkpoints the WAL into fleet.db
	})
	if tmpl.err != nil {
		t.Fatal(tmpl.err)
	}
	b, err := os.ReadFile(filepath.Join(tmpl.dir, "fleet.db"))
	if err == nil {
		err = os.MkdirAll(filepath.Dir(path), 0o700)
	}
	if err == nil {
		err = os.WriteFile(path, b, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	db, err := ledger.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}
