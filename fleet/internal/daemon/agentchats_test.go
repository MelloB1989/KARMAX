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
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

// A chat gets the default branch as last fetched, not what lies in the checkout or on another branch.
func TestAChatsCheckoutIsTheFetchedBranch(t *testing.T) {
	f, _, _ := newFleet(t)
	f.cfg.Code = t.TempDir()
	dir := filepath.Join(f.cfg.Code, "web")
	os.Mkdir(dir, 0o755)
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=a", "-c", "user.email=a@example.com"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	git("init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(dir, "x"), []byte("fetched"), 0o644)
	git("add", ".")
	git("commit", "-qm", "one")
	git("update-ref", "refs/remotes/origin/main", "HEAD")
	os.WriteFile(filepath.Join(dir, "x"), []byte("local"), 0o644)
	git("commit", "-qam", "two")
	os.WriteFile(filepath.Join(dir, "untracked"), []byte("s"), 0o644)
	var b bytes.Buffer
	at, err := f.chatArchive(t.Context(), "web", &b)
	if err != nil || time.Since(at.At) > time.Hour {
		t.Fatalf("%v %v", at, err)
	}
	head := func(ref string) string {
		out, err := exec.Command("git", "-C", dir, "rev-parse", ref).Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	one := head("origin/main")
	if at.SHA != one || at.Branch != "main" || !at.Fetched.IsZero() {
		t.Errorf("%+v, want %s of main, fetched at an unknown time", at, one)
	}
	// The time of a fetch counts only if it brought this commit of this branch.
	then := time.Now().Add(-time.Hour).Truncate(time.Second)
	const of = " of https://example.com/web\n"
	for line, want := range map[string]time.Time{
		one + "\t\tbranch 'main'" + of:                                                          then,
		one + "\tnot-for-merge\tbranch 'main'" + of:                                             then,
		head("HEAD") + "\t\tbranch 'main'" + of:                                                 {},
		one + "\t\tbranch 'feature'" + of:                                                       {},
		head("HEAD") + "\t\tbranch 'main'" + of + one + "\tnot-for-merge\tbranch 'main-2'" + of: {},
	} {
		name := filepath.Join(dir, ".git", "FETCH_HEAD")
		os.WriteFile(name, []byte(line), 0o644)
		os.Chtimes(name, then, then)
		if at, err := f.chatArchive(t.Context(), "web", io.Discard); err != nil || !at.Fetched.Equal(want) {
			t.Errorf("%q: fetched %v, want %v (%v)", line, at.Fetched, want, err)
		}
	}
	// The branch is what the source calls it.
	git("update-ref", "refs/remotes/origin/trunk", "HEAD")
	git("symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/trunk")
	if at, err := f.chatArchive(t.Context(), "web", io.Discard); err != nil || at.Branch != "trunk" || at.SHA != head("HEAD") {
		t.Errorf("%+v %v", at, err)
	}
	got := map[string]string{}
	for tr := tar.NewReader(&b); ; {
		h, err := tr.Next()
		if err != nil {
			break
		}
		if h.Typeflag == tar.TypeReg {
			var t bytes.Buffer
			t.ReadFrom(tr)
			got[h.Name] = t.String()
		}
	}
	if len(got) != 1 || got["x"] != "fetched" {
		t.Errorf("got %q", got)
	}
	if _, err := f.chatArchive(t.Context(), "../web", &b); err == nil {
		t.Error("a repo outside the code directory")
	}
}

func TestAChatWaitsForTheAccountAlone(t *testing.T) {
	f, _, _ := newFleet(t)
	name := f.cfg.AgentNames()[0]
	for _, x := range []struct {
		st   reconcile.State
		want [2]bool
	}{
		{reconcile.State{Phase: reconcile.Working, Task: "T1"}, [2]bool{false, false}}, // its work is no reason
		{reconcile.State{Phase: reconcile.Cooling}, [2]bool{true, true}},
		{reconcile.State{Phase: reconcile.Standby, Low: true}, [2]bool{true, true}},
		{reconcile.State{Phase: reconcile.Disabled}, [2]bool{true, false}},
	} {
		st, want := x.st, x.want
		st.Name = name
		f.setState(st)
		if why, held := f.chatFree(name); (why != "") != want[0] || held != want[1] {
			t.Errorf("%+v: %q %v", st.Phase, why, held)
		}
	}
}
