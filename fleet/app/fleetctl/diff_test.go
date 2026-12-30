package fleetctl

import (
	"context"
	"io"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/hosts"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/server"
)

func sampleDiff() fleetapi.TaskDiff {
	return fleetapi.TaskDiff{
		Diff: fleetapi.Diff{Base: "origin/main", Head: "fleet/agent-03/x", Files: []fleetapi.FileDiff{
			{Path: "run.go", Status: fleetapi.DiffAdded, Added: 2, Hunks: []fleetapi.Hunk{{NewStart: 1, NewLines: 2,
				Lines: []fleetapi.DiffLine{{Kind: '+', New: 1, Text: "package main"}, {Kind: '+', New: 2, Text: "func run() {}"}, {Kind: '\\', Text: "No newline at end of file"}}}}},
			{Path: "main.go", Status: fleetapi.DiffModified, Added: 1, Deleted: 1, Hunks: []fleetapi.Hunk{{OldStart: 3, OldLines: 1, NewStart: 3, NewLines: 1, Header: "func main()",
				Lines: []fleetapi.DiffLine{{Kind: '-', Old: 3, Text: "\tmain()"}, {Kind: '+', New: 3, Text: "\trun()"}}}}},
			{Path: "logo.png", Status: fleetapi.DiffBinary},
		}, Truncated: true},
		Commits:   []fleetapi.Commit{{Hash: "abcdef0123", Short: "abcdef0", Subject: "add run", Author: "dev", At: time.Date(2026, 12, 21, 9, 0, 0, 0, time.Local), Files: 1, Added: 2}},
		Snapshots: []fleetapi.SnapshotInfo{{N: 1, Ref: "refs/fleet/snap/T1/1", Files: 1, Added: 1, Deleted: 1, At: time.Date(2026, 12, 21, 9, 5, 0, 0, time.Local)}},
	}
}

// fleetctl diff prints the task's diff as a unified diff, and says when fleetd cut it.
func TestDiffPrintsAUnifiedDiff(t *testing.T) {
	f := &fakeFleetd{reply: map[string]string{"/v1/diff": mustJSON(t, sampleDiff())}}
	out, err := fleetctl(t, f, "diff", "T1", "--snapshot", "1", "--path", "main.go")
	if err != nil {
		t.Fatal(err)
	}
	want := `diff --git a/run.go b/run.go
new file
--- /dev/null
+++ b/run.go
@@ -0,0 +1,2 @@
+package main
+func run() {}
\ No newline at end of file
diff --git a/main.go b/main.go
--- a/main.go
+++ b/main.go
@@ -3,1 +3,1 @@ func main()
-	main()
+	run()
diff --git a/logo.png b/logo.png
Binary files differ
(truncated: the diff is bigger than fleetd sends; narrow it with --path)
`
	if out != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out, want)
	}
	if got := f.reqs[len(f.reqs)-1]; got != "GET /v1/diff?path=main.go&snapshot=1&task=T1 " {
		t.Fatalf("request %q", got)
	}
}

// --color paints added lines green and removed ones red.
func TestDiffColorsAddedAndRemovedLines(t *testing.T) {
	f := &fakeFleetd{reply: map[string]string{"/v1/diff": mustJSON(t, sampleDiff())}}
	out, err := fleetctl(t, f, "diff", "T1", "--color")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{sgrGreen + "+\trun()" + sgrReset, sgrRed + "-\tmain()" + sgrReset, sgrCyan + "@@ -3,1 +3,1 @@ func main()" + sgrReset} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %q", want, out)
		}
	}
}

// --stat lists the files, then the branch's commits and the task's snapshots.
func TestDiffStatListsFilesCommitsAndSnapshots(t *testing.T) {
	f := &fakeFleetd{reply: map[string]string{"/v1/diff": mustJSON(t, sampleDiff())}}
	out, err := fleetctl(t, f, "diff", "T1", "--stat")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{" run.go    +2 -0  added", " 3 files, +3 -1 (truncated)", "  abcdef0  Dec 21 09:00  dev  +2 -0  add run", "  1  Dec 21 09:05  1 files  +1 -1"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if got := f.reqs[len(f.reqs)-1]; got != "GET /v1/diff?stat=1&task=T1 " {
		t.Fatalf("request %q", got)
	}
	if _, err := fleetctl(t, f, "diff", "T1", "--snapshot", "1", "--commit", "abc"); err == nil {
		t.Fatal("a snapshot and a commit both were taken")
	}
}

// The TUI's client asks fleetd's diff and timeline routes.
func TestTheTUIClientAsksTheDiffAndTimelineRoutes(t *testing.T) {
	tl := fleetapi.Timeline{Items: []fleetapi.TimelineItem{{Kind: fleetapi.TimelineBase, Ref: "abc", Short: "abc"}}}
	f := &fakeFleetd{reply: map[string]string{"/v1/diff": mustJSON(t, sampleDiff()), "/v1/diff/timeline": mustJSON(t, tl)}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	a := &hosts.API{C: &hosts.Conn{Base: srv.URL}}
	d, err := a.Diff(context.Background(), fleetapi.DiffQuery{Task: "T1", Commit: "abcdef0"})
	if err != nil || len(d.Files) != 3 || !d.Truncated {
		t.Fatalf("diff %+v, %v", d, err)
	}
	got, err := a.Timeline(context.Background(), "T 1")
	if err != nil || len(got.Items) != 1 || got.Items[0].Kind != fleetapi.TimelineBase {
		t.Fatalf("timeline %+v, %v", got, err)
	}
	if strings.Join(f.reqs, "|") != "GET /v1/diff?commit=abcdef0&task=T1 |GET /v1/diff/timeline?task=T+1 " {
		t.Fatalf("requests %q", f.reqs)
	}
}

// fleetctl diff works end to end against a fleetd whose task has a branch and a snapshot in a real repo.
func TestDiffAgainstATestFleetd(t *testing.T) {
	code := t.TempDir()
	for k, v := range map[string]string{"GIT_AUTHOR_NAME": "dev", "GIT_AUTHOR_EMAIL": "dev@example.com",
		"GIT_COMMITTER_NAME": "dev", "GIT_COMMITTER_EMAIL": "dev@example.com", "GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1"} {
		t.Setenv(k, v)
	}
	repo := filepath.Join(code, "app")
	g := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	write("main.go", "package main\n\nfunc main() {}\n")
	g("init", "-q", "-b", "main")
	g("add", "-A")
	g("commit", "-q", "-m", "start")
	g("checkout", "-q", "-b", "fleet/agent-03/x")
	write("run.go", "package main\n\nfunc run() {}\n")
	g("add", "-A")
	g("commit", "-q", "-m", "add run")
	write("main.go", "package main\n\nfunc main() { run() }\n")
	g("add", "-A")
	tree := g("write-tree")
	snap := g("commit-tree", "-p", "HEAD", "-m", "snapshot 1 of T1", tree)
	g("update-ref", "refs/fleet/snap/T1/1", snap)

	// build-1 is a runner of its own (a fleetd_url): no agent on fleetd's
	// host writes code, so its git runs here, not in the box.
	cfg, err := config.Parse([]byte("home: /h\ncode: " + code + "\nhosts: {build-1: {exec: [docker], fleetd_url: \"http://192.0.2.10:7879\"}}\norchestrator: {host: build-1, token_env: O}\nagents:\n  agent-03: {host: build-1, token_env: T3}\n"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.StateDir = t.TempDir()
	db, err := ledger.Open(filepath.Join(cfg.StateDir, "fleet.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	at := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	_ = db.OpenTask("T1", "agent-03", "operator", at)
	_ = db.SetTaskRepo("T1", "app")
	if _, err := db.AddSnapshot(ledger.Snapshot{Task: "T1", Agent: "agent-03", Repo: "app", Branch: "fleet/agent-03/x", Base: "main",
		Head: g("rev-parse", "HEAD"), Ref: "refs/fleet/snap/T1/1", Files: 1, Added: 1, Deleted: 1, At: at}); err != nil {
		t.Fatal(err)
	}
	fl, err := daemon.New(cfg, db, func(string) daemon.Box { return nil }, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(server.Handler(fl, server.Tokens{Full: "tok"}, nil))
	defer srv.Close()
	t.Setenv("FLEETD_URL", srv.URL)
	t.Setenv("FLEET_TOKEN", "tok")
	for _, k := range []string{"FLEET_NAME", "FLEET_AGENT", "FLEET_AGENT_KEY", "FLEET_SESSION", "CLAUDE_CODE_SESSION_ID"} {
		t.Setenv(k, "")
	}
	t.Setenv("FLEET_CONFIG", t.TempDir()+"/none.yaml")
	diff := func(args ...string) string {
		t.Helper()
		r, w, _ := os.Pipe()
		old := os.Stdout
		os.Stdout = w
		err := run("diff", args)
		w.Close()
		os.Stdout = old
		b, _ := io.ReadAll(r)
		if err != nil {
			t.Fatalf("diff %v: %v", args, err)
		}
		return string(b)
	}
	if out := diff("T1"); !strings.Contains(out, "+++ b/run.go\n@@ -0,0 +1,3 @@\n+package main") || strings.Contains(out, "main.go") {
		t.Fatalf("branch diff:\n%s", out)
	}
	if out := diff("T1", "--snapshot", "1"); !strings.Contains(out, "-func main() {}\n+func main() { run() }") || strings.Contains(out, "run.go") {
		t.Fatalf("snapshot diff:\n%s", out)
	}
	if out := diff("T1", "--stat"); !strings.Contains(out, "add run") || !strings.Contains(out, "snapshots:\n  1  ") {
		t.Fatalf("stat:\n%s", out)
	}
}
