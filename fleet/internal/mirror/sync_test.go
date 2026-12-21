package mirror

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/hostlink"
)

// shim is an ssh that runs the remote command here: options and the
// destination are dropped.
const shim = `#!/bin/sh
while [ $# -gt 0 ]; do
  case "$1" in
    -o|-p|-i|-O|-S|-F|-l) shift 2 ;;
    -*) shift ;;
    *) break ;;
  esac
done
shift
[ "$1" = "--" ] && shift
exec sh -c "$*"
`

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s: %v: %s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func commit(t *testing.T, dir, file string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, file), []byte(file), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", file)
	gitIn(t, dir, "commit", "-qm", file)
	return gitIn(t, dir, "rev-parse", "HEAD")
}

func TestSyncOverLink(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(tmp, "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for k, v := range map[string]string{"GIT_AUTHOR_NAME": "agent-01", "GIT_AUTHOR_EMAIL": "agent-01@example.com",
		"GIT_COMMITTER_NAME": "agent-01", "GIT_COMMITTER_EMAIL": "agent-01@example.com"} {
		t.Setenv(k, v)
	}

	code, hostCode := filepath.Join(tmp, "code"), filepath.Join(tmp, "runner-1", "code")
	canon := filepath.Join(code, "proj")
	if err := os.MkdirAll(canon, 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, canon, "init", "-q", "-b", "main")
	a := commit(t, canon, "a")
	gitIn(t, canon, "tag", "v1")
	gitIn(t, canon, "update-ref", "refs/fleet/snap/t1/1", a)

	s := &Syncer{Host: "runner-1", Code: code, RemoteCode: hostCode,
		Remote: hostlink.Spec{Host: "runner-1", Target: "fleet@runner-1.example.com", Dir: filepath.Join(tmp, "link")}}
	ctx := context.Background()

	// Dispatch to an empty host: the mirror and checkout are made and current.
	if _, err := s.Out(ctx, "proj"); err != nil {
		t.Fatal(err)
	}
	m := s.MirrorPath("proj")
	if got := gitIn(t, m, "rev-parse", "refs/heads/main", "refs/tags/v1", "refs/fleet/snap/t1/1"); got != a+"\n"+a+"\n"+a {
		t.Fatalf("mirror refs = %q", got)
	}
	work := filepath.Join(hostCode, "proj")
	if got := gitIn(t, work, "rev-parse", "HEAD"); got != a {
		t.Fatalf("checkout HEAD = %s, want %s", got, a)
	}
	if got := gitIn(t, work, "remote", "get-url", "origin"); got != m {
		t.Fatalf("checkout origin = %s, want %s", got, m)
	}

	// Canonical moves on: the mirror fast-forwards.
	b := commit(t, canon, "b")
	if _, err := s.Out(ctx, "proj"); err != nil {
		t.Fatal(err)
	}
	if got := gitIn(t, m, "rev-parse", "main"); got != b {
		t.Fatalf("mirror main = %s, want %s", got, b)
	}

	// An agent pushes its branch to origin: it comes back into canonical.
	gitIn(t, work, "fetch", "-q", "origin")
	gitIn(t, work, "switch", "-q", "-c", "fleet/agent-01/x", "origin/main")
	x := commit(t, work, "x")
	gitIn(t, work, "push", "-q", "origin", "fleet/agent-01/x")
	res, err := s.Back(ctx, "proj")
	if err != nil {
		t.Fatal(err)
	}
	if got := gitIn(t, canon, "rev-parse", "refs/heads/fleet/agent-01/x"); got != x {
		t.Fatalf("canonical fleet/agent-01/x = %s, want %s (%+v)", got, x, res)
	}

	// Canonical's own fleet/ branch never overwrites the agent's on the mirror,
	// and a mirror branch moved by someone else is left alone.
	gitIn(t, canon, "update-ref", "refs/heads/fleet/agent-01/x", b)
	gitIn(t, work, "switch", "-q", "-c", "side", "origin/main")
	side := commit(t, work, "side")
	gitIn(t, work, "push", "-q", "origin", "side:main")
	commit(t, canon, "c")
	res, err = s.Out(ctx, "proj")
	if err != nil {
		t.Fatal(err)
	}
	if got := gitIn(t, m, "rev-parse", "fleet/agent-01/x", "main"); got != x+"\n"+side {
		t.Fatalf("mirror fleet/x and main = %q, want the agent's and side", got)
	}
	if len(res.Skipped) != 1 || res.Skipped[0].Ref != "refs/heads/main" {
		t.Fatalf("skipped = %+v", res.Skipped)
	}

	// A branch checked out in a canonical worktree is not moved under it.
	gitIn(t, work, "switch", "-q", "fleet/agent-01/x")
	commit(t, work, "y")
	gitIn(t, work, "push", "-q", "origin", "fleet/agent-01/x")
	gitIn(t, canon, "update-ref", "refs/heads/fleet/agent-01/x", x)
	gitIn(t, canon, "worktree", "add", "-q", filepath.Join(tmp, "wt"), "fleet/agent-01/x")
	if res, err = s.Back(ctx, "proj"); err != nil {
		t.Fatal(err)
	}
	if got := gitIn(t, canon, "rev-parse", "fleet/agent-01/x"); got != x || len(res.Skipped) != 1 {
		t.Fatalf("checked-out branch moved to %s (%+v)", got, res)
	}
}
