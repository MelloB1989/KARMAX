package mirror

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The checkout's fetch names the mirror safe to the upload-pack it spawns:
// git passes neither -c nor GIT_CONFIG_* to a local one.
func TestMirrorPackNamesTheMirrorSafe(t *testing.T) {
	t.Parallel()
	m := "/srv/fleet/mirror/proj.git"
	if got := mirrorPack(m); !strings.Contains(got, " -c safe.directory="+q(m)+" upload-pack") || strings.Contains(got, "safe.directory=*") {
		t.Errorf("mirrorPack = %q", got)
	}
	if strings.Contains(checkoutScript, "--upload-pack=git-upload-pack") || strings.Count(checkoutScript, `--upload-pack="$u"`) != 2 {
		t.Error("checkoutScript fetches from the mirror without $u")
	}
}

// otherOwner makes the sandbox's git take every repo for another user's, as
// a mirror owned by code_user is to the agents' uid.
func otherOwner(t *testing.T, s *Syncer) {
	t.Helper()
	d := filepath.Join(t.TempDir(), "docker")
	sh := strings.Replace(fakeDocker, "exec \"$e\"", "export GIT_TEST_ASSUME_DIFFERENT_OWNER=1\nexec \"$e\"", 1)
	if err := os.WriteFile(d, []byte(sh), 0o755); err != nil {
		t.Fatal(err)
	}
	s.Box.Docker = d
}

func TestCheckoutOfAMirrorNotOurs(t *testing.T) {
	// Not parallel: fixture sets env with t.Setenv.
	s, canon, hostCode := fixture(t)
	otherOwner(t, s)
	a := gitIn(t, canon, "rev-parse", "HEAD")
	res, err := s.Out(context.Background(), "proj")
	if err != nil || res.Ready != a || res.NotReady != "" {
		t.Fatalf("sync = %v %+v", err, res)
	}
	w := filepath.Join(hostCode, "proj")
	if got := gitIn(t, w, "rev-parse", "HEAD", "refs/remotes/origin/main"); got != a+"\n"+a {
		t.Errorf("checkout = %q, want %s", got, a)
	}
	// Into a base not checked out, by a fetch of its own.
	gitIn(t, w, "checkout", "-q", "-b", "fleet/agent-01/x")
	b := commit(t, canon, "b")
	if res, err := s.Out(context.Background(), "proj"); err != nil || res.Ready != b || len(res.Notes) != 0 {
		t.Fatalf("second sync = %v %+v", err, res)
	}
	if got := gitIn(t, w, "rev-parse", "main"); got != b {
		t.Errorf("main = %s, want %s", got, b)
	}
}

// As root: the mirror is root's and the sandbox runs as another uid.
func TestCheckoutOfAMirrorOwnedByAnotherUid(t *testing.T) {
	// Not parallel: fixtureIn sets env with t.Setenv.
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	setpriv, err := exec.LookPath("setpriv")
	if err != nil {
		t.Skip("no setpriv")
	}
	tmp, err := os.MkdirTemp("", "fleet-owner-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmp) })
	if err := os.Chmod(tmp, 0o755); err != nil {
		t.Fatal(err)
	}
	s, canon, hostCode := fixtureIn(t, tmp)
	if err := os.Chown(hostCode, 65534, 65534); err != nil {
		t.Fatal(err)
	}
	d := filepath.Join(tmp, "bin", "docker")
	sh := strings.Replace(fakeDocker, "exec \"$e\"", "exec "+setpriv+" --reuid=65534 --regid=65534 --clear-groups \"$e\"", 1)
	if err := os.WriteFile(d, []byte(sh), 0o755); err != nil {
		t.Fatal(err)
	}
	a := gitIn(t, canon, "rev-parse", "HEAD")
	if res, err := s.Out(context.Background(), "proj"); err != nil || res.Ready != a {
		t.Fatalf("sync = %v %+v", err, res)
	}
}

// A detached canonical still has a base: config's, else main, else master;
// with none of them the sync fails loudly and makes no checkout.
func TestDetachedCanonical(t *testing.T) {
	// Not parallel: fixture sets env with t.Setenv.
	s, canon, hostCode := fixture(t)
	a := gitIn(t, canon, "rev-parse", "HEAD")
	gitIn(t, canon, "checkout", "-q", "--detach")
	ctx := context.Background()
	res, err := s.Out(ctx, "proj")
	if err != nil || res.Base != "main" || res.Ready != a {
		t.Fatalf("detached on main = %v %+v", err, res)
	}

	gitIn(t, canon, "branch", "-m", "main", "trunk")
	if _, err := s.Out(ctx, "proj"); !errors.Is(err, ErrNoBase) {
		t.Fatalf("no base = %v, want ErrNoBase", err)
	}
	s.BaseOf = func(string) string { return "nope" }
	if _, err := s.Out(ctx, "proj"); !errors.Is(err, ErrNoBase) || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("config's base missing = %v", err)
	}
	s.BaseOf = func(r string) string { return map[string]string{"proj": "trunk"}[r] }
	res, err = s.Out(ctx, "proj")
	if err != nil || res.Base != "trunk" || res.Ready != a {
		t.Fatalf("config's base = %v %+v", err, res)
	}
	if got := gitIn(t, filepath.Join(hostCode, "proj"), "rev-parse", "refs/remotes/origin/trunk"); got != a {
		t.Errorf("origin/trunk = %s", got)
	}
	if got := gitIn(t, s.MirrorPath("proj"), "symbolic-ref", "HEAD"); got != "refs/heads/trunk" {
		t.Errorf("mirror HEAD = %s", got)
	}
}

// An empty checkout (one an earlier sync made with no base) gets its base;
// until it can, the sync says it is not ready.
func TestEmptyCheckoutHeals(t *testing.T) {
	// Not parallel: fixture sets env with t.Setenv.
	s, canon, hostCode := fixture(t)
	a := gitIn(t, canon, "rev-parse", "HEAD")
	w := filepath.Join(hostCode, "proj")
	gitIn(t, hostCode, "init", "-q", "-b", "master", w)
	gitIn(t, w, "remote", "add", "origin", s.MirrorPath("proj"))
	lock := filepath.Join(w, ".git", "index.lock")
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	res, err := s.Out(ctx, "proj")
	if err != nil || res.Ready != "" || res.NotReady != "no-checkout" || s.Ready("proj") != "" {
		t.Fatalf("blocked checkout = %v %+v", err, res)
	}
	_ = os.Remove(lock)
	res, err = s.Out(ctx, "proj")
	if err != nil || res.Ready != a || s.Ready("proj") != a {
		t.Fatalf("healed = %v %+v", err, res)
	}
	if got := gitIn(t, w, "rev-parse", "--abbrev-ref", "HEAD"); got != "main" {
		t.Errorf("HEAD = %s", got)
	}
	if _, err := os.Stat(filepath.Join(w, "a")); err != nil {
		t.Errorf("checkout has no files: %v", err)
	}
}
