package desk

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=op", "-c", "user.email=op@example.com", "-c", "protocol.file.allow=always"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

// trustRepos is main (with a folder, a nested repository, a submodule), its worktree wt, and plain, no repository.
func trustRepos(t *testing.T) string {
	t.Helper()
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"main/sub", "main/nested/deep", "lib", "plain/sub", "liar"} {
		os.MkdirAll(filepath.Join(top, d), 0o755)
	}
	for _, r := range []string{"main", "main/nested", "lib"} {
		git(t, filepath.Join(top, r), "init", "-q")
		git(t, filepath.Join(top, r), "commit", "-q", "--allow-empty", "-m", "x")
	}
	git(t, filepath.Join(top, "main"), "worktree", "add", "-q", filepath.Join(top, "wt"))
	git(t, filepath.Join(top, "main"), "submodule", "--quiet", "add", filepath.Join(top, "lib"), "mod")
	git(t, top, "clone", "-q", "--bare", "main", "bare.git")
	git(t, filepath.Join(top, "bare.git"), "worktree", "add", "-q", filepath.Join(top, "barewt"))
	os.MkdirAll(filepath.Join(top, "wt", "in"), 0o755)
	b, _ := os.ReadFile(filepath.Join(top, "wt", ".git"))
	os.WriteFile(filepath.Join(top, "liar", ".git"), b, 0o644)
	os.Symlink(filepath.Join(top, "main"), filepath.Join(top, "link"))
	return top
}

func TestTrustRootIsClaudeCodes(t *testing.T) {
	t.Parallel()
	top := trustRepos(t)
	for dir, want := range map[string]string{
		"main": "main", "main/sub": "main", "link/sub": "main",
		"wt": "main", "wt/in": "main",
		"main/nested": "main/nested", "main/nested/deep": "main/nested", "main/mod": "main/mod",
		"barewt": "barewt",
		"liar":   "liar", // its .git names a worktree that is not it
		"plain":  "plain", "plain/sub": "plain/sub",
	} {
		if got := trustRoot(filepath.Join(top, dir)); got != filepath.Join(top, want) {
			t.Errorf("%s: %s, want %s", dir, got, want)
		}
	}
}

// Opening a folder from the desk trusts its git root, before Claude Code starts, and nothing else.
func TestCreateTrustsTheFoldersGitRoot(t *testing.T) {
	t.Parallel()
	top := trustRepos(t)
	d := newTestDesk(t)
	trusted := func() string {
		b, _ := os.ReadFile(d.ClaudeDir + ".json")
		var f struct {
			Projects map[string]struct{ HasTrustDialogAccepted bool }
		}
		json.Unmarshal(b, &f)
		var got []string
		for p, e := range f.Projects {
			if e.HasTrustDialogAccepted {
				got = append(got, strings.TrimPrefix(p, top+"/"))
			}
		}
		return strings.Join(got, " ")
	}
	d.create(fleetapi.DeskCreate{Dir: filepath.Join(top, "main"), Name: "sh", Command: "shell"})
	if got := trusted(); got != "" {
		t.Errorf("a shell trusted %s", got)
	}
	d.create(fleetapi.DeskCreate{Dir: filepath.Join(top, "wt", "in"), Name: "a"})
	if got := trusted(); got != "main" {
		t.Errorf("trusted %q, want main", got)
	}
}

// A home that is a git repository (dotfiles) is never trusted as a whole, nor is anything above it.
func TestTheHomeIsNeverTrusted(t *testing.T) {
	t.Parallel()
	d := newTestDesk(t)
	home, err := filepath.EvalSymlinks(d.home)
	if err != nil {
		t.Fatal(err)
	}
	git(t, home, "init", "-q")
	os.MkdirAll(filepath.Join(home, "plain", "sub"), 0o755)
	d.create(fleetapi.DeskCreate{Name: "blank"})
	d.create(fleetapi.DeskCreate{Name: "sub", Dir: filepath.Join(home, "plain", "sub")})
	for _, dir := range []string{home, filepath.Dir(home), "/"} {
		d.Trust(context.Background(), "", dir)
	}
	if b, err := os.ReadFile(d.ClaudeDir + ".json"); err == nil && strings.Contains(string(b), "hasTrustDialogAccepted") {
		t.Errorf("trusted: %s", b)
	}
	os.MkdirAll(filepath.Join(home, "repo"), 0o755)
	git(t, filepath.Join(home, "repo"), "init", "-q")
	d.create(fleetapi.DeskCreate{Name: "repo", Dir: filepath.Join(home, "repo")})
	if b, _ := os.ReadFile(d.ClaudeDir + ".json"); !strings.Contains(string(b), home+"/repo") {
		t.Errorf("a repository in the home is not trusted: %s", b)
	}
}

func TestTrustDirWritesOnlyWhenItMust(t *testing.T) {
	sh := []string{"/bin/sh", "-c"}
	for _, c := range []struct{ name, before, after, err string }{
		{"no file", "", `{"projects":{"/r":{"hasTrustDialogAccepted":true}}}`, ""},
		{"no projects", `{"a":1}`, `{"a":1,"projects":{"/r":{"hasTrustDialogAccepted":true}}}`, ""},
		{"null projects", `{"projects":null}`, `{"projects":{"/r":{"hasTrustDialogAccepted":true}}}`, ""},
		{"already trusted", `{"projects":{"/r":{"hasTrustDialogAccepted":true}}}`, "same", ""},
		{"not JSON", `{"a":`, "same", "not a JSON object"},
		{"odd projects", `{"projects":[]}`, "same", "projects is not an object"},
	} {
		t.Run(c.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), ".claude.json")
			if c.before != "" {
				if err := os.WriteFile(file, []byte(c.before), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			err := trustDir(context.Background(), sh, file, "/r")
			if (c.err == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.err)) {
				t.Fatalf("trustDir = %v, want %q", err, c.err)
			}
			b, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if c.after == "same" {
				if string(b) != c.before {
					t.Fatalf("rewritten: %s", b)
				}
				return
			}
			var got, want any
			if json.Unmarshal(b, &got) != nil || json.Unmarshal([]byte(c.after), &want) != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("got %s, want %s", b, c.after)
			}
			if fi, _ := os.Stat(file); fi.Mode().Perm() != 0o600 {
				t.Errorf("mode %v, want 0600", fi.Mode())
			}
		})
	}
}

// A file Claude Code changed after fleetd read it is not overwritten.
func TestTrustWriteRefusesAChangedFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), ".claude.json")
	if err := os.WriteFile(file, []byte(`{"new":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := trustRun(context.Background(), []string{"/bin/sh", "-c"}, strings.NewReader("{}"), trustWriteScript, file, "1 2")
	if err == nil || !strings.Contains(err.Error(), "exit status 75") {
		t.Fatalf("write over a changed file: %v", err)
	}
	if b, _ := os.ReadFile(file); string(b) != `{"new":1}` {
		t.Fatalf("overwritten: %s", b)
	}
}
