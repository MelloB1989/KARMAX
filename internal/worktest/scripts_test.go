package worktest

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func needTools(t *testing.T, names ...string) {
	t.Helper()
	for _, n := range names {
		if _, err := exec.LookPath(n); err != nil {
			t.Skipf("%s is not installed", n)
		}
	}
}

// cleanEnv is the environment without what git sets inside a hook, and without
// a build host of the developer's own.
func cleanEnv(extra ...string) []string {
	var out []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") && !strings.HasPrefix(kv, "DOCKER_HOST=") {
			out = append(out, kv)
		}
	}
	return append(out, extra...)
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgSign=false"}, args...)...)
	cmd.Dir, cmd.Env = dir, cleanEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// commit writes files (an empty body deletes) and commits them on a new branch.
func commit(t *testing.T, repo, branch string, files map[string]string) string {
	t.Helper()
	git(t, repo, "checkout", "-q", "-B", branch)
	for name, body := range files {
		if body == "" {
			git(t, repo, "rm", "-rq", name)
			delete(files, name)
		}
	}
	writeTree(t, repo, files)
	git(t, repo, "add", "-A")
	git(t, repo, "commit", "-qm", branch)
	return git(t, repo, "rev-parse", "HEAD")
}

// upstream is a made-up repository whose origin is itself.
func upstream(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	git(t, dir, "init", "-q")
	git(t, dir, "remote", "add", "origin", dir)
	return dir
}

func script(t *testing.T, dir, name string, env []string, args ...string) (string, int) {
	t.Helper()
	p, err := filepath.Abs(filepath.Join("..", "..", "fleet", "scripts", name))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", append([]string{p}, args...)...)
	cmd.Dir, cmd.Env = dir, cleanEnv(env...)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	return string(out), cmd.ProcessState.ExitCode()
}

func wantOutput(t *testing.T, out string, code, wantCode int, want ...string) {
	t.Helper()
	ok := code == wantCode
	for _, w := range want {
		ok = ok && strings.Contains(out, w)
	}
	if !ok {
		t.Errorf("exit %d, want %d with %q in:\n%s", code, wantCode, want, out)
	}
}
