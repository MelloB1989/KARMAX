package main

import (
	"os"
	"path/filepath"
	"testing"
)

// A session told that it has no token has none, whatever the file says.
func TestAnEmptyTokenIsNotReplacedFromTheFile(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".karmax"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".karmax", ".env"), []byte("KARMAX_API_TOKEN=full\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(home)
	t.Setenv("HOME", home)
	t.Setenv("KARMAX_DATA_DIR", "")
	t.Setenv("KARMAX_API_TOKEN", "")
	loadDotEnv()
	if got := os.Getenv("KARMAX_API_TOKEN"); got != "" {
		t.Errorf("it has %q", got)
	}
}
