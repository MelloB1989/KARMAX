package daemon

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/testexec"
)

// bsdTools puts a tar first on PATH that, like macOS's bsdtar, refuses GNU's
// long options, and says where it logs each call.
func bsdTools(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	log := filepath.Join(bin, "calls")
	script := "#!/bin/sh\necho \"$*\" >>" + log + "\nfor a; do case $a in --*) echo \"tar: Option $a is not supported\" >&2; exit 64 ;; esac; done\nexit 64\n"
	testexec.WriteScript(t, filepath.Join(bin, "tar"), script)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

func packedFiles(t *testing.T, stage string) []string {
	t.Helper()
	var got []string
	filepath.WalkDir(stage, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(stage, p)
			got = append(got, filepath.ToSlash(rel))
		}
		return nil
	})
	slices.Sort(got)
	return got
}

func TestFleetdsOwnJobPackNeedsNoGNUTar(t *testing.T) {
	// Not parallel: bsdTools puts its tar on PATH with t.Setenv.
	git := func(t *testing.T, dir string, args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	write := func(dir string, files map[string]string) {
		for name, body := range files {
			os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755)
			os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644)
		}
	}
	tests := []struct {
		name  string
		setup func(t *testing.T, dir string)
		want  []string
	}{
		{"checkout", func(t *testing.T, dir string) {
			git(t, dir, "init", "-q")
			write(dir, map[string]string{"main.go": "package main", "gone.go": "x", "pkg/a.go": "package pkg", ".gitignore": "build/\n", "build/out.bin": "x", "notes.txt": "u"})
			git(t, dir, "add", "main.go", "gone.go", "pkg/a.go", ".gitignore")
			os.Remove(filepath.Join(dir, "gone.go")) // tracked, deleted: GNU tar needed --ignore-failed-read
			os.Symlink("main.go", filepath.Join(dir, "link.go"))
		}, []string{".gitignore", "link.go", "main.go", "notes.txt", "pkg/a.go"}},
		{"plain dir", func(t *testing.T, dir string) {
			write(dir, map[string]string{"a.txt": "a", "sub/b.txt": "b", "sub/.git/HEAD": "x", "node_modules/m.js": "x", ".venv/bin/py": "x", "sub/node_modules/k.js": "k"})
		}, []string{"a.txt", "sub/b.txt", "sub/node_modules/k.js"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			log := bsdTools(t)
			dir := t.TempDir()
			tt.setup(t, dir)
			stage := t.TempDir()
			if _, err := unpack(stage, untarLimits{}, packGitLocal(context.Background(), dir)); err != nil {
				t.Fatal(err)
			}
			if got := packedFiles(t, stage); !slices.Equal(got, tt.want) {
				t.Errorf("packed %v, want %v", got, tt.want)
			}
			if b, err := os.ReadFile(filepath.Join(stage, "main.go")); err == nil && string(b) != "package main" {
				t.Errorf("main.go is %q", b)
			}
			if l, err := os.Readlink(filepath.Join(stage, "link.go")); tt.name == "checkout" && l != "main.go" {
				t.Errorf("link.go: %q %v", l, err)
			}
			if b, _ := os.ReadFile(log); len(b) > 0 {
				t.Errorf("tar ran on fleetd's machine: %s", b)
			}
		})
	}
}
