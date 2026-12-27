package desk

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestATranscriptThatGrows(t *testing.T) {
	t.Parallel()
	for _, user := range []string{"", leadUser} {
		t.Run("as "+user, func(t *testing.T) {
			t.Parallel()
			d := newTestDesk(t)
			home, id := t.TempDir(), "0b4bd8c4-8a8e-4c3b-9f0e-1d2a3b4c5d6e"
			d.Sudo = sudoShim(t, home, t.TempDir(), filepath.Join(t.TempDir(), "log"))
			dir := d.ClaudeDir
			if user != "" {
				dir = filepath.Join(home, ".claude")
			}
			ctx := t.Context()
			if b, err := d.TranscriptEnd(ctx, user, id, 4); err != nil || len(b) != 0 {
				t.Errorf("none yet: %q %v", b, err)
			}
			grown := func(ctx context.Context, size int64) chan error {
				c := make(chan error, 1)
				go func() { c <- d.TranscriptGrown(ctx, user, id, size) }()
				return c
			}
			first := grown(ctx, 0)
			select {
			case err := <-first:
				t.Fatalf("it did not wait: %v", err)
			case <-time.After(400 * time.Millisecond):
			}
			p := filepath.Join(dir, "projects", "-code")
			os.MkdirAll(p, 0o755)
			os.WriteFile(filepath.Join(p, id+".jsonl"), []byte("0123456789"), 0o600)
			at := time.Now()
			if err := <-first; err != nil || time.Since(at) > 2*time.Second {
				t.Errorf("%v after %s", err, time.Since(at))
			}
			if b, err := d.TranscriptEnd(ctx, user, id, 4); err != nil || string(b) != "6789" {
				t.Errorf("its end: %q %v", b, err)
			}
			away, leave := context.WithCancel(ctx)
			second := grown(away, 10)
			time.Sleep(300 * time.Millisecond)
			leave()
			at = time.Now()
			if err := <-second; time.Since(at) > 1500*time.Millisecond || errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("one that went away: %v after %s", err, time.Since(at))
			}
			if user != "" {
				for end := time.Now().Add(3 * time.Second); ; time.Sleep(20 * time.Millisecond) {
					out, _ := exec.Command("ps", "-eo", "args").Output()
					if !strings.Contains(string(out), "gone=$! ") && !strings.Contains(string(out), id+" 10 ") {
						break
					}
					if time.Now().After(end) {
						t.Fatalf("a process is left:\n%s", out)
					}
				}
			}
			if err := d.TranscriptGrown(ctx, user, "../x", 0); !errors.Is(err, ErrInvalid) {
				t.Errorf("an id that is a path: %v", err)
			}
		})
	}
}
