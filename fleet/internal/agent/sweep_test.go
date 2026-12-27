package agent

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Message files older than 14 days go: only plain files of that name, only in that folder, and through no link.
func TestOldMessageFilesAreSwept(t *testing.T) {
	t.Parallel()
	for _, native := range []bool{true, false} {
		root := t.TempDir()
		dir := filepath.Join(root, "inbox", "messages")
		sweep := func(dir string) {
			t.Helper()
			if native {
				(&Agent{RelayDir: filepath.Dir(dir)}).sweepHere(time.Now())
				return
			}
			c := exec.Command("sh", "-c", sweepMessages)
			c.Env = append(os.Environ(), "FLEET_WORK="+filepath.Dir(filepath.Dir(dir)))
			if out, err := c.CombinedOutput(); err != nil || len(out) > 0 {
				t.Errorf("the sweep: %v %s", err, out)
			}
		}
		sweep(dir) // there is none yet
		name := func(c string) string { return "message-" + strings.Repeat(c, 26) + ".txt" }
		old, young := time.Now().Add(-messagesKept-2*time.Minute), time.Now().Add(-messagesKept+2*time.Minute)
		put := func(path string, at time.Time) {
			t.Helper()
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(path, at, at); err != nil {
				t.Fatal(err)
			}
		}
		put(filepath.Join(dir, name("A")), old)
		put(filepath.Join(dir, name("B")), young)
		for _, other := range []string{"notes.txt", "message-A.txt", name("a"), name("1"), name("A") + ".bak", "x" + name("A"), filepath.Join("sub", name("C"))} {
			put(filepath.Join(dir, other), old)
		}
		put(filepath.Join(root, "inbox", name("D")), old)
		outside := filepath.Join(root, "outside", "inbox", "messages")
		put(filepath.Join(outside, name("E")), old)
		put(filepath.Join(dir, name("F"), "in-a-folder"), old)
		if err := os.Chtimes(filepath.Join(dir, name("F")), old, old); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(outside, name("E")), filepath.Join(dir, name("G"))); err != nil {
			t.Fatal(err)
		}
		list := func() (all []string) {
			_ = filepath.WalkDir(root, func(p string, _ os.DirEntry, _ error) error { all = append(all, p); return nil })
			return all
		}
		before := list()
		sweep(dir)
		gone := slices.DeleteFunc(before, func(p string) bool { return slices.Contains(list(), p) })
		if !slices.Equal(gone, []string{filepath.Join(dir, name("A"))}) {
			t.Errorf("native %v: swept %q", native, gone)
		}
		// The folder itself is a link: nothing behind it goes.
		linked := filepath.Join(root, "linked", "inbox", "messages")
		if err := os.MkdirAll(filepath.Dir(linked), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, linked); err != nil {
			t.Fatal(err)
		}
		sweep(linked)
		if _, err := os.Stat(filepath.Join(outside, name("E"))); err != nil {
			t.Errorf("native %v: swept through a link: %v", native, err)
		}
	}
}
