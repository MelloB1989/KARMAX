package desk

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// slowly gives its bytes only after a while: a disk or a machine under load.
type slowly struct {
	after time.Duration
	r     io.Reader
}

func (s *slowly) Read(p []byte) (int, error) {
	time.Sleep(s.after)
	s.after = 0
	return s.r.Read(p)
}

// A file for a session of another OS user has the time that one for fleetd's own has (filesTimeout), and
// one that is slow does not keep fleetd from that user's sessions afterwards.
func TestReviewAFileForAnotherUserHasItsTime(t *testing.T) {
	t.Parallel()
	d := newRigForFiles(t)
	for _, user := range []string{"", "builder"} {
		out, err := d.RunShell(context.Background(), user, &slowly{asUserTimeout + 2*time.Second, bytes.NewReader([]byte("x"))}, "cat")
		if err != nil || string(out) != "x" {
			t.Errorf("user %q: %q %v", user, out, err)
		}
		if _, err := d.RunShell(context.Background(), user, nil, "true"); err != nil {
			t.Errorf("user %q, the next call: %v", user, err)
		}
	}
}

func newRigForFiles(t *testing.T) *Manager {
	t.Helper()
	sudo := filepath.Join(t.TempDir(), "sudo")
	if err := os.WriteFile(sudo, []byte("#!/bin/sh\nwhile [ \"$1\" != -- ]; do shift; done\nshift\nexec \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return &Manager{Sudo: sudo, Home: t.TempDir()}
}
