package gitdiff

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

func TestParse(t *testing.T) {
	cases := []struct {
		name string
		text string
		want []fleetapi.FileDiff
	}{
		{"modified", `diff --git a/main.go b/main.go
index 1111111..2222222 100644
--- a/main.go
+++ b/main.go
@@ -1,3 +1,4 @@ package main
 a
-b
+B
+c
 d
`, []fleetapi.FileDiff{{Path: "main.go", Status: "modified", Added: 2, Deleted: 1, Hunks: []fleetapi.Hunk{{
			OldStart: 1, OldLines: 3, NewStart: 1, NewLines: 4, Header: "package main",
			Lines: []fleetapi.DiffLine{dl(' ', 1, 1, "a"), dl('-', 2, 0, "b"), dl('+', 0, 2, "B"), dl('+', 0, 3, "c"), dl(' ', 3, 4, "d")},
		}}}}},
		{"no newline, then a new file", `diff --git a/a.txt b/a.txt
--- a/a.txt
+++ b/a.txt
@@ -1 +1 @@
-old
\ No newline at end of file
+new
\ No newline at end of file
diff --git a/new file.txt b/new file.txt
new file mode 100644
index 0000000..3333333
--- /dev/null
+++ b/new file.txt
@@ -0,0 +1,2 @@
+x
+
`, []fleetapi.FileDiff{
			{Path: "a.txt", Status: "modified", Added: 1, Deleted: 1, Hunks: []fleetapi.Hunk{{OldStart: 1, OldLines: 1, NewStart: 1, NewLines: 1,
				Lines: []fleetapi.DiffLine{dl('-', 1, 0, "old"), dl('+', 0, 1, "new")}}}},
			{Path: "new file.txt", Status: "added", Added: 2, Hunks: []fleetapi.Hunk{{OldStart: 0, OldLines: 0, NewStart: 1, NewLines: 2,
				Lines: []fleetapi.DiffLine{dl('+', 0, 1, "x"), dl('+', 0, 2, "")}}}},
		}},
		{"rename and mode change", `diff --git a/old.go b/new.go
old mode 100644
new mode 100755
similarity index 100%
rename from old.go
rename to new.go
diff --git a/run.sh b/run.sh
old mode 100644
new mode 100755
`, []fleetapi.FileDiff{
			{Path: "new.go", OldPath: "old.go", Status: "renamed"},
			{Path: "run.sh", Status: "modified"},
		}},
		{"binary, deleted, quoted", `diff --git a/logo.png b/logo.png
new file mode 100644
index 0000000..4444444
Binary files /dev/null and b/logo.png differ
diff --git "a/t\303\251\tst" "b/t\303\251\tst"
deleted file mode 100644
--- "a/t\303\251\tst"
+++ /dev/null
@@ -1 +0,0 @@
-gone
`, []fleetapi.FileDiff{
			{Path: "logo.png", Status: "binary"},
			{Path: "té\tst", Status: "deleted", Deleted: 1, Hunks: []fleetapi.Hunk{{OldStart: 1, OldLines: 1, NewStart: 0, NewLines: 0,
				Lines: []fleetapi.DiffLine{dl('-', 1, 0, "gone")}}}},
		}},
		{"cut short", `diff --git a/a b/a
--- a/a
+++ b/a
@@ -1,5 +1,5 @@
 one
-two
`, []fleetapi.FileDiff{{Path: "a", Status: "modified", Deleted: 1, Hunks: []fleetapi.Hunk{{OldStart: 1, OldLines: 5, NewStart: 1, NewLines: 5,
			Lines: []fleetapi.DiffLine{dl(' ', 1, 1, "one"), dl('-', 2, 0, "two")}}}}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Parse(c.text)
			if !sameFiles(got, c.want) {
				t.Errorf("got  %+v\nwant %+v", got, c.want)
			}
		})
	}
}

func dl(kind byte, old, new int, text string) fleetapi.DiffLine {
	return fleetapi.DiffLine{Kind: kind, Old: old, New: new, Text: text}
}

func sameFiles(a, b []fleetapi.FileDiff) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := a[i], b[i]
		if x.Path != y.Path || x.OldPath != y.OldPath || x.Status != y.Status || x.Added != y.Added || x.Deleted != y.Deleted || len(x.Hunks) != len(y.Hunks) {
			return false
		}
		for j := range x.Hunks {
			h, k := x.Hunks[j], y.Hunks[j]
			if h.OldStart != k.OldStart || h.OldLines != k.OldLines || h.NewStart != k.NewStart || h.NewLines != k.NewLines || h.Header != k.Header || len(h.Lines) != len(k.Lines) {
				return false
			}
			for n := range h.Lines {
				if h.Lines[n] != k.Lines[n] {
					return false
				}
			}
		}
	}
	return true
}

// repo is a new git repository in a temp dir, on main, with one commit.
func repo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	write(t, dir, "a.go", "package a\n\nfunc A() {}\n")
	write(t, dir, ".gitignore", "*.log\n")
	commit(t, dir, "first")
	return dir
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=agent-01", "GIT_AUTHOR_EMAIL=agent-01@example.com",
		"GIT_COMMITTER_NAME=agent-01", "GIT_COMMITTER_EMAIL=agent-01@example.com", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func commit(t *testing.T, dir, msg string) {
	t.Helper()
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", msg)
}

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func byPath(d *fleetapi.Diff) map[string]fleetapi.FileDiff {
	m := map[string]fleetapi.FileDiff{}
	for _, f := range d.Files {
		m[f.Path] = f
	}
	return m
}

func TestDiffAgainstMergeBase(t *testing.T) {
	dir := repo(t)
	keep := strings.Repeat("// enough alike to be a rename\n", 8)
	write(t, dir, "a.go", "package a\n\nfunc A() {}\n"+keep)
	commit(t, dir, "longer")
	git(t, dir, "checkout", "-q", "-b", "work")
	write(t, dir, "a.go", "package a\n\nfunc A() { B() }\n"+keep)
	git(t, dir, "mv", "a.go", "b.go")
	write(t, dir, "img.bin", "\x00\x01\x02binary")
	commit(t, dir, "work")
	git(t, dir, "checkout", "-q", "main")
	write(t, dir, "main-only.txt", "x\n")
	commit(t, dir, "main moves on")

	d, err := Diff(context.Background(), dir, "main", "work", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if d.MergeBase == "" || d.Truncated {
		t.Errorf("merge-base %q, truncated %v", d.MergeBase, d.Truncated)
	}
	m := byPath(d)
	if _, ok := m["main-only.txt"]; ok {
		t.Error("the diff has main's own change: it is not against the merge-base")
	}
	if f := m["b.go"]; f.Status != "renamed" || f.OldPath != "a.go" || f.Added != 1 || f.Deleted != 1 {
		t.Errorf("b.go: %+v", f)
	}
	if f := m["img.bin"]; f.Status != "binary" {
		t.Errorf("img.bin: %+v", f)
	}
}

func TestDiffTruncates(t *testing.T) {
	dir := repo(t)
	git(t, dir, "checkout", "-q", "-b", "work")
	for _, n := range []string{"x1", "x2", "x3"} {
		write(t, dir, n+".txt", strings.Repeat(n+" line\n", 200))
	}
	commit(t, dir, "big")
	d, err := Diff(context.Background(), dir, "main", "work", Options{MaxBytes: 3000})
	if err != nil {
		t.Fatal(err)
	}
	if !d.Truncated {
		t.Fatal("not truncated")
	}
	if len(d.Files) != 1 || d.Files[0].Path != "x1.txt" || d.Files[0].Added != 200 {
		t.Errorf("want only x1.txt whole, got %+v", d.Files)
	}
}

func TestWorkTreeLeavesTheIndexAlone(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.go", "package a\n\nfunc A() { /* staged */ }\n")
	git(t, dir, "add", "a.go")
	write(t, dir, "a.go", "package a\n\nfunc A() { /* staged, then more */ }\n")
	write(t, dir, "new/untracked.go", "package new\n")
	write(t, dir, "debug.log", "ignored\n")
	before := git(t, dir, "status", "--porcelain")

	d, err := WorkTree(context.Background(), dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	m := byPath(d)
	if f := m["a.go"]; f.Added != 1 || f.Deleted != 1 || !strings.Contains(f.Hunks[0].Lines[len(f.Hunks[0].Lines)-1].Text, "then more") {
		t.Errorf("a.go: %+v", f)
	}
	if f := m["new/untracked.go"]; f.Status != "added" {
		t.Errorf("untracked file: %+v", f)
	}
	if _, ok := m["debug.log"]; ok {
		t.Error("an ignored file is in the diff")
	}
	if after := git(t, dir, "status", "--porcelain"); after != before {
		t.Errorf("the status changed:\n%s\nto\n%s", before, after)
	}
}

func TestSnapshotAndTimeline(t *testing.T) {
	dir := repo(t)
	ctx := context.Background()
	git(t, dir, "checkout", "-q", "-b", "work")
	if sha, err := Snapshot(ctx, dir, "refs/fleet/snap/t1/1"); err != nil || sha != "" {
		t.Fatalf("a clean worktree made a snapshot: %q %v", sha, err)
	}
	write(t, dir, "wip.go", "package a\n")
	before := git(t, dir, "status", "--porcelain")
	sha, err := Snapshot(ctx, dir, "refs/fleet/snap/t1/1")
	if err != nil || sha == "" {
		t.Fatalf("no snapshot: %q %v", sha, err)
	}
	if after := git(t, dir, "status", "--porcelain"); after != before {
		t.Errorf("the snapshot changed the status:\n%s\nto\n%s", before, after)
	}
	if got := git(t, dir, "rev-parse", "refs/fleet/snap/t1/1"); got != sha {
		t.Errorf("the ref holds %s, not %s", got, sha)
	}
	if got := git(t, dir, "show", "--format=", "--name-only", sha); got != "wip.go" {
		t.Errorf("the snapshot holds %q", got)
	}
	if again, err := Snapshot(ctx, dir, "refs/fleet/snap/t1/2"); err != nil || again != "" {
		t.Errorf("an unchanged worktree made a snapshot: %q %v", again, err)
	}
	time.Sleep(1100 * time.Millisecond) // commit times are in seconds
	commit(t, dir, "wip done")

	tl, err := Timeline(ctx, dir, "main", "work", "refs/fleet/snap/t1")
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, it := range tl.Items {
		kinds = append(kinds, it.Kind+":"+it.Subject)
	}
	want := "base:first snapshot:snapshot: 1 file changed, 1 insertion(+) commit:wip done"
	if got := strings.Join(kinds, " "); got != want {
		t.Errorf("timeline %q, want %q", got, want)
	}

	d, err := Diff(ctx, dir, "main", tl.Items[1].Ref, Options{})
	if err != nil || len(d.Files) != 1 || d.Files[0].Path != "wip.go" {
		t.Errorf("the diff at the snapshot: %+v %v", d, err)
	}
}

func TestErrorsNameTheCommand(t *testing.T) {
	dir := repo(t)
	_, err := Diff(context.Background(), dir, "main", "no-such-branch", Options{})
	if err == nil || !strings.HasPrefix(err.Error(), "git merge-base") {
		t.Errorf("err = %v", err)
	}
}
