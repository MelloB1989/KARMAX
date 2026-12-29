package daemon

import (
	"archive/tar"
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func probeGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=ram", "-c", "user.email=ram@example.com"}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func probeRepo(t *testing.T) (f *Fleet, src, dir string) {
	f, _, _ = newFleet(t)
	f.cfg.Code = t.TempDir()
	src, dir = t.TempDir(), filepath.Join(f.cfg.Code, "web")
	probeGit(t, src, "init", "-q", "-b", "main")
	probeCommit(t, src, "one")
	probeGit(t, src, "branch", "feature")
	probeGit(t, f.cfg.Code, "clone", "-q", src, dir)
	return f, src, dir
}

func probeCommit(t *testing.T, src, text string) {
	os.WriteFile(filepath.Join(src, "x"), []byte(text), 0o644)
	probeGit(t, src, "add", "x")
	probeGit(t, src, "commit", "-qm", text)
}

// Only feature is fetched, main has moved on: that is no fetch of main.
func TestProbeAnotherBranchsFetchIsNotMains(t *testing.T) {
	f, src, dir := probeRepo(t)
	probeCommit(t, src, "two")
	probeGit(t, dir, "fetch", "-q", "origin", "feature")
	at, err := f.chatArchive(t.Context(), "web", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if !at.Fetched.IsZero() {
		t.Errorf("main %s is called fetched %v; the source's main is at %s", at.SHA[:12], at.Fetched, probeGit(t, src, "rev-parse", "--short=12", "main"))
	}
}

// The ref moves back and forth while checkouts are made: each says the commit of its own files.
func TestProbeTheCommitIsTheFilesWhileTheRefMoves(t *testing.T) {
	f, src, dir := probeRepo(t)
	one := probeGit(t, dir, "rev-parse", "origin/main")
	probeCommit(t, src, "two")
	probeGit(t, dir, "fetch", "-q", "origin")
	two := probeGit(t, dir, "rev-parse", "origin/main")
	text := map[string]string{one: "one", two: "two"}
	stop, over := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(over)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
				_ = exec.Command("git", "-C", dir, "update-ref", "refs/remotes/origin/main", []string{one, two}[i%2]).Run()
			}
		}
	}()
	seen := map[string]int{}
	for range 60 {
		var b bytes.Buffer
		at, err := f.chatArchive(t.Context(), "web", &b)
		if err != nil {
			t.Error(err)
			break
		}
		for tr := tar.NewReader(&b); ; {
			h, err := tr.Next()
			if err != nil {
				break
			}
			if h.Name == "x" {
				if got, _ := io.ReadAll(tr); string(got) != text[at.SHA] {
					t.Errorf("%s has %q", at.SHA, got)
				}
				seen[at.SHA]++
			}
		}
	}
	close(stop)
	<-over
	t.Log(seen)
}
