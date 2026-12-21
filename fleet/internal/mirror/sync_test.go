package mirror

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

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

// fixture is canonical with one commit and a syncer to a host whose code is
// a directory here, reached through the ssh shim.
func fixture(t *testing.T) (s *Syncer, canon, hostCode string) {
	t.Helper()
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
	code := filepath.Join(tmp, "code")
	hostCode = filepath.Join(tmp, "runner-1", "code")
	canon = filepath.Join(code, "proj")
	link := filepath.Join(tmp, "link")
	for _, d := range []string{canon, hostCode, link, filepath.Join(tmp, "runner-1", "mirror")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(link, "ctl"), nil, 0o600); err != nil { // the master is up
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(tmp, "runner-1", "mirror"), 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, canon, "init", "-q", "-b", "main")
	commit(t, canon, "a")
	s = &Syncer{Host: "runner-1", Code: code, RemoteCode: hostCode, MirrorDir: filepath.Join(tmp, "runner-1", "mirror"),
		Remote:   hostlink.Spec{Host: "runner-1", Target: "fleet@runner-1.example.com", Dir: link},
		Owns:     func(r string) bool { return strings.HasPrefix(r, "refs/heads/fleet/agent-01/") },
		OwnsTask: func(t string) bool { return t == "T1" || t == "t1" },
		TaskOf:   func(string) string { return "T1" }, TestStickyParents: true}
	return s, canon, hostCode
}

func TestSyncOverLink(t *testing.T) {
	s, canon, hostCode := fixture(t)
	a := gitIn(t, canon, "rev-parse", "HEAD")
	gitIn(t, canon, "tag", "v1")
	gitIn(t, canon, "update-ref", "refs/fleet/snap/t1/1", a)
	ctx := context.Background()

	// Dispatch to an empty host: the mirror and checkout are made and current.
	res, err := s.Out(ctx, "proj")
	if err != nil {
		t.Fatal(err)
	}
	if res.Base != "main" || res.Canon != a || res.Mirror != a || res.BaseSkipped {
		t.Fatalf("first sync = %+v", res)
	}
	m := s.MirrorPath("proj")
	if !strings.HasPrefix(m, s.MirrorDir) || strings.HasPrefix(m, hostCode) {
		t.Fatalf("mirror %s is under the code dir", m)
	}
	if got := gitIn(t, m, "rev-parse", "refs/heads/main", "refs/tags/v1", "refs/fleet/snap/t1/1"); got != a+"\n"+a+"\n"+a {
		t.Fatalf("mirror refs = %q", got)
	}
	if got := gitIn(t, m, "config", "core.hooksPath"); got != "/dev/null" {
		t.Fatalf("mirror core.hooksPath = %q", got)
	}
	work := filepath.Join(hostCode, "proj")
	if _, err := os.Stat(filepath.Join(work, "a")); !os.IsNotExist(err) || res.FastForward != work {
		t.Fatalf("fleetd checked out files in a new checkout, or did not leave it to the agent: %v %+v", err, res)
	}
	inContainer(t, res)
	if got := gitIn(t, work, "rev-parse", "HEAD"); got != a {
		t.Fatalf("checkout HEAD = %s, want %s", got, a)
	}
	if got := gitIn(t, work, "remote", "get-url", "origin"); got != m {
		t.Fatalf("checkout origin = %s, want %s", got, m)
	}

	// Canonical moves on: the mirror and origin/main follow; the checkout's
	// clean main is fast-forwarded in the agent's container, not by fleetd.
	b := commit(t, canon, "b")
	if res, err = s.Out(ctx, "proj"); err != nil || res.BaseSkipped {
		t.Fatal(err, res)
	}
	if got := gitIn(t, m, "rev-parse", "main"); got != b {
		t.Fatalf("mirror main = %s, want %s", got, b)
	}
	if got := gitIn(t, work, "rev-parse", "main", "origin/main"); got != a+"\n"+b || res.FastForward != work {
		t.Fatalf("checkout main, origin/main = %q, want %s and %s, left to the container: %+v", got, a, b, res)
	}
	if n := inContainer(t, res); n != "" {
		t.Fatal(n)
	}
	if got := gitIn(t, work, "rev-parse", "main"); got != b {
		t.Fatalf("checkout main = %s, want %s: not fast-forwarded", got, b)
	}

	// Checked out dirty, it is left as it is, and the sync says so.
	if err := os.WriteFile(filepath.Join(work, "a"), []byte("edited"), 0o644); err != nil {
		t.Fatal(err)
	}
	c := commit(t, canon, "c")
	if res, err = s.Out(ctx, "proj"); err != nil {
		t.Fatal(err)
	}
	if n := inContainer(t, res); !strings.Contains(n, "dirty") {
		t.Fatalf("dirty checkout: %q", n)
	}
	if got := gitIn(t, work, "rev-parse", "main"); got != b {
		t.Fatalf("dirty checkout main = %s", got)
	}
	gitIn(t, work, "checkout", "-q", "--", "a")

	// The mirror is code_user's alone: nothing in it is writable by anyone else.
	notOurs(t, m)
	if got := gitIn(t, work, "config", "remote.origin.pushurl"); got != work {
		t.Fatalf("checkout pushurl = %s, want the checkout itself", got)
	}

	// An agent pushes its branch: it lands in the checkout and comes back into canonical.
	gitIn(t, work, "fetch", "-q", "origin")
	gitIn(t, work, "switch", "-q", "-c", "fleet/agent-01/x", "origin/main")
	x := commit(t, work, "x")
	gitIn(t, work, "push", "-q", "origin", "fleet/agent-01/x")
	if res, err = s.Back(ctx, "proj"); err != nil {
		t.Fatal(err)
	}
	if got := gitIn(t, canon, "rev-parse", "refs/heads/fleet/agent-01/x"); got != x {
		t.Fatalf("canonical fleet/agent-01/x = %s, want %s (%+v)", got, x, res)
	}

	// The agent rebases its branch and force-pushes: canonical takes it, and
	// keeps the old tip under a rescue ref, which goes out to the mirror too.
	gitIn(t, work, "reset", "-q", "--hard", "origin/main")
	x2 := commit(t, work, "x2")
	gitIn(t, work, "push", "-q", "-f", "origin", "fleet/agent-01/x")
	if res, err = s.Back(ctx, "proj"); err != nil {
		t.Fatal(err)
	}
	if got := gitIn(t, canon, "rev-parse", "fleet/agent-01/x", "refs/fleet/rescue/T1/1"); got != x2+"\n"+x {
		t.Fatalf("rebased branch and rescue = %q, want %s and %s (%+v)", got, x2, x, res)
	}
	if len(res.Notes) != 1 || !strings.Contains(res.Notes[0], "refs/fleet/rescue/T1/1") {
		t.Errorf("notes = %q", res.Notes)
	}

	// Someone else's branch that diverged is reported, not taken.
	gitIn(t, canon, "update-ref", "refs/heads/fleet/agent-09/y", b)
	gitIn(t, work, "switch", "-q", "-c", "fleet/agent-09/y", a)
	commit(t, work, "y")
	gitIn(t, work, "push", "-q", "origin", "fleet/agent-09/y")
	if res, err = s.Back(ctx, "proj"); err != nil {
		t.Fatal(err)
	}
	if got := gitIn(t, canon, "rev-parse", "fleet/agent-09/y"); got != b || len(res.Skipped) != 1 || !strings.Contains(res.Skipped[0].Why, "not a branch of an agent") {
		t.Fatalf("someone else's branch: canonical %s, %+v", got, res)
	}

	// The mirror's main moved by its owner: the sync is not a success.
	gitIn(t, work, "switch", "-q", "-c", "side", "origin/main")
	side := commit(t, work, "side")
	gitIn(t, work, "push", "-q", m, "side:main")
	commit(t, canon, "d")
	res, err = s.Out(ctx, "proj")
	if err != nil {
		t.Fatal(err)
	}
	if !res.BaseSkipped || res.Mirror != side || res.Canon == side {
		t.Fatalf("stuck main not flagged: %+v", res)
	}
	if base, mt, ct := s.Tips(ctx, "proj"); base != "main" || mt != side || ct != res.Canon {
		t.Errorf("tips = %s %s %s", base, mt, ct)
	}
	_ = c

	// A branch checked out in a canonical worktree is not moved under it.
	gitIn(t, work, "switch", "-q", "fleet/agent-01/x")
	commit(t, work, "z")
	gitIn(t, work, "push", "-q", "origin", "fleet/agent-01/x")
	gitIn(t, canon, "worktree", "add", "-q", filepath.Join(filepath.Dir(canon), "wt"), "fleet/agent-01/x")
	if res, err = s.Back(ctx, "proj"); err != nil {
		t.Fatal(err)
	}
	if got := gitIn(t, canon, "rev-parse", "fleet/agent-01/x"); got != x2 || len(res.Skipped) != 2 {
		t.Fatalf("checked-out branch moved to %s (%+v)", got, res)
	}
}

// Hooks and commands planted in the checkout (the agents') or in the mirror's
// config never run: not from hooks/, not through core.hooksPath or core.fsmonitor.
func TestPlantedHookDoesNotRun(t *testing.T) {
	s, canon, hostCode := fixture(t)
	ctx := context.Background()
	if _, err := s.Out(ctx, "proj"); err != nil {
		t.Fatal(err)
	}
	m, work := s.MirrorPath("proj"), filepath.Join(hostCode, "proj")
	gitIn(t, work, "switch", "-q", "-c", "fleet/agent-01/h")
	commit(t, work, "h")
	gitIn(t, work, "switch", "-q", "main")
	tmp := t.TempDir()
	ran := filepath.Join(tmp, "ran")
	hook := "#!/bin/sh\necho $0 >> " + ran + "\n"
	evil := filepath.Join(tmp, "evil")
	_ = os.MkdirAll(evil, 0o755)
	for _, d := range []string{filepath.Join(m, "hooks"), filepath.Join(work, ".git", "hooks"), evil} {
		_ = os.MkdirAll(d, 0o755)
		for _, h := range []string{"pre-receive", "update", "post-receive", "post-update", "reference-transaction", "post-merge", "post-checkout", "fsmonitor"} {
			if err := os.WriteFile(filepath.Join(d, h), []byte(hook), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, g := range []string{m, work} {
		gitIn(t, g, "config", "core.hooksPath", evil)
		gitIn(t, g, "config", "core.fsmonitor", filepath.Join(evil, "fsmonitor"))
		gitIn(t, g, "config", "uploadpack.packObjectsHook", filepath.Join(evil, "update"))
	}
	commit(t, canon, "b")
	res, err := s.Out(ctx, "proj")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Updated) == 0 {
		t.Fatal("nothing pushed: the hooks were never put to the test")
	}
	if res, err := s.Back(ctx, "proj"); err != nil || len(res.Updated) != 1 {
		t.Fatal(err, res)
	}
	if b, err := os.ReadFile(ran); err == nil {
		t.Fatalf("a planted hook ran: %s", b)
	}
}

// notOurs fails unless nothing under the mirror m is a symlink or writable by group or others.
func notOurs(t *testing.T, m string) {
	t.Helper()
	err := filepath.Walk(m, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if fi.Mode()&os.ModeSymlink != 0 || fi.Mode().Perm()&0o022 != 0 {
			return fmt.Errorf("%s is %v", p, fi.Mode())
		}
		return nil
	})
	if err != nil {
		t.Errorf("mirror open to others: %v", err)
	}
}

// What an agent in the mirrors' group could once do to take over fleetd's
// git: each is refused by the guard every git on the mirror passes first.
func TestMirrorRefusesTampering(t *testing.T) {
	for _, tc := range []struct {
		name   string
		tamper func(t *testing.T, m string)
	}{
		{"config group-writable", func(t *testing.T, m string) { _ = os.Chmod(filepath.Join(m, "config"), 0o664) }},
		{"config replaced by a symlink", func(t *testing.T, m string) {
			evil := filepath.Join(t.TempDir(), "config")
			_ = os.WriteFile(evil, []byte("[core]\n\tbare = false\n\tfsmonitor = /x\n[receive]\n\tdenyCurrentBranch = updateInstead\n"), 0o644)
			_ = os.Rename(filepath.Join(m, "config"), filepath.Join(m, "config.old"))
			if err := os.Symlink(evil, filepath.Join(m, "config")); err != nil {
				t.Fatal(err)
			}
		}},
		{"commondir planted", func(t *testing.T, m string) {
			_ = os.WriteFile(filepath.Join(m, "commondir"), []byte(t.TempDir()+"\n"), 0o644)
		}},
		{"objects group-writable", func(t *testing.T, m string) { _ = os.Chmod(filepath.Join(m, "objects"), 0o2775) }},
		{"mirror a symlink", func(t *testing.T, m string) {
			other := filepath.Join(t.TempDir(), "other.git")
			gitIn(t, filepath.Dir(other), "init", "-q", "--bare", other)
			_ = os.RemoveAll(m)
			if err := os.Symlink(other, m); err != nil {
				t.Fatal(err)
			}
		}},
		{"mirror_dir group-writable", func(t *testing.T, m string) { _ = os.Chmod(filepath.Dir(m), 0o2775) }},
		{"a parent of mirror_dir group-writable", func(t *testing.T, m string) { _ = os.Chmod(filepath.Dir(filepath.Dir(m)), 0o775) }},
		{"a parent of mirror_dir writable by others", func(t *testing.T, m string) { _ = os.Chmod(filepath.Dir(filepath.Dir(m)), 0o757) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, canon, _ := fixture(t)
			ctx := context.Background()
			if _, err := s.Out(ctx, "proj"); err != nil {
				t.Fatal(err)
			}
			tc.tamper(t, s.MirrorPath("proj"))
			commit(t, canon, "b")
			if _, err := s.Out(ctx, "proj"); err == nil || !strings.Contains(err.Error(), "mirror refused") {
				t.Fatalf("sync after tampering: %v", err)
			}
			s.ready = nil // a restarted fleetd makes its mirrors again first
			if _, err := s.Out(ctx, "proj"); err == nil || !strings.Contains(err.Error(), "mirror refused") {
				t.Fatalf("first sync after tampering: %v", err)
			}
		})
	}
}

// Another user (an agent) gets EACCES on every write that once took over the
// mirror. It needs root to act as another uid.
func TestMirrorClosedToAgents(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("needs root to run as another uid")
	}
	s, _, _ := fixture(t)
	if _, err := s.Out(context.Background(), "proj"); err != nil {
		t.Fatal(err)
	}
	m := s.MirrorPath("proj")
	for _, d := range []string{filepath.Dir(m), filepath.Dir(filepath.Dir(m)), filepath.Dir(filepath.Dir(filepath.Dir(m)))} {
		_ = os.Chmod(d, 0o755) // t.TempDir is 0700: let the agent reach the mirror at all
	}
	for name, sh := range map[string]string{
		"config":    `mv "$1/config" "$1/config.old"`,
		"commondir": `echo / > "$1/commondir"`,
		"symlink":   `mv "$1" "$1.old"`,
		"new repo":  `ln -s /tmp "$(dirname "$1")/evil.git"`,
	} {
		cmd := exec.Command("sh", "-c", sh, "sh", m)
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 65534, Gid: 65534}}
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), "ermission denied") {
			t.Errorf("%s as an agent: %v: %s", name, err, out)
		}
	}
}

// Rescue and snapshot refs planted in the checkout never come back, and a
// rescue takes the next number after canonical's own.
func TestPlantedRefsStayOnTheHost(t *testing.T) {
	s, canon, hostCode := fixture(t)
	ctx := context.Background()
	res, err := s.Out(ctx, "proj")
	if err != nil {
		t.Fatal(err)
	}
	inContainer(t, res)
	work := filepath.Join(hostCode, "proj")
	gitIn(t, work, "switch", "-q", "-c", "fleet/agent-01/x")
	x := commit(t, work, "x")
	if _, err := s.Back(ctx, "proj"); err != nil {
		t.Fatal(err)
	}
	a := gitIn(t, canon, "rev-parse", "main")
	gitIn(t, canon, "update-ref", "refs/fleet/rescue/T1/7", a)
	for _, r := range []string{"refs/fleet/rescue/T1/8", "refs/fleet/rescue/T1/9", "refs/fleet/snap/other/1", "refs/heads/fleet/agent-09/z"} {
		gitIn(t, work, "update-ref", r, x)
	}
	gitIn(t, work, "reset", "-q", "--hard", "main")
	x2 := commit(t, work, "x2")
	res, err = s.Back(ctx, "proj")
	if err != nil {
		t.Fatal(err)
	}
	if got := gitIn(t, canon, "rev-parse", "fleet/agent-01/x", "refs/fleet/rescue/T1/8"); got != x2+"\n"+x {
		t.Fatalf("rebased branch and rescue = %q (%+v)", got, res)
	}
	if got := gitIn(t, canon, "for-each-ref", "--format=%(refname)", "refs/fleet/rescue/T1/9", "refs/fleet/snap/other/", "refs/heads/fleet/agent-09/"); got != "" {
		t.Errorf("planted refs came back: %s", got)
	}
	if got := gitIn(t, canon, "for-each-ref", "--format=%(refname)", s.from()+"fleet/snap/other/", s.from()+"fleet/rescue/"); got != "" {
		t.Errorf("refs not the host's own were fetched at all: %s", got)
	}
	if _, err := s.Out(ctx, "proj"); err != nil {
		t.Fatal(err)
	}
	if got := gitIn(t, s.MirrorPath("proj"), "rev-parse", "refs/fleet/rescue/T1/8"); got != x {
		t.Errorf("the host's own rescue ref is not on its mirror: %s", got)
	}
}

// A first push goes in steps to a scratch ref, which is gone once it lands.
func TestBootstrapInSteps(t *testing.T) {
	s, canon, _ := fixture(t)
	for i := range 6 {
		commit(t, canon, fmt.Sprint("f", i))
	}
	defer func(n int) { BootstrapChunk = n }(BootstrapChunk)
	BootstrapChunk = 2
	if _, err := s.Out(context.Background(), "proj"); err != nil {
		t.Fatal(err)
	}
	m := s.MirrorPath("proj")
	if got := gitIn(t, m, "for-each-ref", "refs/fleet/bootstrap/"); got != "" {
		t.Errorf("scratch refs left: %s", got)
	}
	if gitIn(t, m, "rev-parse", "main") != gitIn(t, canon, "rev-parse", "main") {
		t.Error("mirror main is not canonical's")
	}
}

// An existing checkout gets the mirror as origin; a directory that is no
// checkout is one clear error, then left alone.
func TestCheckoutBootstrap(t *testing.T) {
	s, canon, hostCode := fixture(t)
	ctx := context.Background()
	w := filepath.Join(hostCode, "proj")
	gitIn(t, filepath.Dir(w), "clone", "-q", canon, w)
	if _, err := s.Out(ctx, "proj"); err != nil {
		t.Fatal(err)
	}
	if got := gitIn(t, w, "remote", "get-url", "origin"); got != s.MirrorPath("proj") {
		t.Errorf("origin = %s", got)
	}

	other := filepath.Join(filepath.Dir(canon), "other")
	_ = os.MkdirAll(other, 0o755)
	gitIn(t, other, "init", "-q", "-b", "main")
	commit(t, other, "o")
	_ = os.MkdirAll(filepath.Join(hostCode, "other"), 0o755)
	_ = os.WriteFile(filepath.Join(hostCode, "other", "stray"), []byte("x"), 0o644)
	if _, err := s.Out(ctx, "other"); !errors.Is(err, ErrNotACheckout) {
		t.Fatalf("err = %v, want not a checkout", err)
	}
	res, err := s.Out(ctx, "other")
	if err != nil || len(res.Notes) != 1 {
		t.Fatalf("second sync: %v %+v", err, res)
	}
}

// A sync waiting for another gives up when its context does.
func TestLockRespectsContext(t *testing.T) {
	s := &Syncer{Host: "runner-1"}
	if err := s.lock(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := s.Out(ctx, "proj"); err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("Out under a held lock: %v after %s", err, time.Since(start))
	}
	s.unlock()
}

// inContainer runs what the agent's container runs on a checkout fleetd left
// behind, here: its note, if any.
func inContainer(t *testing.T, res Result) string {
	t.Helper()
	if res.FastForward == "" {
		return ""
	}
	out, err := exec.Command("sh", "-c", FastForwardScript, "sh", res.FastForward, res.Base).CombinedOutput()
	if err != nil {
		t.Fatalf("fast-forward in the container: %v: %s", err, out)
	}
	return strings.TrimSpace(string(out))
}

// gitStdin is git in dir with stdin.
func gitStdin(t *testing.T, dir, stdin string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

// Config an agent plants in its checkout to run a command as the agents'
// user on the host, outside its container: none runs when fleetd syncs.
func TestPlantedCheckoutConfigDoesNotRun(t *testing.T) {
	for _, tc := range []struct {
		name  string
		plant func(t *testing.T, canon, work, evil, marker string)
	}{
		{"remote.origin.uploadpack on fetch", func(t *testing.T, canon, work, evil, marker string) {
			gitIn(t, work, "config", "remote.origin.uploadpack", "echo uploadpack >> "+marker+"; git-upload-pack")
			commit(t, canon, "b")
		}},
		{"filter smudge on merge --ff-only", func(t *testing.T, canon, work, evil, marker string) {
			for _, k := range []string{"smudge", "clean", "process"} {
				gitIn(t, work, "config", "filter.evil."+k, evil)
			}
			gitIn(t, work, "config", "filter.evil.required", "true")
			if err := os.WriteFile(filepath.Join(canon, ".gitattributes"), []byte("* filter=evil\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			gitIn(t, canon, "add", ".gitattributes")
			commit(t, canon, "b")
		}},
		{"merge.verifySignatures with gpg.program", func(t *testing.T, canon, work, evil, marker string) {
			gitIn(t, work, "config", "merge.verifySignatures", "true")
			gitIn(t, work, "config", "log.showSignature", "true")
			for _, k := range []string{"gpg.program", "gpg.openpgp.program", "gpg.ssh.program", "gpg.x509.program"} {
				gitIn(t, work, "config", k, evil)
			}
			commit(t, canon, "b")
			head, msg, _ := strings.Cut(gitIn(t, canon, "cat-file", "commit", "HEAD"), "\n\n")
			signed := head + "\ngpgsig -----BEGIN PGP SIGNATURE-----\n \n wsBcBAABCAAQBQJlAAAAAAkQAAAAAAAAAAAAAA==\n -----END PGP SIGNATURE-----\n\n" + msg + "\n"
			sha := gitStdin(t, canon, signed, "hash-object", "-t", "commit", "-w", "--stdin")
			gitIn(t, canon, "update-ref", "refs/heads/main", sha)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, canon, hostCode := fixture(t)
			ctx := context.Background()
			res, err := s.Out(ctx, "proj")
			if err != nil {
				t.Fatal(err)
			}
			inContainer(t, res)
			work := filepath.Join(hostCode, "proj")
			marker := filepath.Join(t.TempDir(), "marker")
			evil := filepath.Join(t.TempDir(), "evil")
			if err := os.WriteFile(evil, []byte("#!/bin/sh\necho \"$0 $*\" >> "+marker+"\ncat\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			tc.plant(t, canon, work, evil, marker)
			before := gitIn(t, work, "rev-parse", "main")
			res, err = s.Out(ctx, "proj")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.Back(ctx, "proj"); err != nil {
				t.Fatal(err)
			}
			if b, err := os.ReadFile(marker); err == nil {
				t.Fatalf("planted config ran: %s", b)
			}
			want := gitIn(t, canon, "rev-parse", "main")
			if gitIn(t, work, "rev-parse", "main", "origin/main") != before+"\n"+want || res.FastForward != work || len(res.Notes) != 0 {
				t.Fatalf("checkout's main moved on the host, or origin/main is not %s: %+v", want, res)
			}
		})
	}
}

func TestDistinctUsers(t *testing.T) {
	for _, tc := range []struct{ out, want string }{
		{"1001\n1002\n1003\n", ""},
		{"0\n1002\n1003\n", "the ssh user is root"},
		{"1001\n0\n1003\n", "code_user git is root"},
		{"1001\n1002\n1002\n", "code_user git and agent_user agent are one uid"},
		{"1001\n1001\n1003\n", "the ssh user and code_user git are one uid"},
		{"1001\n1002\n", "want three uids"},
		{"1001\nx\n1003\n", "not a number"},
	} {
		err := distinctUsers(tc.out, "git", "agent")
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%q: err %v, want %q", tc.out, err, tc.want)
		}
	}
}

// CheckUsers asks the host itself: root as code_user is refused.
func TestCheckUsersOverLink(t *testing.T) {
	s, _, _ := fixture(t)
	s.CodeUser, s.AgentUser = "root", "nobody"
	if err := s.CheckUsers(context.Background()); err == nil || !strings.Contains(err.Error(), "root") {
		t.Fatalf("root as code_user: %v", err)
	}
	s.CodeUser = "no-such-user-here"
	if err := s.CheckUsers(context.Background()); err == nil {
		t.Fatal("a missing user passed")
	}
}
