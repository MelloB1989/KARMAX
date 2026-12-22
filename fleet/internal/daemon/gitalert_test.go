package daemon

import (
	"path/filepath"
	"strings"
	"testing"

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
	useGitOptions(t, a.gitOptions())
	repo := refuse()
	if got := alerts(a); strings.Count(got, "git refused ") != 1 || !strings.Contains(got, repo) {
		t.Fatalf("the Fleet whose git it is was told %q, want one refusal of %s", got, repo)
	}
	if got := alerts(b); got != "" {
		t.Fatalf("the other Fleet was notified: %s", got)
	}
}
