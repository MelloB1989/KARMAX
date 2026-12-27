package desk

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestTranscriptBefore(t *testing.T) {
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
			if _, _, err := d.TranscriptBefore(t.Context(), user, id, -1, 4); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("none yet: %v", err)
			}
			p := filepath.Join(dir, "projects", "-code")
			os.MkdirAll(p, 0o755)
			os.WriteFile(filepath.Join(p, id+".jsonl"), []byte("01234\n6789"), 0o600)
			for _, c := range []struct {
				to    int64
				limit int
				want  string
				from  int64
			}{{-1, 4, "6789", 6}, {-1, 99, "01234\n6789", 0}, {99, 4, "6789", 6}, {6, 3, "34\n", 3}, {6, 6, "01234\n", 0}, {1, 1, "0", 0}, {0, 5, "", 0}} {
				if b, from, err := d.TranscriptBefore(t.Context(), user, id, c.to, c.limit); err != nil || string(b) != c.want || from != c.from {
					t.Errorf("%d before %d: %q from %d, %v", c.limit, c.to, b, from, err)
				}
			}
			if _, _, err := d.TranscriptBefore(t.Context(), user, "../x", 1, 1); !errors.Is(err, ErrInvalid) {
				t.Errorf("a path: %v", err)
			}
		})
	}
}
