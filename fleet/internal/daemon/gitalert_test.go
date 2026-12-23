package daemon

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/safegit"
)

// useGitOptions sets the process's git options until t ends: t must not be parallel.
func useGitOptions(t *testing.T, o safegit.Options) {
	t.Helper()
	safegit.Configure(o)
	t.Cleanup(func() { safegit.Configure(safegit.Options{}) })
}

// A git refusal in one Fleet's repo never notifies another Fleet of the process.
func TestAGitRefusalNotifiesNoOtherFleet(t *testing.T) {
	// Not parallel: useGitOptions is process-wide.
	refuse := func() string {
		t.Helper()
		repo := filepath.Join(t.TempDir(), "app")
		gitIn(t, filepath.Dir(repo), "init", "--quiet", "-b", "main", repo)
		gitIn(t, repo, "config", "core.hooksPath", "/nonexistent")
		if _, err := runGit(t.Context(), repo, "status", "--porcelain"); err == nil {
			t.Fatal("git ran in a repo with core.hooksPath set")
		}
		return repo
	}
	alerts := func(f *Fleet) string {
		o := f.notify.(*outbox)
		o.mu.Lock()
		defer o.mu.Unlock()
		return strings.Join(o.alerts, "\n")
	}
	a, _, _ := newFleet(t)
	b, _, _ := newFleet(t)
	refuse()
	if got := alerts(b); got != "" {
		t.Fatalf("the Fleet built last was notified of another's repo: %s", got)
	}
	a.refusals.window = time.Millisecond
	useGitOptions(t, a.gitOptions())
	repo := refuse()
	a.refusals.wg.Wait()
	if got := alerts(a); strings.Count(got, "git refused ") != 1 || !strings.Contains(got, repo) {
		t.Fatalf("the Fleet whose git it is was told %q, want one refusal of %s", got, repo)
	}
	if got := alerts(b); got != "" {
		t.Fatalf("the other Fleet was notified: %s", got)
	}
}

type failingNotify struct{}

func (failingNotify) Notify(context.Context, string) error { return errors.New("KARMAX is away") }

func TestGitRefusalsAreToldOnceInOneNotice(t *testing.T) {
	t.Parallel()
	f, _, out := newFleet(t)
	const n = 12
	tell := func(f *Fleet, window time.Duration, why string) {
		t.Helper()
		f.refusals.window = window
		for i := range n {
			f.gitRefused(fmt.Sprintf("/code/app-%d/.git", i), why)
		}
		f.refusals.wg.Wait()
	}
	sent := func(o *outbox) []string {
		o.mu.Lock()
		defer o.mu.Unlock()
		return append([]string(nil), o.alerts...)
	}

	// A notice that did not go out is not one told.
	f.notify = failingNotify{}
	tell(f, 200*time.Millisecond, "config sets core.worktree")
	f.notify = out
	tell(f, 200*time.Millisecond, "config sets core.worktree")
	got := sent(out)
	if len(got) != 1 || !strings.Contains(got[0], "git refused 12 repos (fleetctl repo ls") ||
		!strings.Contains(got[0], "/code/app-0/.git") || !strings.Contains(got[0], "and 7 more") {
		t.Fatalf("told %q, want one notice of 12 repos", got)
	}

	// The hourly check, and a fleetd started again on the same ledger, only log.
	tell(f, time.Millisecond, "config sets core.worktree")
	out2 := &outbox{}
	f2, err := New(f.cfg, f.db, f.box, out2, out2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f2.Shutdown)
	var logged int
	f2.Log = func(string, ...any) { logged++ }
	tell(f2, time.Millisecond, "config sets core.worktree")
	if a, b := sent(out), sent(out2); len(a) != 1 || len(b) != 0 || logged != n {
		t.Fatalf("told again: %q, after a restart %q; %d logged, want %d", a, b, logged, n)
	}

	f2.gitRefused("/code/app-0/.git", "config sets credential.helper")
	f2.refusals.wg.Wait()
	if got := sent(out2); len(got) != 1 || got[0] != "git refused /code/app-0/.git: config sets credential.helper" {
		t.Fatalf("a new reason: told %q", got)
	}
}
