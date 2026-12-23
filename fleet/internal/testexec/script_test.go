package testexec

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestWriteScriptWritesAnExecutable(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), "bin", "hello")
	WriteScript(t, p, "#!/bin/sh\necho hi\n")
	if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o755 {
		t.Fatal(fi, err)
	}
	if out, err := exec.Command(p).Output(); err != nil || string(out) != "hi\n" {
		t.Fatalf("%q %v", out, err)
	}
}
