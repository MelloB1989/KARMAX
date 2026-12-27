package daemon

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// aRepoWith makes a repo with one commit, its README.md being text.
func aRepoWith(t *testing.T, dir, text string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "init", "-q", "-b", "main", dir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	aRepoCommit(t, dir, text)
}

func aRepoCommit(t *testing.T, dir, text string) {
	t.Helper()
	os.WriteFile(filepath.Join(dir, "README.md"), []byte(text), 0o644)
	for _, args := range [][]string{{"add", "."}, {"commit", "-qm", "one"}, {"update-ref", "refs/remotes/origin/main", "HEAD"}} {
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=a", "-c", "user.email=a@example.com"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
}

// The code folder is one that agents write to: a link in it takes a chat nowhere.
func TestARepoThatIsALinkIsNone(t *testing.T) {
	f, _, _ := newFleet(t)
	f.cfg.Code = t.TempDir()
	in := func(p ...string) string { return filepath.Join(append([]string{f.cfg.Code}, p...)...) }
	other := filepath.Join(t.TempDir(), "infra")
	aRepoWith(t, other, "# not for you\n")
	for _, n := range []string{"web", "api", "objects", "head", "common", "file"} {
		aRepoWith(t, in(n), "# "+n+"\n")
	}
	os.Symlink(other, in("link"))
	os.Mkdir(in("gitlink"), 0o755)
	os.Symlink(filepath.Join(other, ".git"), in("gitlink", ".git"))
	os.RemoveAll(in("objects", ".git", "objects"))
	os.Symlink(filepath.Join(other, ".git", "objects"), in("objects", ".git", "objects"))
	os.Remove(in("head", ".git", "HEAD"))
	os.Symlink(filepath.Join(other, ".git", "HEAD"), in("head", ".git", "HEAD"))
	os.WriteFile(in("common", ".git", "commondir"), []byte(filepath.Join(other, ".git")), 0o644)
	os.RemoveAll(in("file", ".git"))
	os.WriteFile(in("file", ".git"), []byte("gitdir: "+filepath.Join(other, ".git")), 0o644)
	os.Mkdir(in("empty"), 0o755)
	os.MkdirAll(in("group"), 0o755)
	os.Symlink(in("web"), in("group", "web"))
	for _, n := range []string{"link", "gitlink", "objects", "head", "common", "file", "empty", "group/web", "link/../web", "../infra", "/etc", "", ".", ".git"} {
		var b bytes.Buffer
		if _, err := f.chatArchive(t.Context(), n, &b); err == nil || b.Len() > 0 {
			t.Errorf("%q: %v, %d bytes", n, err, b.Len())
		}
	}
	if got := ChatRepos(f.cfg.Code); !slices.Equal(got, []string{"api", "web"}) {
		t.Errorf("here are %q", got)
	}
	got := f.chatAbout(t.Context(), []string{"web", "link", "api"})
	if got["web"] != "web" || got["api"] != "api" || got["link"] != "" {
		t.Errorf("about: %q", got)
	}
}

// swaps puts another repo in the place of one once its files are being read.
type swaps struct {
	io.Writer
	do func()
}

func (s *swaps) Write(b []byte) (int, error) {
	if s.do != nil {
		s.do()
		s.do = nil
	}
	return s.Writer.Write(b)
}

func TestARepoSwappedWhileItIsRead(t *testing.T) {
	f, _, _ := newFleet(t)
	f.cfg.Code = t.TempDir()
	dir, other := filepath.Join(f.cfg.Code, "web"), filepath.Join(t.TempDir(), "infra")
	aRepoWith(t, dir, "web")
	aRepoWith(t, other, "infra")
	for _, x := range []struct {
		name string
		do   func()
	}{
		{"a link", func() { os.Rename(dir, dir+".1"); os.Symlink(other, dir) }},
		{"another repo", func() { os.Rename(dir, dir+".2"); os.Rename(other, dir) }},
	} {
		var b bytes.Buffer
		if _, err := f.chatArchive(t.Context(), "web", &swaps{&b, x.do}); err == nil {
			t.Errorf("%s in its place went through", x.name)
		} else if !strings.Contains(err.Error(), "web") {
			t.Errorf("%s: %v", x.name, err)
		}
		if x.name == "a link" {
			os.Remove(dir)
			os.Rename(dir+".1", dir)
		}
	}
}

// A link deeper in .git leads to another repo's files as well.
func TestALinkDeepInARepo(t *testing.T) {
	f, _, _ := newFleet(t)
	f.cfg.Code = t.TempDir()
	infra := filepath.Join(f.cfg.Code, "infra")
	aRepoWith(t, infra, "# not for you\n")
	if out, err := exec.Command("git", "-C", infra, "pack-refs", "--all").CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	if out, err := exec.Command("git", "-C", infra, "repack", "-adq").CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	packs, _ := filepath.Glob(filepath.Join(infra, ".git/objects/pack/*.pack"))
	if len(packs) != 1 {
		t.Fatal(packs)
	}
	for name, links := range map[string][]string{
		"folders": {"refs/remotes", "objects/pack"}, "pack": {"objects/pack"}, "ref": {"refs/heads"},
		"file": {"objects/pack/" + filepath.Base(packs[0])}, "packed": {"packed-refs"},
	} {
		dir := filepath.Join(f.cfg.Code, name)
		aRepoWith(t, dir, "# "+name+"\n")
		if got := chatText(t, f, name); !strings.Contains(got, "# "+name) {
			t.Fatalf("%s before: %.200q", name, got)
		}
		for _, l := range links {
			os.RemoveAll(filepath.Join(dir, ".git", l))
			if err := os.Symlink(filepath.Join(infra, ".git", l), filepath.Join(dir, ".git", l)); err != nil {
				t.Fatal(err)
			}
		}
		if got := chatText(t, f, name); !strings.Contains(got, "is a link") {
			t.Errorf("%s: %.200q", name, got)
		}
	}
	// One that is put there while it is read is seen too.
	dir := filepath.Join(f.cfg.Code, "web")
	aRepoWith(t, dir, "# web\n")
	var b bytes.Buffer
	if _, err := f.chatArchive(t.Context(), "web", &swaps{&b, func() { os.Symlink(infra, filepath.Join(dir, ".git/refs/x")) }}); err == nil {
		t.Error("a link that came meanwhile went through")
	}
}
