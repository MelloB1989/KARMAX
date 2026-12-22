package safegit

import (
	"os"
	"path/filepath"
	"testing"
)

// The helper gives git a temporary index only from fleetd's temporary
// directory, and names and emails only without control characters; one it
// refuses fails the call, never drops the variable (git would use the
// repo's own index).
func TestTheHelperPassesOnlyATempIndexAndPlainNames(t *testing.T) {
	tmp := t.TempDir()
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	gitTmp := filepath.Join(repo, ".git")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(filepath.Join(repo, ".git"), link); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		env  map[string]string
		ok   bool
	}{
		{name: "none", ok: true},
		{name: "temp index", env: map[string]string{TempEnv: tmp, "GIT_INDEX_FILE": filepath.Join(tmp, "tmp.abc")}, ok: true},
		{name: "author", env: map[string]string{"GIT_AUTHOR_NAME": "fleetd", "GIT_AUTHOR_EMAIL": "fleetd@localhost"}, ok: true},
		{name: "no temp dir", env: map[string]string{"GIT_INDEX_FILE": filepath.Join(tmp, "tmp.abc")}},
		{name: "the repo's index", env: map[string]string{TempEnv: tmp, "GIT_INDEX_FILE": filepath.Join(repo, ".git", "index")}},
		{name: "below the temp dir", env: map[string]string{TempEnv: tmp, "GIT_INDEX_FILE": filepath.Join(tmp, "..", filepath.Base(repo), ".git", "index")}},
		{name: "a temp dir in a git dir", env: map[string]string{TempEnv: gitTmp, "GIT_INDEX_FILE": filepath.Join(gitTmp, "index")}},
		{name: "a link into a git dir", env: map[string]string{TempEnv: link, "GIT_INDEX_FILE": filepath.Join(link, "index")}},
		{name: "relative", env: map[string]string{TempEnv: tmp, "GIT_INDEX_FILE": "index"}},
		{name: "a newline in a name", env: map[string]string{"GIT_COMMITTER_NAME": "a\nb"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, k := range append([]string{TempEnv}, passed...) {
				t.Setenv(k, "")
				os.Unsetenv(k)
			}
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			env, err := passEnv()
			if (err == nil) != tc.ok {
				t.Fatalf("passEnv: %v %v", env, err)
			}
			if tc.ok && len(env) != len(tc.env)-boolInt(tc.env[TempEnv] != "") {
				t.Fatalf("passed %v of %v", env, tc.env)
			}
		})
	}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
