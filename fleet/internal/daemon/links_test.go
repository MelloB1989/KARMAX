package daemon

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/hostlink"
	"github.com/MelloB1989/karmax/fleet/internal/mirror"
)

// Without a host on link: ssh, nothing changes.
func TestLinksOffByDefault(t *testing.T) {
	f, _ := newPool(t)
	f.StartLinks(context.Background())
	if f.links.set != nil || len(f.links.syncers) != 0 || f.linkView("pc2") != nil {
		t.Errorf("links on a fleet without link: ssh: set %v, syncers %v", f.links.set, f.links.syncers)
	}
	f.tickLinks(context.Background(), t0)
	f.syncOut(context.Background(), "agent-02", "KARMAX")
	f.syncBack(context.Background(), "agent-02", "")
}

// sshShim runs the remote command here, as if the host's code were local.
const sshShim = `#!/bin/sh
while [ $# -gt 0 ]; do
  case "$1" in
    -o|-p|-i|-O|-S|-F|-l) shift 2 ;;
    -*) shift ;;
    *) break ;;
  esac
done
shift
[ "$1" = "--" ] && shift
exec sh -c "$*"
`

func linkGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// A brief reaches a mirror host after its mirror is current; the agent's
// report reaches the orchestrator after its branch is in canonical.
func TestLinksSyncAroundBriefAndReport(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "bin")
	_ = os.MkdirAll(bin, 0o755)
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(sshShim), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(tmp, "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, k := range []string{"GIT_AUTHOR", "GIT_COMMITTER"} {
		t.Setenv(k+"_NAME", "agent-02")
		t.Setenv(k+"_EMAIL", "agent-02@example.com")
	}
	code, hostCode := filepath.Join(tmp, "code"), filepath.Join(tmp, "runner")
	canon := filepath.Join(code, "proj")
	_ = os.MkdirAll(canon, 0o755)
	linkGit(t, canon, "init", "-q", "-b", "main")
	linkGit(t, canon, "commit", "-q", "--allow-empty", "-m", "a")
	a := linkGit(t, canon, "rev-parse", "HEAD")

	f, boxes := newPool(t)
	s := &mirror.Syncer{Host: "pc2", Code: code, RemoteCode: hostCode,
		Remote: hostlink.Spec{Host: "pc2", Target: "fleet@runner-1.example.com", Dir: filepath.Join(tmp, "link")}}
	f.links.syncers = map[string]*mirror.Syncer{"pc2": s}
	f.links.seen, f.links.synced, f.links.syncErr = map[string]map[string]bool{}, map[string]time.Time{}, map[string]string{}

	var atBrief string
	boxes["agent-02"].onRelay = func() { atBrief = linkGit(t, s.MirrorPath("proj"), "rev-parse", "main") }
	if _, err := f.Run(context.Background(), RunRequest{Brief: "go", Repo: "proj", Agent: "agent-02", From: "karmax", Task: "T1"}, t0); err != nil {
		t.Fatal(err)
	}
	if atBrief != a {
		t.Fatalf("mirror main at the brief = %q, want %s", atBrief, a)
	}

	work := filepath.Join(hostCode, "proj")
	linkGit(t, work, "switch", "-q", "-c", "fleet/agent-02/x")
	linkGit(t, work, "commit", "-q", "--allow-empty", "-m", "x")
	x := linkGit(t, work, "rev-parse", "HEAD")
	linkGit(t, work, "push", "-q", "origin", "fleet/agent-02/x")

	var atReport string
	boxes["karmax"].onRelay = func() { atReport = linkGit(t, canon, "rev-parse", "-q", "--verify", "fleet/agent-02/x") }
	if err := f.Tell(context.Background(), "agent-02", "karmax", "done: fleet/agent-02/x", t0); err != nil {
		t.Fatal(err)
	}
	if atReport != x {
		t.Fatalf("canonical fleet/agent-02/x at the report = %q, want %s", atReport, x)
	}
	if v := f.linkView("pc2"); v != nil {
		t.Errorf("no link set, yet a view: %+v", v)
	}
	if f.links.synced["pc2"].IsZero() || f.links.syncErr["pc2"] != "" {
		t.Errorf("sync record: %v %q", f.links.synced, f.links.syncErr["pc2"])
	}
}
