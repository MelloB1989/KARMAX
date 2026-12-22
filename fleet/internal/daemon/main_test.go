package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/safegit"
)

// The test binary serves safegit's helper, as fleetd does: host-side
// scripts' git goes through it. Built with -race, each helper would sleep
// a second at a clean exit; GORACE set here says not to.
func TestMain(m *testing.M) {
	if g := os.Getenv("GORACE"); !strings.Contains(g, "atexit_sleep_ms") {
		os.Setenv("GORACE", strings.TrimSpace("atexit_sleep_ms=0 "+g))
	}
	// Every test's git, its own and fleetd's, sees one identity and no host config: set once, so tests may run in parallel.
	for k, v := range map[string]string{"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME": "dev", "GIT_AUTHOR_EMAIL": "dev@example.com", "GIT_COMMITTER_NAME": "dev", "GIT_COMMITTER_EMAIL": "dev@example.com"} {
		os.Setenv(k, v)
	}
	safegit.ServeHelper()
	configureGit = func(safegit.Options) {} // process-wide: a test that needs a Fleet's calls useGitOptions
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
