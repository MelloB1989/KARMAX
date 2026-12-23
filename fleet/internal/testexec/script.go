// Package testexec writes the executable scripts tests run (fake binaries, shims, hooks).
package testexec

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// WriteScript writes body to path as an executable (0755), its directory made. A child process writes it, so
// this process never holds a write fd on it that a parallel test's fork could inherit: exec'ing it never fails
// with ETXTBSY (text file busy).
func WriteScript(t testing.TB, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	w := exec.Command("/bin/sh", "-c", `cat > "$1" && chmod 755 "$1"`, "sh", path)
	w.Stdin = strings.NewReader(body)
	if b, err := w.CombinedOutput(); err != nil {
		t.Fatalf("writing %s: %v %s", path, err, b)
	}
}
