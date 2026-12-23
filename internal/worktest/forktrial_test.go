package worktest

import (
	"os"
	"path/filepath"
	"testing"
)

func TestForkTrial(t *testing.T) {
	t.Parallel()
	needTools(t, "bash", "git", "go", "awk")
	repo := upstream(t)
	base := commit(t, repo, "synced", map[string]string{
		"go.mod":         "module example.com/m\n\ngo 1.21\n",
		"a/a.go":         "package a\n\nfunc A() int { return 1 }\n",
		"notes.txt":      "one\n",
		"unwanted/x.txt": "x\n",
	})

	// The fork shares no history with upstream: only its tree matters.
	fork := t.TempDir()
	git(t, fork, "init", "-q")
	commit(t, fork, "main", map[string]string{
		"go.mod":                       "module example.com/m\n\ngo 1.21\n",
		"a/a.go":                       "package a\n\nfunc A() int { return 1 }\n",
		"a/a_test.go":                  "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {\n\tif A() != 1 {\n\t\tt.Fatal(\"A changed\")\n\t}\n}\n",
		"notes.txt":                    "the fork's own\n",
		"tools/upstream/dropped-paths": "# not wanted here\n/unwanted/\n",
	})
	bundle := filepath.Join(t.TempDir(), "fork.bundle")
	git(t, fork, "bundle", "create", "-q", bundle, "main")

	from := func(branch string, files map[string]string) {
		git(t, repo, "checkout", "-q", "--detach", base)
		commit(t, repo, branch, files)
	}
	from("clean", map[string]string{"b/b.go": "package b\n", "unwanted/x.txt": "changed\n", "unwanted/y.txt": "new\n"})
	from("breaks", map[string]string{"a/a.go": "package a\n\nfunc A() int { return 2 }\n"})
	from("conflicts", map[string]string{"notes.txt": "two\n"})
	from("defaults", map[string]string{
		"recipes/builtin/digest.yaml": "name: digest\n",
		"b/b.go": `package b

import "os"

type C struct{ Chat *bool }

func (c C) On() bool { return c.Chat == nil || *c.Chat }
func Env() bool      { return os.Getenv("APP_NEW") != "off" }
func Off() bool      { return os.Getenv("APP_QUIET") == "1" }

const Schema = "CREATE TABLE t (id TEXT)"
`})

	kept := filepath.Join(t.TempDir(), "kept")
	for _, c := range []struct {
		name string
		args []string
		code int
		want []string
	}{
		{"clean", []string{"--fork", fork, "clean"}, 0, []string{
			"1 dropped paths", "text conflicts: 0", "new files: 1\n  b/b.go",
			".: build ok", ".: vet ok", ".: tests ok, 1 packages", "RESULT: clean"}},
		{"new defaults, from a bundle", []string{"--fork", bundle, "--fork-ref", "main", "--with", "env MARK=1", "defaults"}, 3, []string{
			"new recipes: 1\n  recipes/builtin/digest.yaml", "nil means on: 1\n  b.C.Chat", "on when unset: 1\n  APP_NEW",
			"schema statements: 1\n  CREATE TABLE t", "other new environment variables: 1\n  APP_QUIET", "new loops: 0"}},
		{"the merge breaks a test", []string{"--fork", fork, "breaks"}, 1, []string{
			"A changed", "tests FAILED in example.com/m/a: the merge breaks it", "RESULT: failed"}},
		{"conflict", []string{"--fork", fork, "--scratch", kept, "conflicts"}, 1, []string{
			"text conflicts: 1\n  notes.txt", "not run, because of the conflicts", "RESULT: conflicts"}},
		{"scratch exists", []string{"--fork", fork, "--scratch", fork, "clean"}, 2, []string{"takes a new folder"}},
		{"no such branch", []string{"--fork", fork, "missing"}, 2, []string{"origin has no branch missing"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			out, code := script(t, repo, "forktrial.sh", nil, append([]string{"--base", base}, c.args...)...)
			wantOutput(t, out, code, c.code, c.want...)
			if c.name == "conflict" {
				if _, err := os.Stat(filepath.Join(kept, "merged", "notes.txt")); err != nil {
					t.Errorf("--scratch was not kept: %v", err)
				}
			}
		})
	}
}
