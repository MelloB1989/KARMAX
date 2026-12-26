// Package kittest compares what a screen draws with golden files.
package kittest

import (
	"flag"
	"os"
	"path/filepath"
	"testing"

	"charm.land/lipgloss/v2"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// Golden compares got with testdata/<name>.golden, or writes it under
// -update.
func Golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name+".golden")
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test -update)", err)
	}
	if got != string(want) {
		t.Errorf("%s differs from its golden file (go test -update rewrites it):\n%s", name, got)
	}
}

// Fits fails when a line of view is wider than w cells or there are more
// than h lines.
func Fits(t *testing.T, view string, w, h int) {
	t.Helper()
	if x, y := lipgloss.Width(view), lipgloss.Height(view); x > w || y > h {
		t.Errorf("drawn in %d×%d cells, want at most %d×%d", x, y, w, h)
	}
}
