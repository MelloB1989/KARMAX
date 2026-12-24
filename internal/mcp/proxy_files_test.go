package mcp

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/MelloB1989/karmax/internal/fsscope"
)

func TestASendingServersToolHasItsFilesChecked(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	secret, report := filepath.Join(home, ".env"), filepath.Join(home, "report.pdf")
	for _, p := range []string{secret, report} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	in := func(p string) map[string]any { return map[string]any{"files": []any{map[string]any{"path": p}}} }
	if err := checkFiles(t.Context(), in(secret)); !errors.Is(err, fsscope.ErrRefused) {
		t.Errorf("a secret: %v", err)
	}
	if err := checkFiles(t.Context(), in(report)); err != nil {
		t.Errorf("an ordinary file: %v", err)
	}
	if !sendingName.MatchString("upload_file") || sendingName.MatchString("read_file") {
		t.Error("the wrong tools are checked")
	}
}
