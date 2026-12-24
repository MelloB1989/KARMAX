package store

import (
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.uber.org/zap"
)

func sum(t *testing.T, path string) [32]byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(b)
}

// closedDB is a database nobody has open, changed by more, in a file and a
// directory that cannot be written.
func closedDB(t *testing.T, more ...string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "k.db")
	s, err := New(path, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.KVSet("g", "k", "v", 0); err != nil {
		t.Fatal(err)
	}
	for _, q := range more {
		if _, err := s.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(path, 0o400)
	_ = os.Chmod(dir, 0o500)
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	return path
}

func TestReadOnlyReadsAndNeverWrites(t *testing.T) {
	path := closedDB(t)
	was := sum(t, path)
	s, err := OpenReadOnly(path, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.KVList("g"); err != nil || len(got) != 1 {
		t.Errorf("%v %v", got, err)
	}
	if err := s.KVSet("g", "k2", "v", 0); err == nil {
		t.Error("a write went through")
	}
	s.Close()
	if sum(t, path) != was {
		t.Error("the file changed")
	}
}

func TestReadOnlyBesideARunningKarmax(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k.db")
	live, err := New(path, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	if err := live.KVSet("g", "k", "v", 0); err != nil {
		t.Fatal(err)
	}
	s, err := OpenReadOnly(path, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got, err := s.KVList("g"); err != nil || len(got) != 1 {
		t.Errorf("what is still in the log is not read: %v %v", got, err)
	}
	if err := s.KVSet("g", "k2", "v", 0); err == nil {
		t.Error("a write went through")
	}
}

func TestReadOnlyRefusesAnOlderSchemaAndLeavesIt(t *testing.T) {
	path := closedDB(t, `DROP TABLE memory_history`)
	was := sum(t, path)
	_, err := OpenReadOnly(path, zap.NewNop())
	if !errors.Is(err, ErrOldSchema) || !strings.Contains(err.Error(), "memory_history") || !strings.Contains(err.Error(), "was not changed") {
		t.Errorf("said %v", err)
	}
	if sum(t, path) != was {
		t.Error("the file changed")
	}
	if _, err := OpenReadOnly(filepath.Join(t.TempDir(), "none.db"), zap.NewNop()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a database that is not there: %v", err)
	}
}
