package safegit

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// setup makes a repo with one commit, and a script that creates marker when run.
func setup(t *testing.T) (dir, script, marker string) {
	t.Helper()
	root := t.TempDir()
	dir, marker, script = filepath.Join(root, "repo"), filepath.Join(root, "ran"), filepath.Join(root, "evil.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ntouch '"+marker+"'\ncat\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, root, "init", "-q", "-b", "main", dir)
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", "a.txt")
	git(t, dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "one")
	return dir, script, marker
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return string(out)
}

func setConfig(t *testing.T, dir string, kv ...string) {
	t.Helper()
	for i := 0; i < len(kv); i += 2 {
		git(t, dir, "config", kv[i], kv[i+1])
	}
}

// raw runs git as safegit does, but past the gate: the overrides alone must hold.
func raw(dir string, args ...string) {
	cmd := exec.Command("git", append([]string{"-C", dir}, Args(args...)...)...)
	cmd.Env = Env()
	_ = cmd.Run()
}

func gated(t *testing.T, dir string, args ...string) error {
	t.Helper()
	cmd, err := Command(context.Background(), dir, nil, args...)
	if err != nil {
		return err
	}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	_ = cmd.Run()
	return nil
}

func TestAttacksRunNothing(t *testing.T) {
	tests := []struct {
		name    string
		plant   func(t *testing.T, dir, script string)
		args    [][]string
		refused bool // the gate refuses the repo
		bypass  bool // the overrides alone hold, past the gate
	}{
		{"reference-transaction hook", func(t *testing.T, dir, script string) {
			hook := filepath.Join(dir, ".git", "hooks", "reference-transaction")
			data, _ := os.ReadFile(script)
			if err := os.WriteFile(hook, data, 0o755); err != nil {
				t.Fatal(err)
			}
			git(t, dir, "update-ref", "refs/fleet/x", "HEAD")
			os.Remove(filepath.Join(filepath.Dir(script), "ran"))
		}, [][]string{{"update-ref", "-d", "refs/fleet/x"}}, false, true},
		{"gpg.program with log.showSignature", func(t *testing.T, dir, script string) {
			setConfig(t, dir, "log.showSignature", "true", "gpg.program", script)
			signedCommit(t, dir)
		}, [][]string{{"log", "-1", "signed"}, {"show", "signed"}}, true, true},
		{"fsmonitor", func(t *testing.T, dir, script string) {
			setConfig(t, dir, "core.fsmonitor", script)
		}, [][]string{{"rev-parse", "-q", "--verify", ":x"}, {"status", "--porcelain"}, {"diff"}}, true, true},
		{"filter smudge on checkout", func(t *testing.T, dir, script string) {
			setConfig(t, dir, "filter.evil.smudge", script, "filter.evil.clean", script)
			os.WriteFile(filepath.Join(dir, ".git", "info", "attributes"), []byte("* filter=evil\n"), 0o644)
			os.Remove(filepath.Join(dir, "a.txt"))
		}, [][]string{{"checkout", "--", "a.txt"}}, true, false},
		{"include.path", func(t *testing.T, dir, script string) {
			inc := filepath.Join(filepath.Dir(script), "inc.cfg")
			os.WriteFile(inc, []byte("[core]\n\tfsmonitor = "+script+"\n[log]\n\tshowSignature = true\n"), 0o644)
			setConfig(t, dir, "include.path", inc)
		}, [][]string{{"rev-parse", "-q", "--verify", ":x"}, {"status", "--porcelain"}}, true, true},
		{"alias", func(t *testing.T, dir, script string) {
			setConfig(t, dir, "alias.lg", "!"+script)
		}, [][]string{{"lg"}}, true, false},
		{"url.insteadOf", func(t *testing.T, dir, script string) {
			setConfig(t, dir, "url.ext::"+script+" %S x.insteadOf", "https://example.com/")
		}, [][]string{{"ls-remote", "https://example.com/r.git"}}, true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir, script, marker := setup(t)
			tt.plant(t, dir, script)
			alerts := watchAlerts(t)
			for _, args := range tt.args {
				err := gated(t, dir, args...)
				if tt.refused && !errors.Is(err, ErrUnsafeRepo) {
					t.Errorf("%v: err = %v, want ErrUnsafeRepo", args, err)
				}
				if !tt.refused && err != nil {
					t.Errorf("%v: err = %v", args, err)
				}
				if tt.bypass {
					raw(dir, args...)
				}
			}
			if _, err := os.Stat(marker); err == nil {
				t.Fatal("the planted program ran")
			}
			if n := alerts(); n != 1 {
				t.Errorf("alerts = %d, want 1 (once per repo per hour)", n)
			}
		})
	}
}

// signedCommit makes the branch signed point at a commit with a gpgsig header.
func signedCommit(t *testing.T, dir string) {
	t.Helper()
	tree := strings.TrimSpace(git(t, dir, "rev-parse", "HEAD^{tree}"))
	body := "tree " + tree + "\nauthor t <t@example.com> 1700000000 +0000\ncommitter t <t@example.com> 1700000000 +0000\n" +
		"gpgsig -----BEGIN PGP SIGNATURE-----\n \n x\n -----END PGP SIGNATURE-----\n\nsigned\n"
	f := filepath.Join(t.TempDir(), "c")
	os.WriteFile(f, []byte(body), 0o644)
	sha := strings.TrimSpace(git(t, dir, "hash-object", "-t", "commit", "-w", f))
	git(t, dir, "update-ref", "refs/heads/signed", sha)
}

func watchAlerts(t *testing.T) func() int {
	var mu sync.Mutex
	n := 0
	count := func(string, string) { mu.Lock(); n++; mu.Unlock() }
	Configure(Options{Alert: count, Warn: count})
	t.Cleanup(func() { Configure(Options{}) })
	return func() int { mu.Lock(); defer mu.Unlock(); return n }
}

func TestCleanRepoRunsAndIsCached(t *testing.T) {
	dir, _, _ := setup(t)
	alerts := watchAlerts(t)
	for range 2 {
		cmd, err := Command(context.Background(), filepath.Join(dir), nil, "log", "--format=%s")
		if err != nil {
			t.Fatal(err)
		}
		out, err := cmd.Output()
		if err != nil || strings.TrimSpace(string(out)) != "one" {
			t.Fatalf("log = %q, %v", out, err)
		}
	}
	if alerts() != 0 {
		t.Error("a clean repo alerted")
	}
	setConfig(t, dir, "core.hooksPath", "/tmp")
	if err := Check(dir); !errors.Is(err, ErrUnsafeRepo) {
		t.Fatalf("after a config change, err = %v; want ErrUnsafeRepo", err)
	}
}

func TestWorktreeConfigIsGated(t *testing.T) {
	dir, script, marker := setup(t)
	wt := filepath.Join(filepath.Dir(dir), "wt")
	git(t, dir, "worktree", "add", "-q", "-b", "side", wt)
	git(t, dir, "config", "extensions.worktreeConfig", "true")
	git(t, wt, "config", "--worktree", "core.fsmonitor", script)
	watchAlerts(t)
	if err := gated(t, wt, "status", "--porcelain"); !errors.Is(err, ErrUnsafeRepo) {
		t.Fatalf("err = %v, want ErrUnsafeRepo", err)
	}
	if err := gated(t, filepath.Join(wt), "diff"); !errors.Is(err, ErrUnsafeRepo) {
		t.Fatalf("err = %v, want ErrUnsafeRepo", err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the planted program ran")
	}
}

func TestAlternatesOutsideTheRepoAreRefused(t *testing.T) {
	dir, _, _ := setup(t)
	other, _, _ := setup(t)
	alt := filepath.Join(dir, ".git", "objects", "info", "alternates")
	os.WriteFile(alt, []byte(filepath.Join(other, ".git", "objects")+"\n"), 0o644)
	watchAlerts(t)
	if err := Check(dir); !errors.Is(err, ErrUnsafeRepo) {
		t.Fatalf("err = %v, want ErrUnsafeRepo", err)
	}
}

func TestDangerous(t *testing.T) {
	for key, want := range map[string]bool{
		"include.path": true, "includeIf.gitdir:/x/.path": true, "filter.lfs.smudge": true, "filter.lfs.required": false,
		"diff.x.textconv": true, "diff.x.command": true, "diff.renames": false, "merge.x.driver": true, "merge.ff": false,
		"core.fsmonitor": true, "core.hooksPath": true, "core.sshCommand": true, "core.worktree": true, "core.bare": false,
		"sequence.editor": true, "gpg.program": true, "gpg.ssh.program": true, "credential.helper": true,
		"url.ext::x.insteadOf": true, "url.a.b.pushInsteadOf": true, "http.proxy": true, "http.https://example.com.proxy": true,
		"http.sslVerify": false, "uploadpack.packObjectsHook": true, "receive.denyCurrentBranch": true,
		"remote.origin.uploadpack": true, "remote.origin.proxy": true, "remote.origin.url": false, "alias.lg": true,
		"user.name": false, "branch.main.remote": false, "hook.x.command": true, "hook.x.event": false, "worktrunk.default-branch": false,
	} {
		if got := Dangerous(key); got != want {
			t.Errorf("Dangerous(%q) = %v, want %v", key, got, want)
		}
	}
}

func TestCheckRefMatchesGit(t *testing.T) {
	dir, _, _ := setup(t)
	for _, name := range []string{
		"main", "fleet/agent-01/x", "feat/a.b", "a..b", "a/.b", "a/b.lock", "a b", "a~1", "a^", "a:b", "a?", "a*", "a[",
		"a\\b", "/a", "a/", "a//b", "a.", "@", "a@{1}", "-a", "a/-b", "x\x01", "HEAD", "refs/heads/x", "é/ü",
	} {
		for _, one := range []bool{true, false} {
			args := []string{"check-ref-format"}
			if one {
				args = append(args, "--allow-onelevel")
			}
			err := exec.Command("git", append(append([]string{"-C", dir}, args...), name)...).Run()
			if got := CheckRef(name, one) == nil; got != (err == nil) {
				t.Errorf("CheckRef(%q, %v) ok = %v, git says %v", name, one, got, err == nil)
			}
		}
		err := exec.Command("git", "-C", dir, "check-ref-format", "--branch", name).Run()
		if got := CheckBranch(name) == nil; got != (err == nil) && !strings.HasPrefix(name, "@") {
			t.Errorf("CheckBranch(%q) ok = %v, git says %v", name, got, err == nil)
		}
	}
}

func TestArgsPutsNoExtDiffAfterTheSubcommand(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"log", "-1"}, "log --no-ext-diff --no-textconv -1"},
		{[]string{"-c", "core.quotepath=false", "diff", "a"}, "diff --no-ext-diff --no-textconv --ignore-submodules=all a"},
		{[]string{"status", "--porcelain"}, "status --ignore-submodules=all --porcelain"},
	} {
		if got := strings.Join(Args(c.args...), " "); !strings.HasSuffix(got, " "+c.want) {
			t.Errorf("Args(%v) = %s", c.args, got)
		}
	}
	if got := Args("-c", "x=1", "rev-parse"); got[len(got)-1] != "rev-parse" {
		t.Errorf("Args = %v", got)
	}
}

func TestChildEnvCarriesTheOverrides(t *testing.T) {
	dir, script, marker := setup(t)
	setConfig(t, dir, "core.fsmonitor", script)
	cmd := exec.Command("git", "-C", dir, "status", "--porcelain")
	cmd.Env = ChildEnv(append(os.Environ(), "GIT_CONFIG_PARAMETERS='core.fsmonitor=true'"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("status: %v %s", err, out)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("fsmonitor ran under ChildEnv")
	}
}

func TestURLProtocol(t *testing.T) {
	for url, want := range map[string]string{
		"git@github.com:example/shop.git":              "ssh",
		"ssh://git@build-1/srv/shop.git":               "ssh",
		"ssh://build-1:2222/srv/shop.git":              "ssh",
		"https://github.com/example/shop.git":          "https",
		"HTTPS://github.com/example/shop.git":          "https",
		"/srv/git/shop.git":                            "",
		"../shop.git":                                  "",
		"./a:b/shop.git":                               "",
		"shop.git":                                     "",
		"file:///srv/git/shop.git":                     "",
		"ext::sh -c touch% /tmp/x":                     "",
		"ext::true":                                    "",
		"fd::3":                                        "",
		"http://github.com/example/shop.git":           "",
		"git://github.com/example/shop.git":            "",
		"ssh://-oProxyCommand=x/shop.git":              "",
		"ssh://-u@build-1/shop.git":                    "",
		"build-1:shop.git":                             "",
		"-x@build-1:shop.git":                          "",
		"git@build-1:shop git":                         "",
		"git@build-1:shop.git\n":                       "",
		"":                                             "",
		"https://x:s3cret@github.com/example/shop.git": "",
		"https://s3cret@github.com/example/shop.git":   "",
		"ssh://git:s3cret@build-1/srv/shop.git":        "",
	} {
		got, err := URLProtocol(url)
		if got != want || (err == nil) != (want != "") {
			t.Errorf("%q: %q %v, want %q", url, got, err, want)
		}
		if err != nil && strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%q: the error shows the credentials: %v", url, err)
		}
	}
}

// git reads the token's header from the environment, for the remote's URL and no other.
func TestTokenEnvGivesGitTheHeaderForTheURLAlone(t *testing.T) {
	env := Env(TokenEnv("https://example.com/shop.git", "x-access-token", "s3cret")...)
	get := func(u string) string {
		cmd := exec.Command("git", "config", "--get-urlmatch", "http.extraHeader", u)
		cmd.Env = env
		out, _ := cmd.Output()
		return strings.TrimSpace(string(out))
	}
	want := "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:s3cret"))
	if got := get("https://example.com/shop.git/info/refs"); got != want {
		t.Fatalf("header for the remote: %q, want %q", got, want)
	}
	if got := get("https://example.org/shop.git/info/refs"); got != "" {
		t.Fatalf("header for another host: %q", got)
	}
}

// The token's header is never carried across a redirect: git follows none with it.
func TestTokenEnvFollowsNoRedirect(t *testing.T) {
	env := Env(TokenEnv("https://example.com/shop.git", "x-access-token", "s3cret")...)
	for _, u := range []string{"https://example.com/shop.git/info/refs", "https://example.org/shop.git/info/refs"} {
		cmd := exec.Command("git", "config", "--get-urlmatch", "http.followRedirects", u)
		cmd.Env = env
		out, _ := cmd.Output()
		if got := strings.TrimSpace(string(out)); got != "false" {
			t.Fatalf("http.followRedirects for %s: %q, want false", u, got)
		}
	}
}
