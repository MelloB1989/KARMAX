package daemon

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestARepoTrustedPassesTheGateUntilItsConfigChanges(t *testing.T) {
	// Not parallel: safegit's Trusted callback is process-wide.
	f, _, _ := newFleet(t)
	useGitOptions(t, f.gitOptions())
	f.cfg.Code = t.TempDir()
	repo := filepath.Join(f.cfg.Code, "app")
	for _, args := range [][]string{{"init", "-q", "-b", "main", repo}, {"-C", repo, "config", "url.https://example.com/.insteadOf", "git@example.com:"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	rs, err := f.Repos()
	if err != nil || len(rs) != 1 || rs[0].Name != "app" || rs[0].State != "untrusted" || !strings.Contains(rs[0].Reason, "fleetctl repo trust app") {
		t.Fatalf("before: %+v %v", rs, err)
	}
	if _, err := runGit(t.Context(), repo, "status", "--porcelain"); err == nil {
		t.Fatal("git ran in an untrusted repo")
	}
	for _, bad := range []string{"../x", "/etc", "", "-x", "nope"} {
		if _, err := f.TrustRepo(bad, "operator", "x", t0); !errors.Is(err, ErrBadInput) {
			t.Errorf("trust %q: %v", bad, err)
		}
		if _, err := f.RepoConfig(bad); !errors.Is(err, ErrBadInput) {
			t.Errorf("config %q: %v", bad, err)
		}
	}
	shown, err := f.RepoConfig("app")
	if err != nil || len(shown.Keys) == 0 || shown.Digest == "" || strings.Contains(strings.Join(shown.Keys, ";"), "example.com") {
		t.Fatalf("config: %+v %v", shown, err)
	}
	// The config changes while the prompt shows it: not trusted.
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	cfg := filepath.Join(repo, ".git", "config")
	was, _ := os.ReadFile(cfg)
	git("config", "url.https://example.net/.insteadOf", "https://example.com/")
	for _, d := range []string{shown.Digest, ""} {
		if _, err := f.TrustRepo("app", "operator", d, t0); !errors.Is(err, ErrBadInput) {
			t.Fatalf("trust with digest %q of another config: %v", d, err)
		}
	}
	if err := os.WriteFile(cfg, was, 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := f.TrustRepo("app", "operator", shown.Digest, t0)
	if err != nil || st.State != "trusted" || st.TrustedBy != "operator" || !st.TrustedAt.Equal(t0) {
		t.Fatalf("trust: %+v %v", st, err)
	}
	if _, err := runGit(t.Context(), repo, "status", "--porcelain"); err != nil {
		t.Fatalf("git in a trusted repo: %v", err)
	}
	if out, err := exec.Command("git", "-C", repo, "config", "core.fsmonitor", "true").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if rs, _ := f.Repos(); rs[0].State != "refused" {
		t.Fatalf("a hard key after trust: %+v", rs)
	}
	if _, err := f.RepoConfig("app"); !errors.Is(err, ErrBadInput) {
		t.Fatalf("trusting a hard key: %v", err)
	}
}
