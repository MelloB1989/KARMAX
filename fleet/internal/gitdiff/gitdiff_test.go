package gitdiff

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

func TestParse(t *testing.T) {
	t.Parallel()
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
				Lines: []fleetapi.DiffLine{dl('-', 1, 0, "old"), dl('\\', 0, 0, noEOL), dl('+', 0, 1, "new"), dl('\\', 0, 0, noEOL)}}}},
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
		{"line endings and the last newline", "diff --git a/w.txt b/w.txt\n--- a/w.txt\n+++ b/w.txt\n" +
			"@@ -1,2 +1,2 @@ head\r\n-crlf\r\n+crlf\n same\n\\ No newline at end of file\n", []fleetapi.FileDiff{
			{Path: "w.txt", Status: "modified", Added: 1, Deleted: 1, Hunks: []fleetapi.Hunk{{OldStart: 1, OldLines: 2, NewStart: 1, NewLines: 2, Header: "head",
				Lines: []fleetapi.DiffLine{dl('-', 1, 0, "crlf\r"), dl('+', 0, 1, "crlf"), dl(' ', 2, 2, "same"), dl('\\', 0, 0, noEOL)}}}},
		}},
		{"control bytes in a path", `diff --git "a/a\nb" "b/a\nb"
new file mode 100644
--- /dev/null
+++ "b/a\nb"
@@ -0,0 +1 @@
+x
`, []fleetapi.FileDiff{{Path: "a\nb", Status: "added", Added: 1, Hunks: []fleetapi.Hunk{{NewStart: 1, NewLines: 1,
			Lines: []fleetapi.DiffLine{dl('+', 0, 1, "x")}}}}}},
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

const noEOL = "No newline at end of file"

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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	dir := repo(t)
	ctx := context.Background()
	git(t, dir, "checkout", "-q", "-b", "work")
	if sha, _, err := Snapshot(ctx, dir, "refs/fleet/snap/t1/1"); err != nil || sha != "" {
		t.Fatalf("a clean worktree made a snapshot: %q %v", sha, err)
	}
	write(t, dir, "wip.go", "package a\n")
	before := git(t, dir, "status", "--porcelain")
	sha, at, err := Snapshot(ctx, dir, "refs/fleet/snap/t1/1")
	if err != nil || sha == "" || at != "refs/fleet/snap/t1/1" {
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
	if again, _, err := Snapshot(ctx, dir, "refs/fleet/snap/t1/2"); err != nil || again != "" {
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
	t.Parallel()
	dir := repo(t)
	_, err := Diff(context.Background(), dir, "main", "no-such-branch", Options{})
	if err == nil || !strings.HasPrefix(err.Error(), "git rev-parse") {
		t.Errorf("err = %v", err)
	}
}

func TestSnapshotRefusesOtherRefs(t *testing.T) {
	t.Parallel()
	dir := repo(t)
	write(t, dir, "wip.go", "package a\n")
	main := git(t, dir, "rev-parse", "refs/heads/main")
	for _, ref := range []string{"refs/heads/main", "HEAD", "refs/fleet/snap/1", "refs/fleet/snap/t1/x",
		"refs/fleet/snap/t1/-1", "refs/fleet/snap/../heads/main/1", "refs/fleet/snapx/t1/1", "-x"} {
		if sha, _, err := Snapshot(context.Background(), dir, ref); err == nil {
			t.Errorf("%s: wrote %s", ref, sha)
		}
	}
	if got := git(t, dir, "rev-parse", "refs/heads/main"); got != main {
		t.Errorf("main moved to %s", got)
	}
}

func TestSnapshotNeverMovesARef(t *testing.T) {
	t.Parallel()
	dir := repo(t)
	ctx := context.Background()
	first := git(t, dir, "rev-parse", "HEAD")
	git(t, dir, "update-ref", "refs/fleet/snap/t1/3", first)
	write(t, dir, "wip.go", "package a\n")
	sha, at, err := Snapshot(ctx, dir, "refs/fleet/snap/t1/3")
	if err != nil || at != "refs/fleet/snap/t1/4" {
		t.Fatalf("snapshot at %q: %v", at, err)
	}
	if got := git(t, dir, "rev-parse", "refs/fleet/snap/t1/3"); got != first {
		t.Errorf("the taken ref moved to %s", got)
	}
	if got := git(t, dir, "rev-parse", at); got != sha {
		t.Errorf("%s holds %s, not %s", at, got, sha)
	}
}

func TestConcurrentSnapshots(t *testing.T) {
	t.Parallel()
	dir := repo(t)
	ctx := context.Background()
	const n = 4
	dirs := make([]string, n)
	for i := range dirs {
		dirs[i] = filepath.Join(t.TempDir(), "wt")
		git(t, dir, "worktree", "add", "-q", "--detach", dirs[i])
		write(t, dirs[i], "wip.go", "package a // "+strconv.Itoa(i)+"\n")
	}
	type res struct{ sha, at string }
	got := make([]res, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range dirs {
		wg.Go(func() {
			got[i].sha, got[i].at, errs[i] = Snapshot(ctx, dirs[i], "refs/fleet/snap/t1/1")
		})
	}
	wg.Wait()
	seen := map[string]bool{}
	for i, r := range got {
		if errs[i] != nil || r.sha == "" {
			t.Fatalf("snapshot %d: %q %v", i, r.sha, errs[i])
		}
		if seen[r.at] {
			t.Errorf("two snapshots wrote %s", r.at)
		}
		seen[r.at] = true
		if h := git(t, dir, "rev-parse", r.at); h != r.sha {
			t.Errorf("%s holds %s, not snapshot %d's %s", r.at, h, i, r.sha)
		}
	}
}

func TestRevsAreNeverOptions(t *testing.T) {
	t.Parallel()
	dir := repo(t)
	ctx := context.Background()
	git(t, dir, "checkout", "-q", "-b", "work")
	write(t, dir, "b.go", "package a\n")
	commit(t, dir, "b")
	git(t, dir, "update-ref", "refs/heads/-x", "refs/heads/work")
	d, err := Diff(ctx, dir, "main", "-x", Options{})
	if err != nil || len(d.Files) != 1 || d.Files[0].Path != "b.go" || d.Head != "-x" {
		t.Errorf("diff of -x: %+v %v", d, err)
	}
	tl, err := Timeline(ctx, dir, "main", "-x", "")
	if err != nil || len(tl.Items) != 2 {
		t.Errorf("timeline of -x: %+v %v", tl, err)
	}
	out := filepath.Join(t.TempDir(), "out")
	for _, rev := range []string{"--output=" + out, "--no-index"} {
		if _, err := Diff(ctx, dir, "main", rev, Options{}); err == nil {
			t.Errorf("%s: no error", rev)
		}
		if _, err := Diff(ctx, dir, rev, "main", Options{}); err == nil {
			t.Errorf("%s as base: no error", rev)
		}
		if _, err := Timeline(ctx, dir, "main", rev, ""); err == nil {
			t.Errorf("timeline %s: no error", rev)
		}
	}
	if _, err := os.Stat(out); err == nil {
		t.Error("--output wrote a file")
	}
}

func TestLineEndingChangesShow(t *testing.T) {
	t.Parallel()
	dir := repo(t)
	ctx := context.Background()
	write(t, dir, "crlf.txt", "one\r\ntwo\r\n")
	write(t, dir, "eol.txt", "one\ntwo")
	commit(t, dir, "files")
	git(t, dir, "checkout", "-q", "-b", "work")
	write(t, dir, "crlf.txt", "one\r\ntwo\n")
	write(t, dir, "eol.txt", "one\ntwo\n")
	commit(t, dir, "endings")
	d, err := Diff(ctx, dir, "main", "work", Options{})
	if err != nil {
		t.Fatal(err)
	}
	m := byPath(d)
	if f := m["crlf.txt"]; len(f.Hunks) != 1 || !slices.Contains(f.Hunks[0].Lines, dl('-', 2, 0, "two\r")) ||
		!slices.Contains(f.Hunks[0].Lines, dl('+', 0, 2, "two")) {
		t.Errorf("crlf.txt: %+v", f)
	}
	want := []fleetapi.DiffLine{dl(' ', 1, 1, "one"), dl('-', 2, 0, "two"), dl('\\', 0, 0, noEOL), dl('+', 0, 2, "two")}
	if f := m["eol.txt"]; len(f.Hunks) != 1 || !slices.Equal(f.Hunks[0].Lines, want) {
		t.Errorf("eol.txt: %+v", f)
	}
}
